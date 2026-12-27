// Package plan gives each image and each test a hash of everything that it depends on, and explains
// why two hashes differ.
package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"fcuny.net/otary/internal/containerfile"
	"fcuny.net/otary/internal/gittree"
	"fcuny.net/otary/internal/pin"
)

// version is part of every hash. Change it when the same input has to give another hash.
const version = "otary plan 1"

// The kinds of input.
const (
	kindArg          = "arg"
	kindInstructions = "containerfile"
	kindFile         = "file"
	kindImage        = "image"
	kindContext      = "context"
)

// Input is one thing that an image or a test depends on.
type Input struct{ Kind, Name string }

// Node is an image or a test.
type Node struct {
	Name     string // image.NAME or test.NAME
	Inputs   map[Input]string
	Hash     string
	Unpinned []string // what can change without changing the hash
	Recipe   *Recipe  // how to build it. A test has none

	pins map[Input]string // the inputs that are a value of a pin, and its name
}

// Recipe is what the build of an image gets: only what its hash covers.
type Recipe struct {
	Target   string
	Files    map[string]string            // the context: the path of each file there, and in the repository
	Contexts map[string]map[string]string // the same for each named context
	Args     map[string]string
	Images   map[string]string // the args that are another image, and its name
	Secrets  []string          // what otary can't give to a build
	NoValue  []string          // the release args that need a value
	Bases    []containerfile.Base

	Platforms []string // what the last stage asks for with --platform
}

// Graph has the images and the tests of one version of the repository.
type Graph struct {
	Nodes  map[string]*Node
	Errors map[string]error // the nodes that can't be read, in a graph from NewPartial

	tree      *gittree.Tree
	config    *Config
	pins      map[string]*pin.Pin
	pinErrors map[string]error
}

// New reads all the images, the tests and the pins. It fails if it can't read one of them.
func New(tree *gittree.Tree, config *Config) (*Graph, error) {
	if len(config.order) == 0 {
		return nil, fmt.Errorf("the config has no images and no tests")
	}
	g := NewPartial(tree, config)
	if err := Join(g.pinErrors); err != nil {
		return nil, err
	}
	for _, name := range config.order {
		if err := g.Errors[name]; err != nil {
			return nil, err
		}
	}
	if config.SBOM != nil {
		if _, err := g.Syft(); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// NewPartial is New for the older of two versions. Nothing can match a node that it can't read.
func NewPartial(tree *gittree.Tree, config *Config) *Graph {
	g := &Graph{Nodes: map[string]*Node{}, Errors: map[string]error{}, tree: tree, config: config}
	g.pins, g.pinErrors = Pins(tree, config)
	for _, name := range config.order {
		_, _ = g.node(name, nil) // Errors has it
	}
	return g
}

// node returns an image or a test, after the images that it needs. parents are the ones that need it.
func (g *Graph) node(name string, parents []string) (*Node, error) {
	if n, ok := g.Nodes[name]; ok {
		return n, nil
	}
	if err, ok := g.Errors[name]; ok {
		return nil, err
	}
	if slices.Contains(parents, name) {
		return nil, fmt.Errorf("%s needs itself: %s", name, strings.Join(append(parents, name), " > "))
	}
	n := &Node{Name: name, Inputs: map[Input]string{}, pins: map[Input]string{}}
	needs, err := g.read(n)
	for _, image := range needs {
		if err != nil {
			break
		}
		var dep *Node
		if dep, err = g.node(imagePrefix+image, append(parents, name)); err == nil {
			n.Inputs[Input{kindImage, image}] = dep.Hash
		}
	}
	if err != nil {
		g.Errors[name] = err
		return nil, err
	}
	n.Hash = hash(n.Inputs)
	g.Nodes[name] = n
	return n, nil
}

// read adds what the node depends on, and returns the images that it needs.
func (g *Graph) read(n *Node) (needs []string, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", n.Name, err)
		}
	}()
	name, isImage := strings.CutPrefix(n.Name, imagePrefix)
	if !isImage {
		test := g.config.Tests[strings.TrimPrefix(name, "test.")]
		for _, f := range test.Files {
			if err := g.files(n, f); err != nil {
				return nil, err
			}
		}
		return test.Images, nil
	}

	image := g.config.Images[name]
	file := path.Join(image.Context, "Containerfile")
	text, err := g.tree.Read(file)
	if err != nil {
		return nil, err
	}
	args, err := g.args(image)
	if err != nil {
		return nil, err
	}
	reads, err := containerfile.Read(text, containerfile.Options{
		Target: image.Target, Args: args, ReleaseArgs: image.ReleaseArgs,
		Contexts: slices.Collect(maps.Keys(image.Contexts)),
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	n.Unpinned = reads.Unpinned
	recipe := &Recipe{
		Target: image.Target, Secrets: reads.Secrets, NoValue: reads.NoValue, Bases: reads.Bases, Platforms: reads.Platforms, Args: map[string]string{}, Images: map[string]string{},
		Files: map[string]string{"Containerfile": file}, Contexts: map[string]map[string]string{},
	}
	n.Recipe = recipe
	n.Inputs[Input{kindInstructions, file}] = encode(reads.Instructions)
	for arg, value := range reads.Args {
		n.Inputs[Input{kindArg, arg}] = value
		if _, ok := args[arg]; ok {
			recipe.Args[arg] = value
		}
		if ref, _, ok := pinRef(image.Args[arg]); ok {
			n.pins[Input{kindArg, arg}] = ref
			continue
		}
		if ref, ok := strings.CutPrefix(value, imagePrefix); ok && g.isImage(ref) {
			delete(recipe.Args, arg)
			recipe.Images[arg] = ref
			if !slices.Contains(needs, ref) {
				needs = append(needs, ref)
			}
		}
	}
	if err := g.checkTags(n, image); err != nil {
		return nil, err
	}
	for _, p := range reads.Paths {
		if err := g.contextFiles(n, image.Context, p); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	if len(reads.Paths) > 0 {
		// These choose which files the build reads. The hash also covers the files that they leave out.
		for _, ignore := range []string{".containerignore", ".dockerignore", "Containerfile.containerignore", "Containerfile.dockerignore"} {
			maps.Copy(n.Inputs, fileInputs(g.tree.Under(path.Join(image.Context, ignore))))
		}
	}
	for in := range n.Inputs {
		if in.Kind == kindFile {
			recipe.Files[below(image.Context, in.Name)] = in.Name
		}
	}
	for _, c := range reads.Contexts {
		placed := map[string]string{}
		for _, f := range image.Contexts[c] {
			if err := g.files(n, f); err != nil {
				return nil, fmt.Errorf("context %s: %w", c, err)
			}
			for _, name := range slices.Sorted(maps.Keys(g.tree.Under(f))) {
				place := below(f, name)
				if was, ok := placed[place]; ok && was != name {
					return nil, fmt.Errorf("context %s: %s and %s would both be %s", c, was, name, place)
				}
				placed[place] = name
			}
		}
		recipe.Contexts[c] = placed
		n.Inputs[Input{kindContext, c}] = encode(placed)
	}
	slices.Sort(needs)
	return needs, nil
}

// below is the path of a file in a folder that has it, or its name if the folder is the file itself.
func below(folder, name string) string {
	switch folder = path.Clean(folder); folder {
	case ".":
		return name
	case name:
		return path.Base(name)
	}
	return strings.TrimPrefix(name, folder+"/")
}

func (g *Graph) isImage(name string) bool {
	_, ok := g.config.Images[name]
	return ok
}

// contextFiles adds what a COPY, an ADD or a mount reads from the context.
func (g *Graph) contextFiles(n *Node, context, p string) error {
	full := path.Join(context, path.Join("/", p)) // it can't leave the context
	if g.tree.ThroughSymlink(full) {
		full = context // the build follows the link
	}
	return g.files(n, full)
}

// files adds the files at or below a path. A path without any is an error, since a build or a test
// would then depend on something that git doesn't have.
func (g *Graph) files(n *Node, p string) error {
	found := g.tree.Under(p)
	if len(found) == 0 {
		return fmt.Errorf("git has no file at %s", p)
	}
	maps.Copy(n.Inputs, fileInputs(found))
	return nil
}

func fileInputs(files map[string]string) map[Input]string {
	inputs := make(map[Input]string, len(files))
	for name, meta := range files {
		inputs[Input{kindFile, name}] = meta
	}
	return inputs
}

// Uses says whether an image or a test reads a file, or gets a value from it. The SBOM counts too.
func (g *Graph) Uses(file string) bool {
	if name, ok := g.config.syftPin(); ok && file == g.config.PinFile(name) {
		return true
	}
	for _, n := range g.Nodes {
		for _, name := range n.pins {
			if file == g.config.PinFile(name) {
				return true
			}
		}
		for _, kind := range []string{kindFile, kindInstructions} {
			if _, ok := n.Inputs[Input{kind, file}]; ok {
				return true
			}
		}
	}
	return false
}

func hash(inputs map[Input]string) string {
	list := make([][3]string, 0, len(inputs))
	for in, value := range inputs {
		list = append(list, [3]string{in.Kind, in.Name, value})
	}
	slices.SortFunc(list, func(a, b [3]string) int { return slices.Compare(a[:], b[:]) })
	sum := sha256.Sum256([]byte(version + "\n" + encode(list)))
	return hex.EncodeToString(sum[:])
}

func encode(v any) string {
	out, err := json.Marshal(v)
	if err != nil {
		panic(err) // strings always have a JSON form
	}
	return string(out)
}
