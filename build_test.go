package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakePodman keeps the names of the images that it builds in $FAKE/images. It writes its arguments to
// $FAKE/log, with the files that it gets and without what changes in each run.
// It runs on linux/arm64. $FAKE/images has the name and the platform of each image, with the newest one last.
// $FAKE/only-NAME has the platform of an image that only has one, and $FAKE/gone-NAME makes its pull fail.
// Every image has the ID 1d1d, save writes it to the archive, and Syft finds what $FAKE/syft has.
const fakePodman = `#!/bin/sh
for a; do last=$a; done
case "$1 $2" in
"info "*) echo linux/arm64; exit;;
"image exists") [ ! -e "$FAKE/broken" ] || exit 125; grep -qF -e "$3 " "$FAKE/images"; exit;;
"image inspect")
	case $4 in
	*Architecture*) grep -F -e "$last " "$FAKE/images" | tail -n 1 | cut -d ' ' -f 2;;
	*.Id*) echo 1d1d;;
	*) cat "$FAKE/history-$(basename "$last")";;
	esac
	exit;;
"pull --platform")
	echo "$@" >> "$FAKE/log"
	[ ! -e "$FAKE/gone-$(basename "$last")" ] || exit 125
	only=$FAKE/only-$(basename "$last")
	if [ -e "$only" ]; then platform=$(cat "$only"); else platform=$3; fi
	echo "$last $platform" >> "$FAKE/images"
	exit;;
esac
echo "$@" | sed -E "s#/[^ ]*/otary[^/ ]*/#TMP/#g; s#:[0-9a-f]{12}#:HASH#g" >> "$FAKE/log"
case $1 in
save) echo "$last" > "$6"; exit;;
run) [ "$(cat "${8%%:*}")" = 1d1d ] && cat "$FAKE/syft"; exit;;
esac
tag= platform= last=
for a; do
	case $a in keys=*) (cd "${a#*=}" && find . -type f | sort | sed 's/^/  keys /') >> "$FAKE/log";; esac
	[ "$last" != --tag ] || tag=$a
	[ "$last" != --platform ] || platform=$a
	last=$a
done
(cd "$last" && find . -type f | sort | sed 's/^/  /') >> "$FAKE/log"
echo "output of podman"
! grep -q FAIL "$last/Containerfile" || exit 1
echo "$tag $platform" >> "$FAKE/images"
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
[image.empty]
context = "empty"
release_args = ["RELEASE", "OTHER"]
[image.on-empty]
context = "app"
args = { BASE = "image.empty" }
contexts = { keys = ["keys/pub.pem"] }
release_args = ["RELEASE"]
[image.outside]
context = "outside"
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
	r.write("app/Containerfile", "ARG BASE\nFROM ${BASE}\nCOPY . /\nCOPY --from=keys pub.pem /\nARG RELEASE=\n")
	r.write("app/file", "x")
	r.write("empty/Containerfile", "FROM scratch\nARG RELEASE\nARG OTHER\n")
	r.write("outside/Containerfile", "FROM --platform=linux/amd64 example.com/plain AS a\nFROM example.com/parent\nCOPY --from=a / /\n")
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
	check("podman for base", f.log(), `build --no-cache --no-hostname --no-hosts --platform linux/arm64 --tag localhost/otary/tool:HASH --target tool --build-arg COMMIT=`+commitA+` --build-arg TAG=v1.0.0 TMP/context
  ./Containerfile
build --no-cache --no-hostname --no-hosts --platform linux/arm64 --tag localhost/otary/base:HASH --build-arg MODE=a b --build-arg TOOL=localhost/otary/tool:HASH TMP/context
  ./Containerfile
  ./rootfs/etc/a
`)

	check("app", build("app", "base", "app"), `image.base  skip   HASH  localhost/otary/base:HASH
image.app   built  HASH  localhost/otary/app:HASH
`)
	check("podman for app", f.log(), `build --no-cache --no-hostname --no-hosts --platform linux/arm64 --tag localhost/otary/app:HASH --build-arg BASE=localhost/otary/base:HASH --build-context keys=TMP/0 TMP/context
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
		want := "build --no-cache --no-hostname --no-hosts --platform linux/arm64 --tag example.com/app:v7 --build-arg BASE=localhost/otary/base:HASH --build-arg RELEASE=a=b --build-context"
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

// The images that a FROM names can have ONBUILD instructions, which copy files that the hash misses.
func TestBuildOnBase(t *testing.T) {
	r, f := buildRepo(t), newFake(t)
	history := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.dir, "history-"+name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	history("plain", "/bin/sh -c #(nop) ADD file:x in / \nRUN echo ONBUILD COPY . /\n")
	for _, line := range []string{"/bin/sh -c #(nop)  ONBUILD COPY . /app", "ONBUILD COPY . /app"} { // Docker's old builder and BuildKit
		history("parent", "RUN x\n"+line+"\n")
		if out, err := r.otary("build", "outside"); err == nil || !strings.Contains(err.Error(), `image.outside: example.com/parent has "ONBUILD COPY . /app" in its history`) {
			t.Errorf("%s: got %v\n%s", line, err, out)
		}
	}
	if got, want := f.log(), "pull --platform linux/arm64 example.com/parent\n"; got != want { // once, and nothing is built
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	history("parent", "RUN x\n")
	out, err := r.otary("build", "outside")
	if log := f.log(); err != nil || !strings.HasPrefix(log, "pull --platform linux/amd64 example.com/plain\nbuild ") {
		t.Errorf("without ONBUILD: got %v\n%s\n%s", err, out, log)
	}
	history("parent", "ONBUILD COPY . /app\n") // the image is there, so nothing looks at it
	if out, err := r.otary("build", "outside"); err != nil || !strings.Contains(out, "  skip   ") {
		t.Errorf("again: got %v\n%s", err, out)
	}
}

func (f fake) write(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// Podman builds from an image for another architecture, and only warns about it.
func TestBuildArchitecture(t *testing.T) {
	const parent, arm, amd = "example.com/parent", "linux/arm64", "linux/amd64"
	const pull = "pull --platform " + arm + " " + parent + "\n"
	for _, test := range []struct {
		name          string
		containerfile string
		files         map[string]string // of the fake Podman
		pulls, fails  string
	}{
		{name: "the right one", files: map[string]string{"images": parent + " " + arm + "\n"}},
		{name: "another one, of an image with several", files: map[string]string{"images": parent + " " + amd + "\n"}, pulls: pull},
		{name: "an image with only another one", files: map[string]string{"only-parent": amd}, pulls: pull,
			fails: "image.x: example.com/parent is for linux/amd64, and the build needs linux/arm64"},
		{name: "another one, and no registry", files: map[string]string{"images": parent + " " + amd + "\n", "gone-parent": ""}, pulls: pull,
			fails: "image.x: example.com/parent is for linux/amd64, and the build needs linux/arm64: podman pull: exit status 125"},
		{name: "no image", files: map[string]string{"gone-parent": ""}, pulls: pull, fails: "image.x: podman pull: exit status 125"},
		{name: "both in one build", containerfile: "FROM --platform=linux/amd64 example.com/parent AS a\nFROM example.com/parent\nCOPY --from=a / /\n",
			pulls: pull + "pull --platform linux/amd64 example.com/parent\n"}, // from the last stage
		{name: "a variant", containerfile: "FROM --platform=linux/arm64/v8 example.com/parent\n", files: map[string]string{"images": parent + " " + arm + "\n"}},
		{name: "the last stage", containerfile: "FROM --platform=linux/amd64 example.com/parent\n",
			fails: "image.x: the last stage is for linux/amd64, and this machine is linux/arm64"},
		{name: "a stage below the last one", containerfile: "FROM --platform=linux/amd64 example.com/parent AS a\nFROM a\n",
			fails: "image.x: the last stage is for linux/amd64, and this machine is linux/arm64"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, f := newRepo(t), newFake(t)
			r.write("otary.toml", "[image.x]\ncontext = \"x\"\n")
			r.write("x/Containerfile", cmp.Or(test.containerfile, "FROM example.com/parent\n"))
			f.write("history-parent", "RUN x\n")
			for name, text := range test.files {
				f.write(name, text)
			}
			out, err := r.otary("build", "x")
			pulls, build, built := strings.Cut(f.log(), "build ")
			if pulls != test.pulls {
				t.Errorf("got the pulls\n%s\nwant\n%s", pulls, test.pulls)
			}
			if test.fails != "" {
				if err == nil || !strings.Contains(err.Error(), test.fails) || built {
					t.Errorf("got %v, want %q\n%s%s", err, test.fails, out, build)
				}
			} else if err != nil || !strings.Contains(build, "--platform linux/arm64 ") {
				t.Errorf("got %v\n%s%s", err, out, build)
			}
		})
	}
}

// The hash doesn't cover the architecture, so an image for another one can have the right name.
func TestBuildOtherArchitecture(t *testing.T) {
	r, f := buildRepo(t), newFake(t)
	build := func(want ...string) {
		t.Helper()
		out, err := r.otary("build", "app")
		var got []string
		for line := range strings.Lines(out) {
			got = append(got, strings.Join(strings.Fields(line)[:2], " "))
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("got %v %q, want %q", err, got, want)
		}
	}
	build("image.tool built", "image.base built", "image.app built")
	build("image.app skip")
	images, err := os.ReadFile(filepath.Join(f.dir, "images"))
	if err != nil {
		t.Fatal(err)
	}
	other := ""
	for line := range strings.Lines(string(images)) {
		if !strings.Contains(line, "/tool:") {
			line = strings.Replace(line, "arm64", "amd64", 1)
		}
		other += line
	}
	f.write("images", other)
	build("image.tool skip", "image.base built", "image.app built")
	build("image.app skip")
}

func TestReleaseTag(t *testing.T) {
	for tag, want := range map[string]string{
		"example.com/app:v7": "example.com/app:v7", "localhost:5000/a/b:7": "localhost:5000/a/b:7", "a/b": "a/b",
		"app:7": "localhost/app:7", "dir:7": "localhost/dir:7", // otherwise Podman writes a folder
		"containers-storage:localhost/otary/app:x": "", "dir:/tmp/x": "", "docker://example.com/app:7": "", "App": "", "a b": "",
	} {
		r, err := newRelease([]string{"app"}, tag, nil)
		if got := ""; err == nil {
			if got = r.tag; got != want {
				t.Errorf("%s: got %q, want %q", tag, got, want)
			}
		} else if want != "" {
			t.Errorf("%s: %v", tag, err)
		}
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
	fails("image.empty: ARG RELEASE has no value", "empty")
	fails("image.empty: ARG OTHER has no value", "empty", "--release-arg", "RELEASE=1", "--tag", "x")
	fails("image.empty: ARG RELEASE has no value", "on-empty", "--release-arg", "RELEASE=1", "--tag", "x") // the value is for one image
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

	// Podman only runs ONBUILD from an image in Docker's format.
	parent := "localhost/" + id + "-parent"
	r.write("parent/Containerfile", "FROM scratch\nONBUILD COPY . /app/\n")
	podman("build", "-q", "--format", "docker", "--tag", parent, filepath.Join(r.dir, "parent"))
	defer func() { podman("rmi", parent) }()
	r.write("on-parent/Containerfile", "FROM "+parent+"\nLABEL x=y\n")
	r.write("on-parent/file", "x")
	config := r.read("otary.toml")
	r.write("otary.toml", "[image."+id+"-on-parent]\ncontext = \"on-parent\"\n")
	if out, err := r.otary("build", id+"-on-parent"); err == nil || !strings.Contains(err.Error(), `has "ONBUILD COPY . /app/" in its history`) {
		t.Errorf("ONBUILD: got %v\n%s", err, out)
	}
	// An image for another architecture. The name has no registry, so Podman can't get the right one.
	machine, other := strings.TrimSpace(string(podman("info", "--format", "{{.Host.OS}}/{{.Host.Arch}}"))), "linux/amd64"
	if machine == other {
		other = "linux/arm64"
	}
	foreign := "localhost/" + id + "-foreign"
	r.write("foreign/Containerfile", "FROM scratch\nLABEL x=y\n")
	podman("build", "-q", "--platform", other, "--tag", foreign, filepath.Join(r.dir, "foreign"))
	t.Cleanup(func() { _ = exec.Command("podman", "rmi", foreign).Run() })
	r.write("on-foreign/Containerfile", "FROM "+foreign+"\nLABEL x=z\n")
	r.write("otary.toml", "[image."+id+"-on-foreign]\ncontext = \"on-foreign\"\n")
	if out, err := r.otary("build", id+"-on-foreign"); err == nil || !strings.Contains(err.Error(), foreign+" is for "+other+", and the build needs "+machine) {
		t.Errorf("another architecture: got %v\n%s", err, out)
	}
	r.write("otary.toml", config)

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

	defer func(id string) { podman("rmi", id) }(strings.TrimSpace(string(podman("image", "inspect", "--format", "{{.Id}}", image))))
	podman("tag", foreign, image)
	if out, err := r.otary("build", app); err != nil || strings.Count(out, "  built  ") != 1 || label(image) != "1" {
		t.Errorf("an image for another architecture has its name: got %v\n%s", err, out)
	}
}
