package main

import (
	"os"
	"strings"
	"testing"

	"fcuny.net/otary/internal/pin"
)

var (
	commitA = strings.Repeat("a", 40)
	commitB = strings.Repeat("b", 40)
)

func toolPin(tag, commit string) string {
	return "{\n  \"type\": \"git\",\n  \"url\": \"https://example.com/tool\",\n  \"tag\": \"" + tag + "\",\n  \"commit\": \"" + commit + "\"\n}\n"
}

func TestPinsInPlanAndList(t *testing.T) {
	tmp := t.TempDir()
	r := newRepo(t)
	t.Setenv("TMPDIR", tmp)
	r.write("otary.toml", "[pin]\npath = \"pins\"\n[image.base]\ncontext = \"base\"\nargs = { TOOL = \"pin.tool.tag\", COMMIT = \"pin.tool.commit\" }\n")
	r.write("base/Containerfile", "FROM scratch\nARG TOOL\nARG COMMIT\nRUN get $TOOL $COMMIT\n")
	r.write("pins/tool.json", toolPin("v1.0.0", commitA))
	r.write("pins/spare.json", toolPin("v3.0.0", commitB))

	want := "spare  v3.0.0  bbbbbbbbbbbb  not used\ntool   v1.0.0  aaaaaaaaaaaa  image.base\n"
	if got, err := r.otary("pin", "list"); err != nil || got != want { // without any commit
		t.Errorf("got %v\n%s\nwant\n%s", err, got, want)
	}

	r.commit("pins")
	r.write("pins/tool.json", toolPin("v1.0.1", commitB))
	r.write("pins/spare.json", toolPin("v3.0.1", commitA))
	got, err := r.otary("plan", "--since", "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2 files changed, 1 used by no image or test", "tool v1.0.0 -> v1.0.1\n", "test:\n  pins/spare.json\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}

	r.write("pins/tool.json", toolPin("v1.0.0", commitB))
	if _, err := r.otary("plan", "--since", "main"); err == nil || !strings.Contains(err.Error(), "pins/tool.json: the tag v1.0.0 moved") {
		t.Errorf("a moved tag: got %v", err)
	}
	r.write("pins/tool.json", "{}")
	if got, err := r.otary("pin", "list"); err == nil || !strings.HasPrefix(got, "spare") {
		t.Errorf("list shows the good pins, and fails for the bad one: got %v\n%s", err, got)
	}
	r.write("otary.toml", "[image.base]\ncontext = \"base\"\n")
	if _, err := r.otary("pin", "list"); err == nil || !strings.Contains(err.Error(), "otary pin init") {
		t.Errorf("without a [pin] section: got %v", err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("left in the temporary folder: %v %v", left, err)
	}
}

func TestPinCommands(t *testing.T) {
	upstream := newRepo(t)
	upstream.write("file", "x")
	upstream.commit("first")
	upstream.git("tag", "v1.0.0")
	commit := strings.TrimSpace(upstream.git("rev-parse", "HEAD"))

	r := newRepo(t)
	fails := func(want string, args ...string) {
		t.Helper()
		if _, err := r.otary(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", args, err, want)
		}
	}
	add := []string{"pin", "add", "tool", "--git", upstream.dir, "--tag", "v1.0.0"}
	fails("otary.toml", add...) // no config yet

	config, err := r.otary("pin", "init")
	if err != nil || config != pin.RenovateConfig {
		t.Fatalf("got %v\n%s", err, config)
	}
	if got := r.read("otary.toml"); got != pinSection {
		t.Errorf("got %q", got)
	}
	fails("already has a [pin] section", "pin", "init")

	got, err := r.otary(add...)
	if want := "tool  v1.0.0  " + commit[:12] + "\n"; err != nil || got != want {
		t.Fatalf("got %v %q, want %q", err, got, want)
	}
	want := strings.Replace(toolPin("v1.0.0", commit), "https://example.com/tool", upstream.dir, 1)
	if got := r.read("pins/tool.json"); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	fails("already exists", add...)
	got, err = r.otary("pin", "add", "packages", "--snapshot", "https://example.com/debian", "--date", "20261225T202854Z")
	if want := "packages  20261225T202854Z  snapshot\n"; err != nil || got != want {
		t.Fatalf("got %v %q, want %q", err, got, want)
	}
	if got, want := r.read("pins/packages.json"), "{\n  \"type\": \"snapshot\",\n  \"url\": \"https://example.com/debian\",\n  \"date\": \"20261225T202854Z\"\n}\n"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	fails("in the future", "pin", "add", "other", "--snapshot", "https://example.com/debian", "--date", "99991225T202854Z")
	fails("has no tag v9", "pin", "add", "other", "--git", upstream.dir, "--tag", "v9")
	if _, err := os.Stat(r.dir + "/pins/other.json"); err == nil {
		t.Error("add wrote a pin that it didn't find")
	}

	r.write("otary.toml", r.read("otary.toml")+"[image.base]\ncontext = \"base\"\nargs = { TOOL = \"pin.tool.tag\" }\n")
	fails("used by image.base", "pin", "remove", "tool")
	r.read("pins/tool.json")
	r.write("otary.toml", pinSection)
	if _, err := r.otary("pin", "remove", "tool"); err != nil {
		t.Error(err)
	}
	fails("there is no pin tool", "pin", "remove", "tool")
	fails("can't be the name of a pin", "pin", "remove", "../otary")
}

func TestPinAddFlags(t *testing.T) {
	r := newRepo(t)
	for want, args := range map[string]string{
		"at least one of the flags": "",
		"none of the others can be": "--git u --image i",
		"need --tag":                "--git u",
		"only needs the image":      "--image i:t --tag t",
		"--file is for --release":   "--git u --tag t --file amd64=f",
		"needs --file":              "--release o/r --tag t",
		"use ARCH=NAME":             "--release o/r --tag t --file f",
		"--snapshot needs --date":   "--snapshot u",
		"and nothing else":          "--snapshot u --date d --tag t",
		"--date is for --snapshot":  "--git u --tag t --date d",
		"has amd64 twice":           "--release o/r --tag t --file amd64=f --file amd64=g",
	} {
		if _, err := r.otary(append([]string{"pin", "add", "x"}, strings.Fields(args)...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", args, err, want)
		}
	}
}

// init adds to a config that someone else wrote, and doesn't touch the rest.
func TestPinInitKeepsTheConfig(t *testing.T) {
	const config = "# A comment.\n[image.base]\ncontext = \"base\""
	r := newRepo(t)
	r.write("otary.toml", config)
	if _, err := r.otary("pin", "init"); err != nil {
		t.Fatal(err)
	}
	if got, want := r.read("otary.toml"), config+"\n\n"+pinSection; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := r.otary("pin", "list"); err != nil {
		t.Error(err)
	}
	r.write("otary.toml", "[image.base]\n")
	if _, err := r.otary("pin", "init"); err == nil || r.read("otary.toml") != "[image.base]\n" {
		t.Errorf("a config with an error: got %v", err)
	}
}

func TestReadmeHasTheRenovateConfig(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "```json\n"+pin.RenovateConfig+"```\n") {
		t.Error("README.md and for-renovate.json aren't the same")
	}
}

// The natural order: use a pin, read the error, then run init.
func TestPinInitWhenArgsAlreadyUseAPin(t *testing.T) {
	const config = "[image.base]\ncontext = \"base\"\nargs = { TOOL = \"pin.tool.tag\" }\n"
	r := newRepo(t)
	r.write("otary.toml", config)
	if _, err := r.otary("pin", "init"); err != nil {
		t.Fatal(err)
	}
	if got, want := r.read("otary.toml"), config+"\n"+pinSection; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// In a sparse checkout, a file can be in git and not on disk.
func TestPinInSparseCheckout(t *testing.T) {
	r := newRepo(t)
	r.write("otary.toml", pinSection)
	r.write("pins/tool.json", toolPin("v1.0.0", commitA))
	r.write("other/file", "x")
	r.commit("pins")
	r.git("tag", "v2.0.0")
	fails := func(want string, args ...string) {
		t.Helper()
		if _, err := r.otary(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", args, err, want)
		}
	}
	r.git("sparse-checkout", "set", "other")
	fails("already exists", "pin", "add", "tool", "--git", r.dir, "--tag", "v2.0.0")
	fails("sparse checkout", "pin", "remove", "tool")
	r.git("sparse-checkout", "set", "--no-cone", "/other/")
	fails("sparse checkout", "pin", "init")
	if got := r.git("status", "--porcelain"); got != "" {
		t.Errorf("the checkout changed: %s", got)
	}
}

func TestPinRemoveSeesWhatAnImageCopies(t *testing.T) {
	r := newRepo(t)
	r.write("otary.toml", pinSection+"[image.base]\ncontext = \".\"\n")
	r.write("Containerfile", "FROM scratch\nCOPY pins/tool.json /\n")
	r.write("pins/tool.json", toolPin("v1.0.0", commitA))
	r.write("pins/spare.json", toolPin("v1.0.0", commitA))
	if got, err := r.otary("pin", "list"); err != nil || got != "spare  v1.0.0  aaaaaaaaaaaa  not used\ntool   v1.0.0  aaaaaaaaaaaa  image.base\n" {
		t.Errorf("got %v\n%s", err, got)
	}
	if _, err := r.otary("pin", "remove", "tool"); err == nil || !strings.Contains(err.Error(), "used by image.base") {
		t.Errorf("got %v", err)
	}
	if _, err := r.otary("pin", "remove", "spare"); err != nil {
		t.Error(err)
	}
}
