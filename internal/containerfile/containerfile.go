// Package containerfile finds what a build can see: the instructions that it runs, the args that it
// gets and the files that it reads. It has no I/O.
//
// When it can't tell, it says that the build reads more than it does, or fails. The first costs a
// build. A wrong answer the other way skips one, and nobody sees it.
package containerfile

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/moby/buildkit/frontend/dockerfile/shell"
)

// Options is how the image is built.
type Options struct {
	Target      string            // the stage to build, or the last one
	Args        map[string]string // the values of --build-arg
	ReleaseArgs []string          // args that get another value for each release. Only their default counts
	Contexts    []string          // the names given to --build-context
}

// Reads is what a build can see.
type Reads struct {
	Instructions []string          // of the stages that the build needs, without the defaults of the args
	Args         map[string]string // the value of each arg, by name, or "NAME in stage STAGE" for a stage's own default
	Paths        []string          // what it reads from its context: files or folders, or "." for all of it
	Contexts     []string          // the named contexts that it uses
	Secrets      []string          // the secrets and the SSH agents that it needs
	NoValue      []string          // the release args without a default
	Bases        []Base            // the images from elsewhere that its stages start from
	Platforms    []string          // each --platform of the last stage, and of the stages that it starts from
	Unpinned     []string          // what can change while all of the above stays the same
}

// Base is an image from elsewhere in a FROM, with its --platform if it has one.
type Base struct{ Ref, Platform string }

// Podman gives these args a value when the Containerfile declares them.
var platformArgs = []string{
	"TARGETPLATFORM", "TARGETOS", "TARGETARCH", "TARGETVARIANT",
	"BUILDPLATFORM", "BUILDOS", "BUILDARCH", "BUILDVARIANT",
}

// These stand for a value that otary can't know. The default comes after them.
const (
	setByPodman   = "(set by podman)"
	setForRelease = "(set for each release)"
)

func unknown(s string) bool {
	return strings.Contains(s, setByPodman) || strings.Contains(s, setForRelease)
}

var remote = regexp.MustCompile(`^(https?|git|ssh)://|^git@`)

// Read finds what building the Containerfile can see.
func Read(text []byte, o Options) (*Reads, error) {
	parsed, err := parser.Parse(bytes.NewReader(text))
	if err != nil {
		return nil, err
	}
	stages, globals, err := instructions.Parse(parsed.AST, nil)
	if err != nil {
		return nil, err
	}
	if len(stages) == 0 {
		return nil, fmt.Errorf("no FROM")
	}
	r := &reader{
		Options: o, stages: stages, globals: map[string]*string{}, seen: map[int]bool{},
		used: map[string]bool{}, usedBy: map[string]map[string]bool{},
		lex:   shell.NewLex(parsed.EscapeToken),
		reads: &Reads{Args: map[string]string{}, Instructions: []string{"escape " + string(parsed.EscapeToken)}},
	}
	for _, g := range globals {
		for _, a := range g.Args {
			if a.Value == nil {
				r.globals[a.Key] = nil
				continue
			}
			v, err := r.expand(*a.Value, r.global)
			if err != nil {
				return nil, fmt.Errorf("ARG %s: %w", a.Key, err)
			}
			r.globals[a.Key] = &v
			r.usedBy[a.Key], r.used = r.used, map[string]bool{}
		}
	}

	target := len(stages) - 1
	if o.Target != "" {
		if target = r.find(o.Target, len(stages)); target < 0 {
			return nil, fmt.Errorf("no stage is named %s", o.Target)
		}
	}
	if err := r.visit(target); err != nil {
		return nil, err
	}
	for i := target; i >= 0; {
		base, platform, err := r.from(i)
		if err != nil {
			return nil, err
		}
		if platform != "" {
			r.reads.Platforms = append(r.reads.Platforms, platform)
		}
		i = r.find(base, i)
	}
	for _, name := range slices.Concat(slices.Sorted(maps.Keys(r.Args)), r.ReleaseArgs) {
		if !r.used[name] {
			return nil, fmt.Errorf("the config sets %s, but the build doesn't use it: a stage that needs it has to declare it with ARG, after its FROM", name)
		}
	}
	slices.Sort(r.reads.Paths)
	r.reads.Paths = slices.Compact(r.reads.Paths)
	return r.reads, nil
}

type reader struct {
	Options
	stages  []instructions.Stage
	globals map[string]*string // the args before the first FROM, with their defaults
	seen    map[int]bool
	used    map[string]bool            // the args that the build uses
	usedBy  map[string]map[string]bool // the ones in the default of each global arg
	lex     *shell.Lex
	reads   *Reads
}

// value is what an arg expands to. Podman's order is --build-arg, the stage's own default, then the global one.
func (r *reader) value(name, stage string, own *string) (string, error) {
	r.used[name] = true
	key := name
	given, isGiven := r.Args[name]
	byPodman, release := slices.Contains(platformArgs, name), slices.Contains(r.ReleaseArgs, name)
	var v string
	switch {
	case isGiven:
		v = given
	case own != nil: // another stage can have another default
		key, v = name+" in stage "+stage, *own
		for _, ok := r.reads.Args[key]; ok; _, ok = r.reads.Args[key] {
			key += " again" // a stage can declare an arg twice
		}
	case r.globals[name] != nil:
		v = *r.globals[name]
		maps.Copy(r.used, r.usedBy[name])
	case release:
		if !slices.Contains(r.reads.NoValue, name) {
			r.reads.NoValue = append(r.reads.NoValue, name)
		}
	case !byPodman:
		return "", fmt.Errorf("ARG %s has no value: give it a default, or set it in the config", name)
	}
	if byPodman && !isGiven { // Podman ignores the default
		v = strings.TrimSpace(setByPodman + " " + v)
	} else if release {
		v = strings.TrimSpace(setForRelease + " " + v)
	}
	r.reads.Args[key] = v
	return v, nil
}

// global is the value of an arg in a FROM.
func (r *reader) global(name string) (string, error) {
	if _, ok := r.globals[name]; !ok && !slices.Contains(platformArgs, name) {
		return "", fmt.Errorf("%s isn't declared before the first FROM", name)
	}
	return r.value(name, "", nil)
}

// expand replaces the variables in a word. A variable that lookup doesn't know is an error.
func (r *reader) expand(word string, lookup func(string) (string, error)) (string, error) {
	env := &env{lookup: lookup}
	out, _, err := r.lex.ProcessWord(word, env)
	if err == nil {
		err = env.err
	}
	return out, err
}

type env struct {
	lookup func(string) (string, error)
	err    error
}

func (e *env) Get(name string) (string, bool) {
	v, err := e.lookup(name)
	if err != nil {
		e.err = err
	}
	return v, err == nil
}

func (e *env) Keys() []string { return nil }

// find returns the last stage before limit with this name or number, or -1.
func (r *reader) find(ref string, limit int) int {
	for i := limit - 1; i >= 0; i-- {
		if strings.EqualFold(r.stages[i].Name, ref) {
			return i
		}
	}
	if n, err := strconv.Atoi(ref); err == nil && n >= 0 && n < limit {
		return n
	}
	return -1
}

// use follows what a FROM, a COPY or a mount refers to: a stage, a named context or an image.
func (r *reader) use(ref string, current int) error {
	i := r.find(ref, current)
	switch {
	case strings.Contains(ref, "$"):
		return fmt.Errorf("can't tell what %s refers to", ref)
	case unknown(ref): // it could be a stage, whose files have to count
		return fmt.Errorf("%s depends on an arg that podman sets, or that each release sets", ref)
	case i >= 0 && slices.Contains(r.Contexts, ref):
		return fmt.Errorf("%s is both a stage and a named context", ref)
	case i >= 0:
		return r.visit(i)
	case ref == "scratch":
	case slices.Contains(r.Contexts, ref):
		if !slices.Contains(r.reads.Contexts, ref) {
			r.reads.Contexts = append(r.reads.Contexts, ref)
		}
	case strings.HasPrefix(ref, "image."): // the args have it
	case !strings.Contains(ref, "@sha256:"):
		r.unpinned("FROM " + ref + ": the tag can move")
	}
	return nil
}

func (r *reader) unpinned(what string) {
	if !slices.Contains(r.reads.Unpinned, what) {
		r.reads.Unpinned = append(r.reads.Unpinned, what)
	}
}

// from returns what a stage starts from, and its --platform. That's empty for the one of the machine.
func (r *reader) from(i int) (base, platform string, err error) {
	s := r.stages[i]
	if base, err = r.expand(s.BaseName, r.global); err != nil {
		return "", "", fmt.Errorf("FROM: %w", err)
	}
	if platform, err = r.expand(s.Platform, r.global); err != nil {
		return "", "", fmt.Errorf("FROM --platform: %w", err)
	}
	if unknown(platform) {
		platform = ""
	}
	return base, platform, nil
}

func (r *reader) visit(i int) error {
	if r.seen[i] {
		return nil
	}
	r.seen[i] = true
	s := r.stages[i]
	name := s.Name
	if name == "" {
		name = strconv.Itoa(i)
	}
	fail := func(what string, err error) error { return fmt.Errorf("stage %s: %s: %w", name, what, err) }

	base, platform, err := r.from(i)
	if err != nil {
		return fmt.Errorf("stage %s: %w", name, err)
	}
	if err := r.use(base, i); err != nil {
		return err
	}
	if r.find(base, i) < 0 && base != "scratch" && !slices.Contains(r.Contexts, base) && !strings.HasPrefix(base, "image.") {
		r.reads.Bases = append(r.reads.Bases, Base{base, platform})
	}
	r.reads.Instructions = append(r.reads.Instructions, "stage "+name, s.SourceCode)

	args := map[string]string{} // the ones declared so far
	lookup := func(name string) (string, error) {
		if v, ok := args[name]; ok {
			return v, nil
		}
		return "", fmt.Errorf("%s isn't an ARG of this stage", name)
	}
	for _, c := range s.Commands {
		if arg, ok := c.(*instructions.ArgCommand); ok {
			for _, a := range arg.Args {
				v, err := r.value(a.Key, name, a.Value)
				if err != nil {
					return fail("ARG", err)
				}
				args[a.Key] = v
				// Args has the default. The place counts: an earlier RUN doesn't see the arg.
				line := "ARG " + a.Key
				if a.Value != nil {
					line += " with a default"
				}
				r.reads.Instructions = append(r.reads.Instructions, line)
			}
			continue
		}
		r.reads.Instructions = append(r.reads.Instructions, fmt.Sprint(c))
		if err := r.command(c, i, lookup); err != nil {
			return fail(strings.ToUpper(c.Name()), err)
		}
	}
	// A COPY --from puts its stage in the middle of this one, so the end of each has to show.
	r.reads.Instructions = append(r.reads.Instructions, "end of stage "+name)
	return nil
}

func (r *reader) command(c instructions.Command, stage int, lookup func(string) (string, error)) error {
	copyFrom := func(from string) error {
		from, err := r.expand(from, lookup)
		if err != nil {
			return err
		}
		return r.use(from, stage)
	}
	sources := func(s instructions.SourcesAndDest) {
		for _, h := range s.SourceContents {
			r.reads.Instructions = append(r.reads.Instructions, "heredoc "+h.Path, h.Data)
		}
		for _, p := range s.SourcePaths {
			r.path(p)
		}
	}
	switch c := c.(type) {
	case *instructions.CopyCommand:
		if c.From != "" {
			return copyFrom(c.From)
		}
		sources(c.SourcesAndDest)
	case *instructions.AddCommand:
		local := c.SourcesAndDest
		local.SourcePaths = nil
		for _, p := range c.SourcePaths {
			if !remote.MatchString(p) {
				local.SourcePaths = append(local.SourcePaths, p)
			} else if c.Checksum == "" {
				r.unpinned("ADD " + p + ": no --checksum")
			}
		}
		sources(local)
	case *instructions.RunCommand:
		for _, f := range c.Files {
			r.reads.Instructions = append(r.reads.Instructions, "heredoc "+f.Name, f.Data)
		}
		// The parser only knows the type and the source of a mount after this.
		// A variable that isn't an ARG stays as it is. It only matters in from and source.
		keep := func(name string) (string, error) {
			if v, err := lookup(name); err == nil {
				return v, nil
			}
			return "$" + name, nil
		}
		if err := c.Expand(func(word string) (string, error) { return r.expand(word, keep) }); err != nil {
			return err
		}
		for _, m := range instructions.GetMounts(c) {
			switch {
			case m.From != "":
				if err := r.use(m.From, stage); err != nil {
					return err
				}
			case m.Type == instructions.MountTypeBind:
				r.path(m.Source)
			case m.Type == instructions.MountTypeSecret || m.Type == instructions.MountTypeSSH:
				if what := strings.TrimSpace(string(m.Type) + " " + m.CacheID); !slices.Contains(r.reads.Secrets, what) {
					r.reads.Secrets = append(r.reads.Secrets, what)
				}
			}
		}
	case *instructions.OnbuildCommand:
		return fmt.Errorf("not supported: it would run in the images built on this one")
	}
	return nil
}

// path adds something that the build reads from its context. A pattern or a variable could match
// anything, so it counts as the whole context.
func (r *reader) path(p string) {
	if strings.ContainsAny(p, "*?[\\$\"'") || unknown(p) {
		p = "."
	}
	r.reads.Paths = append(r.reads.Paths, p)
}
