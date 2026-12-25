package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/distribution/reference"
	"github.com/spf13/cobra"

	"fcuny.net/otary/internal/containerfile"
	"fcuny.net/otary/internal/gittree"
	"fcuny.net/otary/internal/plan"
)

// imageRepo is where Podman keeps the images. The tag is the hash.
const imageRepo = "localhost/otary/"

func newBuildCommand() *cobra.Command {
	var repo, tag string
	var releaseArgs []string
	cmd := &cobra.Command{
		Use:   "build NAME...",
		Short: "Build images with Podman, after the images that they need",
		Long: `Build skips an image that Podman already has with the same hash. Podman only gets
the files that the hash covers, from the working tree.`,
		Example: `  otary build web
  otary build web --release-arg IMAGE_VERSION=7 --tag ghcr.io/example/web:v7`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, names []string) error {
			b := &builder{out: cmd.OutOrStdout(), log: cmd.ErrOrStderr(), seen: map[string]bool{}}
			if cmd.Flags().Changed("tag") {
				r, err := newRelease(names, tag, releaseArgs)
				if err != nil {
					return err
				}
				b.release = r
			}
			return b.run(cmd.Context(), repo, names)
		},
	}
	cmd.Flags().StringVarP(&repo, "repo", "C", ".", "a folder in the repository")
	cmd.Flags().StringArrayVar(&releaseArgs, "release-arg", nil, "NAME=VALUE, the value of a release arg. Repeat it for several")
	cmd.Flags().StringVar(&tag, "tag", "", "the name of the release image")
	cmd.MarkFlagsRequiredTogether("release-arg", "tag")
	return cmd
}

// release is an image that gets values for its release args. Its hash doesn't cover them.
type release struct {
	tag  string
	args map[string]string
}

func newRelease(names []string, tag string, args []string) (*release, error) {
	if len(names) != 1 {
		return nil, fmt.Errorf("--tag and --release-arg are for one image")
	}
	if tag == "" {
		return nil, fmt.Errorf("--tag is empty")
	}
	// Podman also takes a transport, such as containers-storage:NAME. That isn't a valid name.
	if _, err := reference.Parse(tag); err != nil {
		return nil, fmt.Errorf("--tag %s: %w", tag, err)
	}
	if !strings.Contains(tag, "/") { // dir:x could still be a transport
		tag = "localhost/" + tag
	}
	// A later build would take it for the usual image. Podman adds localhost to a name without a registry.
	if strings.HasPrefix("localhost/"+strings.TrimPrefix(tag, "localhost/"), imageRepo) {
		return nil, fmt.Errorf("a release image can't have the name %s: %s is for the usual images", tag, imageRepo)
	}
	r := &release{tag, map[string]string{}}
	for _, a := range args {
		name, value, ok := strings.Cut(a, "=")
		if !ok || name == "" {
			return nil, fmt.Errorf("--release-arg %s: use NAME=VALUE", a)
		}
		r.args[name] = value
	}
	return r, nil
}

type builder struct {
	out, log io.Writer
	release  *release
	tree     *gittree.Tree
	graph    *plan.Graph
	seen     map[string]bool
	steps    []step
}

// step is an image to build or to skip.
type step struct {
	node    *plan.Node
	ref     string // its name in Podman
	skip    bool
	release bool
}

func (b *builder) run(ctx context.Context, repo string, names []string) error {
	tree, err := gittree.Worktree(repo)
	if err != nil {
		return err
	}
	defer tree.Close()
	config, err := readConfig(tree)
	if err != nil {
		return err
	}
	for _, name := range names {
		image, ok := config.Images[name]
		if !ok {
			return fmt.Errorf("there is no image %s", name)
		}
		if b.release != nil {
			for _, arg := range slices.Sorted(maps.Keys(b.release.args)) {
				if !slices.Contains(image.ReleaseArgs, arg) {
					return fmt.Errorf("%s isn't in the release_args of image.%s", arg, name)
				}
			}
		}
	}
	b.tree = tree
	if b.graph, err = plan.New(tree, config); err != nil {
		return err
	}

	for _, name := range names {
		if err := b.add(ctx, name, b.release != nil); err != nil {
			return err
		}
	}
	width := 0
	for _, s := range b.steps {
		width = max(width, len(s.node.Name))
	}
	for _, s := range b.steps {
		action := "skip"
		if !s.skip {
			action = "built"
			if err := b.build(ctx, s); err != nil {
				return fmt.Errorf("%s: %w", s.node.Name, err)
			}
		}
		fmt.Fprintf(b.out, "%-*s  %-5s  %s  %s\n", width, s.node.Name, action, s.node.Hash[:12], s.ref)
	}
	return nil
}

// add adds the steps for an image, after the ones for the images that it needs.
func (b *builder) add(ctx context.Context, name string, release bool) error {
	if b.seen[name] {
		return nil
	}
	b.seen[name] = true
	s := step{node: b.graph.Nodes["image."+name], ref: b.ref(name), release: release}
	if release {
		s.ref = b.release.tag
	} else {
		var err error
		if s.skip, err = b.exists(ctx, s.ref); err != nil {
			return err
		}
	}
	if !s.skip {
		recipe := s.node.Recipe
		if len(recipe.Secrets) > 0 {
			return fmt.Errorf("%s needs %s, and otary can't give it to a build", s.node.Name, strings.Join(recipe.Secrets, ", "))
		}
		for _, arg := range recipe.NoValue {
			given := false
			if release {
				_, given = b.release.args[arg]
			}
			if !given {
				return fmt.Errorf("%s: ARG %s has no value: give it a default, which can be empty (ARG %s=), or use --release-arg", s.node.Name, arg, arg)
			}
		}
		for _, base := range recipe.Bases {
			if err := b.checkBase(ctx, base); err != nil {
				return fmt.Errorf("%s: %w", s.node.Name, err)
			}
		}
		for _, arg := range slices.Sorted(maps.Keys(recipe.Images)) {
			if err := b.add(ctx, recipe.Images[arg], false); err != nil {
				return err
			}
		}
	}
	b.steps = append(b.steps, s)
	return nil
}

var onbuild = regexp.MustCompile(`(?m)^(/bin/sh -c #\(nop\) +)?(ONBUILD .*)`)

// checkBase fails for an image with ONBUILD. Those instructions run in the build that starts from it, and
// they can copy files that the hash doesn't cover. Podman only shows them in the history.
func (b *builder) checkBase(ctx context.Context, base containerfile.Base) error {
	if found, err := b.exists(ctx, base.Ref); err != nil {
		return err
	} else if !found {
		args := []string{"pull"}
		if base.Platform != "" {
			args = append(args, "--platform", base.Platform)
		}
		if err := b.podman(ctx, b.log, append(args, base.Ref)...); err != nil {
			return fmt.Errorf("podman pull: %w", err)
		}
	}
	var history strings.Builder
	if err := b.podman(ctx, &history, "image", "inspect", "--format", "{{range .History}}{{println .CreatedBy}}{{end}}", base.Ref); err != nil {
		return fmt.Errorf("podman image inspect: %w", err)
	}
	if found := onbuild.FindStringSubmatch(history.String()); found != nil {
		return fmt.Errorf("%s has %q in its history, and otary can't tell which files it needs", base.Ref, strings.TrimSpace(found[2]))
	}
	return nil
}

func (b *builder) ref(name string) string {
	return imageRepo + name + ":" + b.graph.Nodes["image."+name].Hash[:12]
}

func (b *builder) build(ctx context.Context, s step) error {
	tmp, err := os.MkdirTemp("", "otary")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	r := s.node.Recipe

	// Without --no-cache, podman can reuse a layer that has the old value of an arg
	// (github.com/containers/buildah/issues/5501). Without the next two, it mounts its own files, and
	// a Containerfile can't remove them.
	args := []string{"build", "--no-cache", "--no-hostname", "--no-hosts", "--tag", s.ref}
	if r.Target != "" {
		args = append(args, "--target", r.Target)
	}
	values := maps.Clone(r.Args)
	for arg, image := range r.Images {
		values[arg] = b.ref(image)
	}
	if s.release {
		maps.Copy(values, b.release.args)
	}
	for _, arg := range slices.Sorted(maps.Keys(values)) {
		args = append(args, "--build-arg", arg+"="+values[arg])
	}
	for i, name := range slices.Sorted(maps.Keys(r.Contexts)) {
		dir := filepath.Join(tmp, strconv.Itoa(i))
		if err := b.tree.Export(dir, r.Contexts[name]); err != nil {
			return err
		}
		args = append(args, "--build-context", name+"="+dir)
	}
	dir := filepath.Join(tmp, "context")
	if err := b.tree.Export(dir, r.Files); err != nil {
		return err
	}
	if err := b.podman(ctx, b.log, append(args, dir)...); err != nil {
		return fmt.Errorf("podman build: %w", err)
	}
	return nil
}

func (b *builder) exists(ctx context.Context, ref string) (bool, error) {
	err := b.podman(ctx, b.log, "image", "exists", ref)
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
		return false, nil // any other code is a problem with podman
	} else if err != nil {
		return false, fmt.Errorf("podman image exists: %w", err)
	}
	return true, nil
}

func (b *builder) podman(ctx context.Context, out io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Stdout, cmd.Stderr = out, b.log
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) } // so that it can clean up
	return cmd.Run()
}
