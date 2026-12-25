package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakePodman keeps the names of the images that it builds in $FAKE/images. It writes its arguments to
// $FAKE/log, with the files that it gets and without what changes in each run.
const fakePodman = `#!/bin/sh
case "$1 $2" in
"image exists") [ ! -e "$FAKE/broken" ] || exit 125; grep -qxF -e "$3" "$FAKE/images"; exit;;
esac
echo "$@" | sed -E "s#/[^ ]*/otary[^/ ]*/#TMP/#g; s#:[0-9a-f]{12}#:HASH#g" >> "$FAKE/log"
tag= last=
for a; do
	case $a in keys=*) (cd "${a#*=}" && find . -type f | sort | sed 's/^/  keys /') >> "$FAKE/log";; esac
	[ "$last" != --tag ] || tag=$a
	last=$a
done
(cd "$last" && find . -type f | sort | sed 's/^/  /') >> "$FAKE/log"
echo "output of podman"
! grep -q FAIL "$last/Containerfile" || exit 1
echo "$tag" >> "$FAKE/images"
`

type fake struct {
	t   *testing.T
	dir string
}

func newFake(t *testing.T) fake {
	f := fake{t, t.TempDir()}
	if err := errors.Join(
		os.WriteFile(filepath.Join(f.dir, "podman"), []byte(fakePodman), 0o755),
		os.WriteFile(filepath.Join(f.dir, "images"), nil, 0o644),
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE", f.dir)
	t.Setenv("PATH", f.dir+":"+os.Getenv("PATH"))
	return f
}

// log returns what podman was asked since the last time.
func (f fake) log() string {
	f.t.Helper()
	name := filepath.Join(f.dir, "log")
	text, err := os.ReadFile(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(name, nil, 0o644); err != nil {
		f.t.Fatal(err)
	}
	return string(text)
}

func buildRepo(t *testing.T) testRepo {
	r := newRepo(t)
	r.write("otary.toml", `
[pin]
path = "pins"
[image.tool]
context = "base"
target = "tool"
args = { TAG = "pin.tool.tag", COMMIT = "pin.tool.commit" }
[image.base]
context = "base"
args = { TOOL = "image.tool", MODE = "a b" }
release_args = ["RELEASE"]
[image.app]
context = "app"
args = { BASE = "image.base" }
release_args = ["RELEASE"]
contexts = { keys = ["keys/pub.pem"], unused = ["keys"] }
[image.signed]
context = "signed"
args = { BASE = "image.app" }
`)
	r.write("pins/tool.json", toolPin("v1.0.0", commitA))
	r.write("base/Containerfile", `ARG TOOL=tool
FROM scratch AS tool
ARG TAG
ARG COMMIT
RUN get $TAG $COMMIT
FROM ${TOOL}
ARG MODE
COPY rootfs /
ARG RELEASE=1
LABEL v=$RELEASE
`)
	r.write("base/README.md", "not copied")
	r.write("base/rootfs/etc/a", "a")
	r.write("app/Containerfile", "ARG BASE\nFROM ${BASE}\nCOPY . /\nCOPY --from=keys pub.pem /\nARG RELEASE\n")
	r.write("app/file", "x")
	r.write("keys/pub.pem", "x")
	r.write("signed/Containerfile", "ARG BASE\nFROM ${BASE}\nRUN --mount=type=secret,id=key sign\n")
	r.write(".gitignore", "*.key\n")
	r.write("app/private.key", "secret") // git ignores it, so the hash can't cover it
	return r
}

func TestBuildCommand(t *testing.T) {
	tmp := t.TempDir()
	r, f := buildRepo(t), newFake(t)
	t.Setenv("TMPDIR", tmp)
	hashes := regexp.MustCompile(`[0-9a-f]{12}`)
	build := func(args ...string) string {
		t.Helper()
		out, err := r.otary(append([]string{"build"}, args...)...)
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		return hashes.ReplaceAllString(out, "HASH")
	}
	check := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: got\n%s\nwant\n%s", what, got, want)
		}
	}

	check("base", build("base"), `image.tool  built  HASH  localhost/otary/tool:HASH
image.base  built  HASH  localhost/otary/base:HASH
`)
	check("podman for base", f.log(), `build --no-cache --no-hostname --no-hosts --tag localhost/otary/tool:HASH --target tool --build-arg COMMIT=`+commitA+` --build-arg TAG=v1.0.0 TMP/context
  ./Containerfile
build --no-cache --no-hostname --no-hosts --tag localhost/otary/base:HASH --build-arg MODE=a b --build-arg TOOL=localhost/otary/tool:HASH TMP/context
  ./Containerfile
  ./rootfs/etc/a
`)

	check("app", build("app", "base", "app"), `image.base  skip   HASH  localhost/otary/base:HASH
image.app   built  HASH  localhost/otary/app:HASH
`)
	check("podman for app", f.log(), `build --no-cache --no-hostname --no-hosts --tag localhost/otary/app:HASH --build-arg BASE=localhost/otary/base:HASH --build-context keys=TMP/0 TMP/context
  keys ./pub.pem
  ./Containerfile
  ./file
`)

	check("app again", build("app"), "image.app  skip   HASH  localhost/otary/app:HASH\n")
	check("podman for app again", f.log(), "")

	for range 2 { // a release image has no hash of its own, so it's never skipped
		check("release", build("app", "--release-arg", "RELEASE=a=b", "--tag", "example.com/app:v7"), `image.base  skip   HASH  localhost/otary/base:HASH
image.app   built  HASH  example.com/app:v7
`)
		want := "build --no-cache --no-hostname --no-hosts --tag example.com/app:v7 --build-arg BASE=localhost/otary/base:HASH --build-arg RELEASE=a=b --build-context"
		if got := f.log(); !strings.HasPrefix(got, want) {
			t.Errorf("podman for release: got\n%s\nwant\n%s", got, want)
		}
	}

	r.write("base/rootfs/etc/a", "b")
	check("a change", build("app"), `image.tool  skip   HASH  localhost/otary/tool:HASH
image.base  built  HASH  localhost/otary/base:HASH
image.app   built  HASH  localhost/otary/app:HASH
`)
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("left in the temporary folder: %v %v", left, err)
	}
}

func TestBuildErrors(t *testing.T) {
	r, f := buildRepo(t), newFake(t)
	fails := func(want string, args ...string) {
		t.Helper()
		if out, err := r.otary(append([]string{"build"}, args...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q\n%s", args, err, want, out)
		}
	}
	fails("requires at least 1 arg")
	fails("there is no image nope", "nope")
	fails("image.signed needs secret key", "signed")
	fails("[release-arg tag]", "app", "--release-arg", "RELEASE=1")
	fails("[release-arg tag]", "app", "--tag", "x")
	fails("--tag is empty", "app", "--release-arg", "RELEASE=1", "--tag", "")
	fails("one image", "app", "base", "--release-arg", "RELEASE=1", "--tag", "x")
	fails("BASE isn't in the release_args of image.app", "app", "--release-arg", "BASE=1", "--tag", "x")
	fails("use NAME=VALUE", "app", "--release-arg", "RELEASE", "--tag", "x")
	for _, tag := range []string{"localhost/otary/app:x", "otary/app:x"} { // the same name for Podman
		fails("a release image can't have the name", "app", "--release-arg", "RELEASE=1", "--tag", tag)
	}
	if got := f.log(); got != "" {
		t.Errorf("podman built something before an error:\n%s", got)
	}

	if err := os.WriteFile(filepath.Join(f.dir, "broken"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fails("podman image exists: exit status 125", "tool") // it doesn't say that the image isn't there
	if err := os.Remove(filepath.Join(f.dir, "broken")); err != nil {
		t.Fatal(err)
	}
	r.write("base/Containerfile", strings.Replace(r.read("base/Containerfile"), "ARG TAG\n", "ARG TAG\nLABEL FAIL=1\n", 1))
	fails("image.tool: podman build: exit status 1", "app")
	if got := f.log(); strings.Contains(got, "--tag localhost/otary/base") {
		t.Errorf("went on after an error:\n%s", got)
	}
}

// TestRealPodman builds with Podman, from empty images, so it downloads nothing. make test-podman runs it.
func TestRealPodman(t *testing.T) {
	if os.Getenv("OTARY_TEST_PODMAN") == "" {
		t.Skip("OTARY_TEST_PODMAN isn't set")
	}
	podman := func(args ...string) []byte {
		t.Helper()
		out, err := exec.Command("podman", args...).Output()
		if err != nil {
			t.Fatalf("podman %q: %v", args, err)
		}
		return out
	}
	// Another name for each run, so that Podman doesn't have the images yet.
	id := "test-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	base, app, release := id+"-base", id+"-app", "localhost/"+id+"-release:7"
	r := newRepo(t)
	r.write("otary.toml", `
[image.`+base+`]
context = "base"
[image.`+app+`]
context = "app"
args = { BASE = "image.`+base+`" }
release_args = ["RELEASE"]
contexts = { keys = ["keys/pub.pem"] }
`)
	r.write("base/Containerfile", "FROM scratch AS unused\nCOPY nope /\nFROM scratch\nCOPY dir/ /dir/\nLABEL run="+id+"\n")
	r.write("base/dir/run", "x")
	r.write("base/dir/mode", "x")
	r.write("app/Containerfile", "ARG BASE\nFROM ${BASE}\nCOPY . /ctx/\nCOPY --from=keys pub.pem /\nARG RELEASE=1\nLABEL v=$RELEASE\n")
	r.write("app/private.key", "secret")
	r.write("keys/pub.pem", "x")
	r.write(".gitignore", "*.key\n")
	for name, mode := range map[string]os.FileMode{"base/dir/run": 0o700, "base/dir/mode": 0o600, "base/dir": 0o700} {
		if err := os.Chmod(filepath.Join(r.dir, name), mode); err != nil {
			t.Fatal(err)
		}
	}

	out, err := r.otary("build", app)
	var built []string
	for line := range strings.Lines(out) {
		built = append(built, strings.Fields(line)[3])
	}
	t.Cleanup(func() {
		for _, name := range append([]string{release}, built...) {
			_ = exec.Command("podman", "rmi", name).Run()
		}
	})
	if err != nil || strings.Count(out, "  built  ") != 2 {
		t.Fatalf("got %v\n%s", err, out)
	}
	image := built[1]

	container := strings.TrimSpace(string(podman("create", image, "none")))
	content := podman("export", container)
	podman("rm", container)
	files := map[string]string{}
	for tr := tar.NewReader(bytes.NewReader(content)); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		files[strings.TrimSuffix(h.Name, "/")] = strconv.FormatInt(h.Mode&0o777, 8)
	}
	for name, want := range map[string]string{
		"dir": "755", "dir/run": "755", "dir/mode": "644",
		"ctx": "755", "ctx/Containerfile": "644", "ctx/private.key": "", "pub.pem": "644",
	} {
		if files[name] != want {
			t.Errorf("%s: got mode %q, want %q", name, files[name], want)
		}
	}

	label := func(image string) string {
		return strings.TrimSpace(string(podman("image", "inspect", "--format", "{{.Labels.v}}", image)))
	}
	if got := label(image); got != "1" {
		t.Errorf("got the label %q, want the default", got)
	}
	if out, err := r.otary("build", app, "--release-arg", "RELEASE=7", "--tag", release); err != nil || label(release) != "7" {
		t.Errorf("release: got %v\n%s", err, out)
	}
	if out, err := r.otary("build", app); err != nil || strings.Count(out, "\n") != 1 || !strings.Contains(out, "  skip   ") || label(image) != "1" {
		t.Errorf("again: got %v\n%s", err, out)
	}
}
