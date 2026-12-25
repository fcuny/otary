package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// testRepo is a git repository to run the commands on.
type testRepo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) testRepo {
	r := testRepo{t, t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r testRepo) write(name, text string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(r.dir, name)), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r testRepo) read(name string) string {
	r.t.Helper()
	text, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(text)
}

func (r testRepo) git(args ...string) string {
	r.t.Helper()
	args = append([]string{"-C", r.dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return string(out)
}

func (r testRepo) commit(message string) {
	r.t.Helper()
	r.git("add", "--all")
	r.git("commit", "-q", "-m", message)
}

// otary runs a command, and returns what it prints on stdout.
func (r testRepo) otary(args ...string) (string, error) {
	var out, stderr bytes.Buffer
	cmd := newCommand()
	cmd.SetArgs(append(args, "-C", r.dir))
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	if err != nil {
		r.t.Logf("%q: %v\n%s", args, err, stderr.String()) // go test only shows it if the test fails
	}
	return out.String(), err
}
