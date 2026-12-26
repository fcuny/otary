package plan

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"fcuny.net/otary/internal/containerfile"
	"fcuny.net/otary/internal/gittree"
)

// A small repository with what makes this hard: a stage that is an image of its own, two stages with
// the same arg, a heredoc, a named context, a stage that nobody uses and an image on another image.
var repo = map[string]string{
	"otary.toml": `
[image.tool]
context = "base"
target = "tool"

[image.base]
context = "base"
args = { TOOL_FROM = "image.tool" }
release_args = ["RELEASE"]

[image.app]
context = "app"
args = { BASE = "image.base" }
contexts = { keys = ["keys/app.pem"] }

[image.other]
context = "other"

[test.app]
images = ["app"]
files = ["test"]

[test.other]
images = ["other"]
`,
	"base/Containerfile": `# The base.
ARG TOOL_VERSION=v1.0.0
ARG TOOL_FROM=tool
FROM docker.io/library/debian:forky AS compile
ARG MODE=quiet
ARG TOOL_VERSION
RUN git clone --branch "$TOOL_VERSION" https://example.com/tool && \
    # A comment inside an instruction.
    make install
FROM scratch AS tool
COPY --from=compile /output/ /
FROM ${TOOL_FROM} AS picked
FROM docker.io/library/debian:forky AS unused
COPY notes.txt /
FROM docker.io/library/debian:forky
ARG MODE=quiet
COPY --from=picked / /
COPY rootfs/ /
RUN <<EOF
systemctl enable demo
EOF
ARG RELEASE=1
LABEL version=$RELEASE
`,
	"base/README.md":            "read me",
	"base/notes.txt":            "for the stage that nobody uses",
	"base/rootfs/etc/demo.conf": "demo",
	"app/Containerfile": `ARG BASE=example.com/base
FROM ${BASE}
COPY conf/*.conf /etc/
RUN --mount=type=bind,from=keys,target=/keys sign /keys/app.pem
`,
	"app/README.md":       "in the context of a pattern",
	"app/conf/app.conf":   "app",
	"keys/app.pem":        "key", // outside the context of the app, which would hide a mistake
	"other/Containerfile": "FROM scratch\nCOPY file /\n",
	"other/file":          "file",
	"other/not-copied":    "not copied",
	"test/run":            "run",
	"docs/guide.md":       "guide",
}

const (
	all     = "image.tool image.base image.app test.app"
	fromApp = "image.app test.app"
)

func with(changes map[string]string) map[string]string {
	files := map[string]string{}
	for name, text := range repo {
		files[name] = text
	}
	for name, text := range changes {
		files[name] = text
	}
	return files
}

// Podman follows a link in the path of a COPY, so what it leads to counts.
func TestCopyThroughSymlink(t *testing.T) {
	const config = "[image.a]\ncontext = \"a\"\n"
	at := func(text string) *Graph {
		c, err := ParseConfig([]byte(config))
		if err != nil {
			t.Fatal(err)
		}
		tree := gittree.FromMap(map[string]string{"a/Containerfile": "FROM scratch\nCOPY link /\n", "a/real/file": text})
		tree.Link("a/link", "real")
		g, err := New(tree, c)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	if got := changed(t, at("1"), at("2")); got != "image.a" {
		t.Errorf("got %q, want image.a", got)
	}
}

// A RUN doesn't see an arg that comes after it.
func TestArgMovesPastRun(t *testing.T) {
	at := func(text string) *Graph { return graph(t, with(map[string]string{"other/Containerfile": text})) }
	before, after := at("FROM scratch\nARG X=1\nRUN x\n"), at("FROM scratch\nRUN x\nARG X=1\n")
	if got := changed(t, before, after); got != "image.other test.other" {
		t.Errorf("got %q", got)
	}
}

func graph(t *testing.T, files map[string]string) *Graph {
	t.Helper()
	g, err := build(files)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func build(files map[string]string) (*Graph, error) {
	config, err := ParseConfig([]byte(files["otary.toml"]))
	if err != nil {
		return nil, err
	}
	return New(gittree.FromMap(files), config)
}

// changed lists what isn't skipped, and checks that each one has a reason.
func changed(t *testing.T, old, now *Graph) string {
	t.Helper()
	var names []string
	for _, r := range Compare(old, now) {
		if r.Action == "skip" {
			continue
		}
		names = append(names, r.Name)
		if len(r.Reasons) == 0 || slices.Contains(r.Reasons, "") {
			t.Errorf("%s has no reason", r.Name)
		}
	}
	return strings.Join(names, " ")
}

// A wrong skip is the worst bug, because nobody sees it. So change each file, one at a time.
func TestEveryFile(t *testing.T) {
	want := map[string]string{
		"app/README.md":             fromApp, // the pattern counts as the whole context
		"app/conf/app.conf":         fromApp,
		"keys/app.pem":              fromApp,
		"base/README.md":            "",
		"base/notes.txt":            "",
		"base/rootfs/etc/demo.conf": "image.base image.app test.app",
		"docs/guide.md":             "",
		"other/file":                "image.other test.other",
		"other/not-copied":          "",
		"test/run":                  "test.app",
	}
	old := graph(t, repo)
	for name, text := range repo {
		if name == "otary.toml" || strings.HasSuffix(name, "Containerfile") {
			continue // TestEveryInstruction and TestConfigChanges
		}
		nodes, ok := want[name]
		if !ok {
			t.Errorf("%s: this test doesn't say what depends on it", name)
			continue
		}
		if got := changed(t, old, graph(t, with(map[string]string{name: text + "x"}))); got != nodes {
			t.Errorf("%s: got %q, want %q", name, got, nodes)
		}
	}
}

// Change each line of each Containerfile, one at a time. Either something notices, or it's an error,
// or the line is one of those that don't count. All of app/Containerfile does: its COPY has a pattern, so
// the whole context counts, with the Containerfile.
func TestEveryInstruction(t *testing.T) {
	ignored := []string{
		"# The base.",
		"    # A comment inside an instruction.",
		"ARG TOOL_FROM=tool", // the config sets it
		"COPY notes.txt /",   // in the stage that nobody uses
		"FROM docker.io/library/debian:forky AS unused",
	}
	lastWord := regexp.MustCompile(`\w(\W*)$`)
	old := graph(t, repo)
	seen := map[string]bool{}
	for name, text := range repo {
		if !strings.HasSuffix(name, "Containerfile") {
			continue
		}
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		for i, line := range lines {
			edited := slices.Clone(lines)
			edited[i] = lastWord.ReplaceAllString(line, "zz$1")
			if edited[i] == line {
				edited[i] = line + "zz"
			}
			now, err := build(with(map[string]string{name: strings.Join(edited, "\n") + "\n"}))
			noticed := err != nil || changed(t, old, now) != ""
			if expected := !slices.Contains(ignored, line); noticed != expected {
				t.Errorf("%s:%d: %q: noticed is %v, want %v", name, i+1, line, noticed, expected)
			}
			seen[line] = true
		}
	}
	for _, line := range ignored {
		if !seen[line] {
			t.Errorf("%q isn't in the repository any more", line)
		}
	}
}

func TestReasons(t *testing.T) {
	base := repo["base/Containerfile"]
	for name, tc := range map[string]struct {
		changes map[string]string
		node    string
		want    []string
	}{
		"its own arg": {map[string]string{"base/Containerfile": strings.Replace(base, "v1.0.0", "v1.0.1", 1)},
			"image.tool", []string{"TOOL_VERSION v1.0.0 -> v1.0.1"}},
		"an arg far below": {map[string]string{"base/Containerfile": strings.Replace(base, "v1.0.0", "v1.0.1", 1)},
			"test.app", []string{"TOOL_VERSION v1.0.0 -> v1.0.1 (tool > base > app)"}},
		"its own and below": {map[string]string{"base/rootfs/etc/demo.conf": "x", "base/rootfs/etc/new": "x", "test/run": "x"},
			"test.app", []string{"test/run", "base/rootfs/etc/demo.conf and 1 more (base > app)"}},
		"an instruction": {map[string]string{"other/Containerfile": repo["other/Containerfile"] + "RUN x\n"},
			"test.other", []string{"other/Containerfile (other)"}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, r := range Compare(graph(t, repo), graph(t, with(tc.changes))) {
				if r.Name == tc.node && !slices.Equal(r.Reasons, tc.want) {
					t.Errorf("got %q, want %q", r.Reasons, tc.want)
				}
			}
		})
	}
}

func TestConfigChanges(t *testing.T) {
	old := graph(t, repo)
	for name, tc := range map[string]struct{ from, to, want string }{
		"a new image in a test":       {`images = ["other"]`, `images = ["other", "base"]`, "test.other"},
		"an image out of a test":      {`images = ["app"]`, `images = []`, "test.app"},
		"another target":              {`target = "tool"`, `target = "compile"`, all},
		"an arg":                      {`args = { TOOL_FROM = "image.tool" }`, `args = { TOOL_FROM = "image.tool", MODE = "loud" }`, "image.base image.app test.app"},
		"a new image":                 {"[test.app]", "[image.new]\ncontext = \"other\"\n[test.app]", "image.new"},
		"the same place in a context": {`["keys/app.pem"]`, `["keys"]`, ""},
		"another place in a context":  {`["keys/app.pem"]`, `["."]`, fromApp},
		"a comment":                   {"[test.app]", "# hello\n[test.app]", ""},
	} {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(repo["otary.toml"], tc.from, tc.to, 1)
			if got := changed(t, old, graph(t, with(map[string]string{"otary.toml": text}))); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIgnoreFile(t *testing.T) {
	now := graph(t, with(map[string]string{"other/.containerignore": "file"}))
	if got := changed(t, graph(t, repo), now); got != "image.other test.other" {
		t.Errorf("got %q", got)
	}
}

func TestErrors(t *testing.T) {
	for name, tc := range map[string]struct{ file, from, to, want string }{
		"unknown field":       {"otary.toml", `context = "other"`, "context = \"other\"\nstage = \"x\"", "unknown field image.other.stage"},
		"unknown image":       {"otary.toml", `"image.base"`, `"image.bse"`, "image.bse, which doesn't exist"},
		"unknown test image":  {"otary.toml", `images = ["other"]`, `images = ["othr"]`, "image.othr, which doesn't exist"},
		"no context":          {"otary.toml", `context = "other"`, "", "image.other has no context"},
		"no Containerfile":    {"otary.toml", `context = "other"`, `context = "docs"`, "docs/Containerfile: no such file"},
		"no such test file":   {"otary.toml", `files = ["test"]`, `files = ["tset"]`, "git has no file at tset"},
		"not in git":          {"other/Containerfile", "COPY file /", "COPY built-earlier /", "git has no file at other/built-earlier"},
		"two files, one name": {"otary.toml", `["keys/app.pem"]`, `["app/README.md", "base/README.md"]`, "context keys: app/README.md and base/README.md would both be README.md"},
		"a cycle":             {"otary.toml", "target = \"tool\"", "args = { TOOL_FROM = \"image.base\" }", "needs itself"},
	} {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(repo[tc.file], tc.from, tc.to, 1)
			if _, err := build(with(map[string]string{tc.file: text})); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// The hash has to say which context a file goes in.
func TestSwappedContexts(t *testing.T) {
	at := func(a, b string) *Graph {
		return graph(t, map[string]string{
			"otary.toml":      "[image.x]\ncontext = \"x\"\ncontexts = { a = [\"" + a + "\"], b = [\"" + b + "\"] }\n",
			"x/Containerfile": "FROM scratch\nCOPY --from=a f /a\nCOPY --from=b f /b\n",
			"one/f":           "1",
			"two/f":           "2",
		})
	}
	if got := changed(t, at("one", "two"), at("two", "one")); got != "image.x" {
		t.Errorf("got %q, want image.x", got)
	}
}

func TestRecipe(t *testing.T) {
	g := graph(t, with(map[string]string{"app/.containerignore": "README.md"}))
	got := g.Nodes["image.app"].Recipe
	want := &Recipe{
		Files: map[string]string{
			"Containerfile": "app/Containerfile", "README.md": "app/README.md", "conf/app.conf": "app/conf/app.conf",
			".containerignore": "app/.containerignore",
		},
		Args: map[string]string{}, Images: map[string]string{"BASE": "base"},
		Contexts: map[string]map[string]string{"keys": {"app.pem": "keys/app.pem"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("app:\ngot  %+v\nwant %+v", got, want)
	}

	got = g.Nodes["image.tool"].Recipe
	want = &Recipe{
		Target: "tool", Files: map[string]string{"Containerfile": "base/Containerfile"},
		Args: map[string]string{}, Images: map[string]string{}, Contexts: map[string]map[string]string{},
		Bases: []containerfile.Base{{Ref: "docker.io/library/debian:forky"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tool:\ngot  %+v\nwant %+v", got, want)
	}

	got = graph(t, pinned).Nodes["image.base"].Recipe
	if want := map[string]string{"DEBIAN": "example.com/debian@sha256:" + sumA, "TOOL": "v1.0.0", "TOOL_COMMIT": commitA, "DATE": "20261218T000000Z"}; !reflect.DeepEqual(got.Args, want) {
		t.Errorf("args: got %q, want %q", got.Args, want)
	}
}

// When the older version can't be read, nothing matches it.
func TestOldVersionWithAnError(t *testing.T) {
	files := with(map[string]string{"base/Containerfile": "FROM scratch\n"})
	config, err := ParseConfig([]byte(files["otary.toml"]))
	if err != nil {
		t.Fatal(err)
	}
	old := NewPartial(gittree.FromMap(files), config)
	if got := changed(t, old, graph(t, repo)); got != all {
		t.Errorf("got %q, want %q", got, all)
	}
}
