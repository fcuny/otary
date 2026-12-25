package containerfile

import (
	"maps"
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
`
	r := read(t, text, Options{Args: map[string]string{"BASE": "image.x"}, ReleaseArgs: []string{"RELEASE", "NO_DEFAULT"}})
	want := map[string]string{
		"BASE": "image.x", "GLOBAL": "global", "GLOBAL in stage 1": "own",
		"SAME in stage a": "first", "SAME in stage 1": "second",
		"RELEASE in stage 1": "1", "NO_DEFAULT": "(no value)", "TARGETARCH": "(set by podman)",
	}
	if !maps.Equal(r.Args, want) {
		t.Errorf("got  %q\nwant %q", r.Args, want)
	}
}

func TestGivenArgWins(t *testing.T) {
	r := read(t, "ARG A=1\nFROM scratch\nARG A=2", Options{Args: map[string]string{"A": "3"}})
	if want := map[string]string{"A": "3"}; !maps.Equal(r.Args, want) {
		t.Errorf("got %q, want %q", r.Args, want)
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
		"no value":                      {"FROM scratch\nARG X", Options{}, "ARG X has no value"},
		"undeclared in FROM":            {"FROM ${X}", Options{}, "X isn't declared"},
		"typo in the config":            {"FROM scratch", Options{Args: map[string]string{"X": "1"}}, "no ARG declares it"},
		"typo in a release arg":         {"FROM scratch", Options{ReleaseArgs: []string{"X"}}, "no ARG declares it"},
		"no such stage":                 {"FROM scratch AS a", Options{Target: "b"}, "no stage is named b"},
		"onbuild":                       {"FROM scratch\nONBUILD COPY a b", Options{}, "not supported"},
		"mount from a variable":         {"FROM scratch\nRUN --mount=type=bind,from=$X,target=/x y", Options{}, "doesn't support variable expansion"},
		"copy from a variable":          {"FROM scratch\nCOPY --from=$X a b", Options{}, "isn't an ARG"},
		"a stage for each architecture": {"FROM scratch AS x-arm64\nFROM x-${TARGETARCH}", Options{}, "depends on an arg that podman sets"},
		"a copy for each architecture":  {"FROM scratch AS x-arm64\nFROM scratch\nARG TARGETARCH\nCOPY --from=x-$TARGETARCH a b", Options{}, "depends on an arg that podman sets"},
		"two meanings":                  {"FROM scratch AS keys\nFROM scratch\nCOPY --from=keys a b", Options{Contexts: []string{"keys"}}, "both a stage and a named context"},
		"nothing":                       {"# only a comment", Options{}, "file with no instructions"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Read([]byte(tc.text), tc.o)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}
