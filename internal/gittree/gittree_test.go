package gittree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type checkout struct {
	t   *testing.T
	dir string
}

func newCheckout(t *testing.T) checkout {
	t.Setenv("TMPDIR", t.TempDir()) // for the trees that a test doesn't close
	c := checkout{t, t.TempDir()}
	c.git("init", "-q", "-b", "main")
	c.write("a", "a")
	c.write("dir/b", "b")
	c.write("dir/otary.toml", "x")
	c.write("otary.toml", "first")
	c.write(".gitignore", "ignored\n")
	c.git("add", "--all")
	c.git("commit", "-q", "-m", "first")
	return c
}

func (c checkout) git(args ...string) string {
	c.t.Helper()
	args = append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		c.t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return string(out)
}

func (c checkout) write(name, text string) {
	c.t.Helper()
	name = filepath.Join(c.dir, name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func TestWorktree(t *testing.T) {
	c := newCheckout(t)
	head := must[*Tree](t)(Open(c.dir, "HEAD"))
	if d := Diff(head, must[*Tree](t)(Worktree(c.dir))); len(d) > 0 {
		t.Errorf("a clean checkout differs from HEAD: %q", d)
	}

	c.write("otary.toml", "second")                // changed
	c.write("staged", "staged")                    // added
	c.git("add", "staged")                         //
	c.write("untracked", "new")                    // new
	c.write("ignored", "ignored")                  // ignored
	os.Remove(filepath.Join(c.dir, "a"))           // deleted
	os.Chmod(filepath.Join(c.dir, "dir/b"), 0o755) // now a program
	before := c.git("status", "--porcelain") + c.git("count-objects", "-v")

	now := must[*Tree](t)(Worktree(filepath.Join(c.dir, "dir"))) // from a subfolder too
	if got, want := Diff(head, now), []string{"a", "dir/b", "otary.toml", "staged", "untracked"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if text := must[[]byte](t)(now.Read("otary.toml")); string(text) != "second" {
		t.Errorf("got %q", text)
	}
	if after := c.git("status", "--porcelain") + c.git("count-objects", "-v"); after != before {
		t.Errorf("the checkout changed:\n%s\n%s", before, after)
	}
}

// In a sparse checkout, some files are only in git. They aren't deleted, and git add skips the ones
// that come back.
func TestWorktreeSparse(t *testing.T) {
	c := newCheckout(t)
	c.write("other/changed", "1")
	c.write("other/same", "1")
	c.git("add", "--all")
	c.git("commit", "-q", "-m", "second")
	c.git("sparse-checkout", "set", "dir")
	if _, err := os.Stat(filepath.Join(c.dir, "other")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other is still on disk: %v", err)
	}
	head := must[*Tree](t)(Open(c.dir, "HEAD"))
	if d := Diff(head, must[*Tree](t)(Worktree(c.dir))); len(d) > 0 {
		t.Errorf("a clean checkout differs from HEAD: %q", d)
	}

	c.write("dir/b", "2")
	c.write("other/changed", "2")
	if got, want := Diff(head, must[*Tree](t)(Worktree(c.dir))), []string{"dir/b", "other/changed"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	c.write("other/new", "2")
	if got, want := Diff(head, must[*Tree](t)(Worktree(c.dir))), []string{"dir/b", "other/changed", "other/new"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// An edit that keeps the size and the time of a file. git only looks at the content if the file is as
// recent as the index, so the copy of the index can't look newer than the original.
func TestWorktreeSeesAQuickEdit(t *testing.T) {
	c := newCheckout(t)
	then := time.Now().Add(-time.Hour).Truncate(time.Second)
	setTime := func(name string) {
		t.Helper()
		if err := os.Chtimes(filepath.Join(c.dir, name), then, then); err != nil {
			t.Fatal(err)
		}
	}
	c.git("config", "core.trustctime", "false") // the test can't set that time
	setTime("a")
	c.git("update-index", "--refresh")
	head := must[*Tree](t)(Open(c.dir, "HEAD"))
	c.write("a", "z")
	setTime("a")
	setTime(".git/index")
	if got := Diff(head, must[*Tree](t)(Worktree(c.dir))); !slices.Equal(got, []string{"a"}) {
		t.Errorf("got %q, want the edit", got)
	}
}

func TestOpen(t *testing.T) {
	c := newCheckout(t)
	if _, err := Open(c.dir, "nope"); err == nil || !strings.Contains(err.Error(), "nope isn't a commit") {
		t.Errorf("got %v", err)
	}
	if _, err := Open(c.dir, "--help"); err == nil {
		t.Error("an option isn't a ref")
	}
	tree := must[*Tree](t)(Open(c.dir, "main"))
	if _, err := tree.Read("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
	if got := len(tree.Under("dir")); got != 2 {
		t.Errorf("got %d files in dir", got)
	}
	if got := len(tree.Under("di")); got != 0 {
		t.Errorf("di isn't a folder, and matched %d files", got)
	}
}

func TestThroughSymlink(t *testing.T) {
	c := newCheckout(t)
	if err := os.Symlink("dir", filepath.Join(c.dir, "link")); err != nil {
		t.Fatal(err)
	}
	tree := must[*Tree](t)(Worktree(c.dir))
	for name, want := range map[string]bool{"link": true, "link/b": true, "dir/b": false, "a": false} {
		if got := tree.ThroughSymlink(name); got != want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
