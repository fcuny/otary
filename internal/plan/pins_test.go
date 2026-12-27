package plan

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"fcuny.net/otary/internal/gittree"
)

var (
	sumA    = strings.Repeat("a", 64)
	sumB    = strings.Repeat("b", 64)
	commitA = strings.Repeat("a", 40)
	commitB = strings.Repeat("b", 40)
)

// Two images on the same base, each with its own pins, and a test whose script reads one.
var pinned = map[string]string{
	"otary.toml": `
[pin]
path = "deps/pins"

[sbom]
syft = "pin.syft.ref"

[image.base]
context = "base"
args = { DEBIAN = "pin.debian.ref", TOOL = "pin.tool.tag", TOOL_COMMIT = "pin.tool.commit", DATE = "pin.packages.date" }

[image.web]
context = "web"
args = { BASE = "image.base", VERSION = "pin.web.version", SUM = "pin.web.sha256.arm64" }

[test.web]
images = ["web"]
files = ["deps/pins/registry.json"]
`,
	"base/Containerfile":      "ARG DEBIAN\nFROM ${DEBIAN}\nARG TOOL\nARG TOOL_COMMIT\nARG DATE\nRUN clone $TOOL $TOOL_COMMIT $DATE\n",
	"web/Containerfile":       "ARG BASE\nFROM ${BASE}\nARG VERSION\nARG SUM\nRUN fetch $VERSION $SUM\n",
	"deps/pins/debian.json":   `{"type": "image", "image": "example.com/debian", "tag": "forky", "digest": "sha256:` + sumA + `"}`,
	"deps/pins/tool.json":     `{"type": "git", "url": "https://example.com/tool", "tag": "v1.0.0", "commit": "` + commitA + `"}`,
	"deps/pins/web.json":      `{"type": "release", "repo": "example/web", "files": {"amd64": {"tag": "v1.0.0", "sha256": "` + sumA + `"}, "arm64": {"tag": "v1.0.0", "sha256": "` + sumA + `"}}}`,
	"deps/pins/packages.json": `{"type": "snapshot", "url": "https://example.com/packages", "date": "20261218T000000Z"}`,
	"deps/pins/registry.json": `{"type": "image", "image": "example.com/registry", "tag": "2", "digest": "sha256:` + sumA + `"}`,
	"deps/pins/syft.json":     `{"type": "image", "image": "example.com/syft", "tag": "v1", "digest": "sha256:` + sumA + `"}`,
	"deps/pins/unused.json":   `{"type": "git", "url": "https://example.com/unused", "tag": "v1.0.0", "commit": "` + commitA + `"}`,
	"deps/pins/README.md":     "not a pin",
	"deps/pins/old/tool.json": "not a pin either: Renovate doesn't look in here",
}

func withPins(changes map[string]string) map[string]string {
	files := map[string]string{}
	for name, text := range pinned {
		files[name] = text
	}
	for name, text := range changes {
		if files[name] = text; text == "" {
			delete(files, name)
		}
	}
	return files
}

func pinFile(name string) string { return "deps/pins/" + name + ".json" }

func bump(name string, fromTo ...string) map[string]string {
	return map[string]string{pinFile(name): strings.NewReplacer(fromTo...).Replace(pinned[pinFile(name)])}
}

func TestPinUpdates(t *testing.T) {
	const everything = "image.base image.web test.web"
	for name, tc := range map[string]struct {
		changes      map[string]string
		nodes        string
		node, reason string
	}{
		"a git pin":      {bump("tool", "v1.0.0", "v1.0.1", commitA, commitB), everything, "test.web", "tool v1.0.0 -> v1.0.1 (base > web)"},
		"an image pin":   {bump("debian", sumA, sumB), everything, "image.base", "debian forky aaaaaaaaaaaa -> bbbbbbbbbbbb"},
		"a release pin":  {bump("web", "v1.0.0", "v2.0.0", sumA, sumB), "image.web test.web", "image.web", "web v1.0.0 -> v2.0.0"},
		"a snapshot":     {bump("packages", "20261218", "20261225"), everything, "image.web", "packages 20261218T000000Z -> 20261225T000000Z (base)"},
		"a test's pin":   {bump("registry", sumA, sumB), "test.web", "test.web", "deps/pins/registry.json"},
		"an unused pin":  {bump("unused", "v1.0.0", "v1.0.1", commitA, commitB), "", "", ""},
		"not a value":    {bump("tool", `"tag"`, `"versioning": "semver", "tag"`), "", "", ""},
		"the format":     {bump("tool", ", ", ",\n  "), "", "", ""},
		"another field":  {map[string]string{"otary.toml": strings.Replace(pinned["otary.toml"], "pin.web.version", "pin.web.tag", 1)}, "image.web test.web", "image.web", "VERSION 1.0.0 -> v1.0.0"},
		"a pin to value": {map[string]string{"otary.toml": strings.Replace(pinned["otary.toml"], "pin.web.version", "1.0.0", 1)}, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			old, now := graph(t, pinned), graph(t, withPins(tc.changes))
			if err := CheckPins(old, now); err != nil {
				t.Error(err)
			}
			if got := changed(t, old, now); got != tc.nodes {
				t.Errorf("got %q, want %q", got, tc.nodes)
			}
			for _, r := range Compare(old, now) {
				if r.Name == tc.node && r.Reasons[0] != tc.reason {
					t.Errorf("got %q, want %q", r.Reasons, tc.reason)
				}
			}
		})
	}
}

func TestPinErrors(t *testing.T) {
	config := func(from, to string) map[string]string {
		return map[string]string{"otary.toml": strings.Replace(pinned["otary.toml"], from, to, 1)}
	}
	for name, tc := range map[string]struct {
		changes map[string]string
		want    string
	}{
		"deleted":                {map[string]string{pinFile("tool"): ""}, "TOOL uses pin.tool, but git has no deps/pins/tool.json"},
		"typo in the name":       {config("pin.tool.tag", "pin.tol.tag"), "git has no deps/pins/tol.json"},
		"a date in the future":   {bump("packages", "2026", "9999"), "deps/pins/packages.json: the date 99991218T000000Z is in the future"},
		"typo in the field":      {config("pin.tool.tag", "pin.tool.tga"), "no field tga"},
		"no field":               {config("pin.tool.tag", "pin.tool"), "use pin.NAME.FIELD"},
		"no section":             {config("[pin]\npath = \"deps/pins\"", ""), "no [pin] section"},
		"no path":                {config("path = \"deps/pins\"", ""), "has to be a folder"},
		"a path outside":         {config("deps/pins", "../pins"), "has to be a folder"},
		"an invalid pin":         {bump("tool", commitA, "x"), "deps/pins/tool.json: "},
		"an invalid, unused pin": {bump("unused", commitA, "x"), "deps/pins/unused.json: "},
		"a bad name":             {map[string]string{"deps/pins/Tool.json": pinned[pinFile("tool")]}, "can't be the name of a pin"},
		"no pin for Syft":        {map[string]string{pinFile("syft"): ""}, "sbom.syft uses pin.syft, but git has no deps/pins/syft.json"},
		"Syft without a digest":  {config("pin.syft.ref", "pin.syft.tag"), "use pin.NAME.ref"},
		"Syft without a pin":     {config("pin.syft.ref", "example.com/syft:v1"), "use pin.NAME.ref"},
		"Syft in a git pin":      {config("pin.syft.ref", "pin.tool.ref"), "no field ref"},
		"a release arg":          {config(`args = { BASE`, "release_args = [\"SUM\"]\nargs = { BASE"), "in args and in release_args"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := build(withPins(tc.changes)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// A tag can move. An image that only uses the tag would then keep its hash.
func TestTagWithoutWhatItStandsFor(t *testing.T) {
	config := func(from, to string) map[string]string {
		return map[string]string{"otary.toml": strings.Replace(pinned["otary.toml"], from, to, 1)}
	}
	inVain := map[string]string{"base/Containerfile": "ARG DEBIAN\nFROM scratch AS unused\nARG TOOL_COMMIT\nFROM ${DEBIAN}\nARG TOOL\nARG DATE\nRUN clone $TOOL $DATE\n"} // only a stage that nobody needs has the commit
	for name, tc := range map[string]struct {
		changes map[string]string
		want    string
	}{
		"a git tag":            {config("pin.tool.commit", "x"), "image.base: TOOL uses pin.tool.tag, but nothing in the build uses pin.tool.commit"},
		"an image tag":         {config("pin.debian.ref", "pin.debian.tag"), "DEBIAN uses pin.debian.tag, but nothing in the build uses pin.debian.ref or pin.debian.digest"},
		"a release version":    {config("pin.web.sha256.arm64", "x"), "VERSION uses pin.web.version, but nothing in the build uses pin.web.sha256.ARCH"},
		"a commit in vain":     {inVain, "the config sets TOOL_COMMIT, but the build doesn't use it"},
		"another pin's commit": {config("pin.tool.commit", "pin.unused.commit"), "image.base: TOOL uses pin.tool.tag"},
		"a commit alone":       {config("pin.tool.tag", "v1.0.0"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := build(withPins(tc.changes)); (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCheckPins(t *testing.T) {
	old, now := graph(t, pinned), graph(t, withPins(bump("tool", commitA, commitB)))
	if err := CheckPins(old, now); err == nil || !strings.Contains(err.Error(), "deps/pins/tool.json: the tag v1.0.0 moved") {
		t.Errorf("got %v", err)
	}
	now = graph(t, withPins(bump("tool", commitA+`"`, commitB+`", "accepted_move": "`+commitB+`"`)))
	if err := CheckPins(old, now); err != nil {
		t.Error(err)
	}
}

func TestUsesPin(t *testing.T) {
	g := graph(t, pinned)
	for name, want := range map[string]bool{"tool": true, "web": true, "registry": true, "syft": true, "unused": false} {
		if got := g.Uses(pinFile(name)); got != want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestPinUsers(t *testing.T) {
	config, err := ParseConfig([]byte(pinned["otary.toml"] + "\n[image.keys]\ncontext = \"keys\"\ncontexts = { deps = [\"deps/pins/tool.json\"] }\n[test.all]\nfiles = [\"deps\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"tool": "image.base image.keys test.all", "web": "image.web test.all", "registry": "test.web test.all", "syft": "test.all sbom", "too": "test.all"} {
		if got := strings.Join(NewPartial(gittree.FromMap(pinned), config).PinUsers(name), " "); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

// The SBOM has the pins of the images below too, and the ones that a build can read as a file.
func TestImagePins(t *testing.T) {
	files := withPins(map[string]string{
		"otary.toml":        pinned["otary.toml"] + "\n[image.top]\ncontext = \"top\"\nargs = { WEB = \"image.web\" }\ncontexts = { pins = [\"deps/pins/registry.json\"], other = [\"deps/pins/unused.json\"] }\n",
		"top/Containerfile": "ARG WEB\nFROM ${WEB}\nCOPY --from=pins registry.json /\n",
	})
	g := graph(t, files)
	for name, want := range map[string]string{"base": "debian packages tool", "web": "debian packages tool web", "top": "debian packages registry tool web"} {
		if got := strings.Join(slices.Sorted(maps.Keys(g.ImagePins(name))), " "); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

// The older version can have no pins yet, or one that can't be read. Neither may give a skip.
func TestOldVersionWithoutPins(t *testing.T) {
	for name, changes := range map[string]map[string]string{
		"no pin":     {pinFile("tool"): ""},
		"a bad pin":  bump("tool", commitA, "x"),
		"no section": {"otary.toml": strings.NewReplacer("[pin]\npath = \"deps/pins\"", "", "[sbom]\nsyft = \"pin.syft.ref\"", "", "pin.tool.tag", "v1.0.0", "pin.tool.commit", commitB, "pin.packages.date", "20261218T000000Z", "pin.debian.ref", "example.com/debian", "pin.web.version", "1", "pin.web.sha256.arm64", "x").Replace(pinned["otary.toml"])},
	} {
		t.Run(name, func(t *testing.T) {
			files := withPins(changes)
			config, err := ParseConfig([]byte(files["otary.toml"]))
			if err != nil {
				t.Fatal(err)
			}
			old, now := NewPartial(gittree.FromMap(files), config), graph(t, pinned)
			if err := CheckPins(old, now); err != nil {
				t.Error(err)
			}
			if got := changed(t, old, now); got != "image.base image.web test.web" {
				t.Errorf("got %q", got)
			}
			if err := old.Errors["image.base"]; name == "a bad pin" && (err == nil || !strings.Contains(err.Error(), "isn't a commit")) {
				t.Errorf("the reason doesn't say what is wrong with the pin: %v", err)
			}
		})
	}
}
