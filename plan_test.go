package main

import (
	"regexp"
	"strings"
	"testing"
)

func TestPlanCommand(t *testing.T) {
	r := newRepo(t)
	plan := func(args ...string) (string, error) {
		out, err := r.otary(append([]string{"plan"}, args...)...)
		return regexp.MustCompile(`[0-9a-f]{12}`).ReplaceAllString(out, "HASH"), err
	}

	r.write("base/Containerfile", "ARG VERSION=v1\nFROM debian\nARG VERSION\nCOPY rootfs /\n")
	r.write("base/rootfs/file", "x")
	r.write("app/Containerfile", "ARG BASE\nFROM ${BASE}\n")
	r.commit("without a config")
	r.write("otary.toml", "[image.base]\ncontext = \"base\"\n[image.app]\ncontext = \"app\"\nargs = { BASE = \"image.base\" }\n[test.app]\nimages = [\"app\"]\n")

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

	r.commit("with a config")
	r.write("base/Containerfile", "ARG VERSION=v2\nFROM debian\nARG VERSION\nCOPY rootfs /\n")
	r.write("README.md", "x")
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
