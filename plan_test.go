package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPlanCommand(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
	}
	plan := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := newCommand()
		cmd.SetArgs(append([]string{"plan", "-C", dir}, args...))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		return regexp.MustCompile(`[0-9a-f]{12}`).ReplaceAllString(out.String(), "HASH"), err
	}

	write("base/Containerfile", "ARG VERSION=v1\nFROM debian\nARG VERSION\nCOPY rootfs /\n")
	write("base/rootfs/file", "x")
	write("app/Containerfile", "ARG BASE\nFROM ${BASE}\n")
	git("init", "-q", "-b", "main")
	git("add", "--all")
	git("commit", "-q", "-m", "without a config")
	write("otary.toml", "[image.base]\ncontext = \"base\"\n[image.app]\ncontext = \"app\"\nargs = { BASE = \"image.base\" }\n[test.app]\nimages = [\"app\"]\n")

	got, err := plan("--since", "main")
	want := `main to the working tree: 1 file changed
main has no otary.toml, so this uses the current one for both.

image.base  skip   HASH
image.app   skip   HASH
test.app    skip   HASH
`
	if err != nil || got != want {
		t.Errorf("got %v\n%s\nwant\n%s", err, got, want)
	}

	git("add", "--all")
	git("commit", "-q", "-m", "with a config")
	write("base/Containerfile", "ARG VERSION=v2\nFROM debian\nARG VERSION\nCOPY rootfs /\n")
	write("README.md", "x")
	got, err = plan("--since", "main", "--unpinned")
	want = `main to the working tree: 2 files changed, 1 used by no image or test

image.base  build  HASH  VERSION v1 -> v2
image.app   build  HASH  VERSION v1 -> v2 (base)
test.app    run    HASH  VERSION v1 -> v2 (base > app)

Changed, but used by no image or test:
  README.md

Can change without changing a hash:
  FROM debian: the tag can move
`
	if err != nil || got != want {
		t.Errorf("got %v\n%s\nwant\n%s", err, got, want)
	}

	if _, err := plan(); err == nil || !strings.Contains(err.Error(), "since") {
		t.Errorf("without --since: got %v", err)
	}
	if _, err := plan("--since", "main", "--head", "main~1"); err == nil || !strings.Contains(err.Error(), "otary.toml") {
		t.Errorf("a head without a config: got %v", err)
	}
}
