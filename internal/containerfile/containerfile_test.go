package containerfile

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func read(t *testing.T, text string, o Options) *Reads {
	t.Helper()
	r, err := Read([]byte(text), o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPaths(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"copy":                    {"FROM scratch\nCOPY a b/ /dst/", []string{"a", "b/"}},
		"copy as JSON":            {"FROM scratch\nCOPY [\"a b\", \"/dst\"]", []string{"a b"}},
		"copy with flags":         {"FROM scratch\nCOPY --chmod=755 --chown=0:0 a /dst", []string{"a"}},
		"pattern":                 {"FROM scratch\nCOPY conf/*.toml /dst/", []string{"."}},
		"variable":                {"FROM scratch\nARG X=a\nCOPY $X /dst/", []string{"."}},
		"from a stage":            {"FROM scratch AS s\nFROM scratch\nCOPY --from=s /a /b", nil},
		"heredoc":                 {"FROM scratch\nCOPY <<EOF /dst\nhello\nEOF", nil},
		"add":                     {"FROM scratch\nADD a.tar /", []string{"a.tar"}},
		"add a URL":               {"FROM scratch\nADD https://example.com/a /a", nil},
		"bind mount":              {"FROM scratch\nRUN --mount=type=bind,source=src,target=/src make", []string{"src"}},
		"bind mount of it all":    {"FROM scratch\nRUN --mount=type=bind,target=/src make", []string{""}},
		"bind mount, variable":    {"FROM scratch\nRUN --mount=type=bind,source=$HOME,target=/src make", []string{"."}},
		"other mounts":            {"FROM scratch\nRUN --mount=type=tmpfs,target=/a --mount=type=cache,target=/b --mount=type=secret,id=k make", nil},
		"a stage nobody uses":     {"FROM scratch AS unused\nCOPY a /\nFROM scratch\nCOPY b /", []string{"b"}},
		"bind mount from a stage": {"FROM scratch AS s\nCOPY a /\nFROM scratch\nRUN --mount=type=bind,from=s,target=/s make", []string{"a"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := read(t, tc.text, Options{}).Paths; !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStages(t *testing.T) {
	const text = `
FROM scratch AS one
RUN one
FROM scratch AS two
RUN two
FROM one AS three
RUN three
FROM scratch
COPY --from=1 / /
RUN four
`
	for target, want := range map[string]string{"": "two four", "one": "one", "three": "one three", "ONE": "one", "2": "one three"} {
		r := read(t, text, Options{Target: target})
		var ran []string
		for _, i := range r.Instructions {
			if cmd, ok := strings.CutPrefix(i, "RUN "); ok {
				ran = append(ran, cmd)
			}
		}
		if got := strings.Join(ran, " "); got != want {
			t.Errorf("target %q: got %q, want %q", target, got, want)
		}
	}
}

// Its own name is the image that a stage starts from, not the stage.
func TestStageNamedAfterItsImage(t *testing.T) {
	r := read(t, "FROM debian AS debian\nRUN x\nFROM debian\nRUN y", Options{})
	if want := []string{"FROM debian: the tag can move"}; !slices.Equal(r.Unpinned, want) {
		t.Errorf("got %q, want %q", r.Unpinned, want)
	}
}

func TestArgs(t *testing.T) {
	const text = `
ARG GLOBAL=global
ARG BASE=scratch
ARG UNUSED=unused
FROM ${BASE} AS a
ARG GLOBAL
ARG SAME=first
FROM a
ARG SAME=second
ARG GLOBAL=own
ARG RELEASE=1
ARG NO_DEFAULT
ARG TARGETARCH
ARG TARGETOS=mine
ARG SAME=second
ARG SAME=third
`
	r := read(t, text, Options{Args: map[string]string{"BASE": "image.x"}, ReleaseArgs: []string{"RELEASE", "NO_DEFAULT"}})
	want := map[string]string{
		"BASE": "image.x", "GLOBAL": "global", "GLOBAL in stage 1": "own",
		"SAME in stage a": "first", "SAME in stage 1": "second",
		"SAME in stage 1 again": "second", "SAME in stage 1 again again": "third",
		"RELEASE in stage 1": "(set for each release) 1", "NO_DEFAULT": "(set for each release)",
		"TARGETARCH": "(set by podman)", "TARGETOS in stage 1": "(set by podman) mine",
	}
	if !maps.Equal(r.Args, want) {
		t.Errorf("got  %q\nwant %q", r.Args, want)
	}
	if !slices.Equal(r.NoValue, []string{"NO_DEFAULT"}) {
		t.Errorf("without a value: got %q", r.NoValue)
	}
}

func TestGivenArgWins(t *testing.T) {
	r := read(t, "ARG A=1\nFROM scratch\nARG A=2", Options{Args: map[string]string{"A": "3"}})
	if want := map[string]string{"A": "3"}; !maps.Equal(r.Args, want) {
		t.Errorf("got %q, want %q", r.Args, want)
	}
}

// Each pair gives two images, so nothing may take one for the other.
func TestDifferentBuilds(t *testing.T) {
	for name, tc := range map[string]struct{ a, b string }{
		"an instruction in another stage": {"FROM scratch AS a\nRUN x\nFROM scratch\nCOPY --from=a / /\nRUN y\n", "FROM scratch AS a\nRUN x\nRUN y\nFROM scratch\nCOPY --from=a / /\n"},
		"the first of two defaults":       {"FROM scratch\nARG X=1\nRUN x\nARG X=2\nRUN y\n", "FROM scratch\nARG X=3\nRUN x\nARG X=2\nRUN y\n"},
		"the last of three defaults":      {"FROM scratch\nARG X=1\nARG X=2\nARG X=1\nRUN x\n", "FROM scratch\nARG X=1\nARG X=2\nARG X=2\nRUN x\n"},
		"the order of two defaults":       {"ARG X=1\nFROM scratch\nARG X\nRUN x\nARG X=2\n", "ARG X=1\nFROM scratch\nARG X=2\nRUN x\nARG X\n"},
	} {
		if reflect.DeepEqual(read(t, tc.a, Options{}), read(t, tc.b, Options{})) {
			t.Errorf("%s: no difference", name)
		}
	}
}

func TestBases(t *testing.T) {
	const text = `ARG BASE=example.com/a
ARG OTHER=image.x
FROM ${BASE} AS a
FROM --platform=linux/amd64 example.com/b AS b
FROM --platform=$BUILDPLATFORM example.com/c AS c
FROM example.com/unused AS unused
FROM ${OTHER} AS d
FROM keys AS e
FROM scratch AS f
FROM a
COPY --from=b / /
COPY --from=c / /
COPY --from=d / /
COPY --from=e / /
COPY --from=f / /
COPY --from=example.com/files / /
`
	want := []Base{{"example.com/a", ""}, {"example.com/b", "linux/amd64"}, {"example.com/c", ""}}
	if got := read(t, text, Options{Contexts: []string{"keys"}}).Bases; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPlatforms(t *testing.T) {
	const amd, arm = "linux/amd64", "linux/arm64/v8"
	const text = "ARG P=" + amd + "\nFROM --platform=$P x AS a\nFROM --platform=" + arm + " x AS b\nFROM a AS c\nCOPY --from=b / /\nFROM --platform=$TARGETPLATFORM b AS d\nFROM --platform=" + arm + " a AS e\nFROM x AS f\nCOPY --from=a / /\n"
	for target, want := range map[string][]string{"a": {amd}, "c": {amd}, "d": {arm}, "e": {arm, amd}, "f": nil, "": nil} {
		if got := read(t, text, Options{Target: target}).Platforms; !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", target, got, want)
		}
	}
}

func TestArgInADefault(t *testing.T) {
	r := read(t, "ARG X=a\nARG Y=example.com/$X\nARG Z=$Y\nFROM $Z\n", Options{Args: map[string]string{"X": "b"}})
	if want := []Base{{"example.com/b", ""}}; !slices.Equal(r.Bases, want) {
		t.Errorf("got %q, want %q", r.Bases, want)
	}
}

// The default of a release arg isn't what the release reads.
func TestPathFromReleaseArg(t *testing.T) {
	r := read(t, "FROM scratch\nARG V=1\nRUN --mount=type=bind,source=dir-$V,target=/x y\n", Options{ReleaseArgs: []string{"V"}})
	if !slices.Equal(r.Paths, []string{"."}) {
		t.Errorf("got %q, want the whole context", r.Paths)
	}
}

func TestSecrets(t *testing.T) {
	const text = `
FROM scratch AS signed
RUN --mount=type=secret,id=key --mount=type=tmpfs,target=/t sign
RUN --mount=type=ssh fetch
RUN --mount=type=secret,id=key sign again
FROM scratch AS plain
RUN x
`
	for target, want := range map[string][]string{"signed": {"secret key", "ssh"}, "plain": nil} {
		if got := read(t, text, Options{Target: target}).Secrets; !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", target, got, want)
		}
	}
}

func TestUnpinned(t *testing.T) {
	const digest = "@sha256:27de8cf007d639078b806018288026ddb817547627de8cf007d639078b806018"
	for text, want := range map[string]int{
		"FROM debian":          1,
		"FROM debian" + digest: 0,
		"FROM scratch\nCOPY --from=busybox /a /a":                                                      1,
		"FROM scratch\nRUN --mount=type=bind,from=busybox,target=/b x":                                 1,
		"FROM scratch\nADD https://example.com/a /a":                                                   1,
		"FROM scratch\nADD --checksum=sha256:" + strings.Repeat("a", 64) + " https://example.com/a /a": 0,
		"FROM debian AS unused\nFROM scratch":                                                          0,
	} {
		if got := read(t, text, Options{}).Unpinned; len(got) != want {
			t.Errorf("%q: got %q, want %d", text, got, want)
		}
	}
}

func TestErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		o    Options
		want string
	}{
		"no value":                                    {"FROM scratch\nARG X", Options{}, "ARG X has no value"},
		"undeclared in FROM":                          {"FROM ${X}", Options{}, "X isn't declared"},
		"typo in the config":                          {"FROM scratch", Options{Args: map[string]string{"X": "1"}}, "the build doesn't use it"},
		"typo in a release arg":                       {"FROM scratch", Options{ReleaseArgs: []string{"X"}}, "the build doesn't use it"},
		"no such stage":                               {"FROM scratch AS a", Options{Target: "b"}, "no stage is named b"},
		"onbuild":                                     {"FROM scratch\nONBUILD COPY a b", Options{}, "not supported"},
		"mount from a variable":                       {"FROM scratch\nRUN --mount=type=bind,from=$X,target=/x y", Options{}, "doesn't support variable expansion"},
		"copy from a variable":                        {"FROM scratch\nCOPY --from=$X a b", Options{}, "isn't an ARG"},
		"a stage for each architecture":               {"FROM scratch AS x-arm64\nFROM x-${TARGETARCH}", Options{}, "depends on an arg that podman sets"},
		"a copy for each architecture":                {"FROM scratch AS x-arm64\nFROM scratch\nARG TARGETARCH\nCOPY --from=x-$TARGETARCH a b", Options{}, "depends on an arg that podman sets"},
		"an arg only before FROM":                     {"ARG X=1\nFROM scratch\nLABEL x=$X", Options{ReleaseArgs: []string{"X"}}, "the build doesn't use it"},
		"an arg in an unused default":                 {"ARG X=1\nARG Y=$X\nFROM scratch\nLABEL x=$X", Options{Args: map[string]string{"X": "2"}}, "the build doesn't use it"},
		"an arg of another stage":                     {"FROM scratch AS a\nFROM scratch\nARG X", Options{Target: "a", Args: map[string]string{"X": "1"}}, "the build doesn't use it"},
		"a default that podman ignores":               {"ARG TARGETARCH=x\nFROM scratch AS a-x\nFROM a-${TARGETARCH}", Options{}, "depends on an arg that podman sets"},
		"a default that podman ignores, in a copy":    {"FROM scratch AS a-x\nFROM scratch\nARG TARGETARCH=x\nCOPY --from=a-$TARGETARCH a b", Options{}, "depends on an arg that podman sets"},
		"a stage for each release":                    {"ARG X=a\nFROM scratch AS a\nFROM $X", Options{ReleaseArgs: []string{"X"}}, "or that each release sets"},
		"a stage for each release, without a default": {"ARG X\nFROM scratch AS a\nFROM $X", Options{ReleaseArgs: []string{"X"}}, "or that each release sets"},
		"a stage from a default with a release arg":   {"ARG X=a\nARG Y=s-$X\nFROM scratch AS s-a\nFROM $Y", Options{ReleaseArgs: []string{"X"}}, "or that each release sets"},
		"two meanings":                                {"FROM scratch AS keys\nFROM scratch\nCOPY --from=keys a b", Options{Contexts: []string{"keys"}}, "both a stage and a named context"},
		"nothing":                                     {"# only a comment", Options{}, "file with no instructions"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Read([]byte(tc.text), tc.o)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}
