package plan

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"fcuny.net/otary/internal/gittree"
	"fcuny.net/otary/internal/pin"
)

const pinPrefix = "pin."

// pinRef splits a value of the form pin.NAME.FIELD.
func pinRef(value string) (name, field string, ok bool) {
	value, ok = strings.CutPrefix(value, pinPrefix)
	if ok {
		name, field, _ = strings.Cut(value, ".")
	}
	return name, field, ok
}

// PinFile is the path of a pin in the repository.
func (c *Config) PinFile(name string) string { return path.Join(c.Pin.Path, name+".json") }

// PinUsers lists the images and the tests that use a pin, in the order of the config, and then sbom.
// The config already says most of it, also for an image that can't be read.
func (g *Graph) PinUsers(name string) []string {
	c := g.config
	file := c.PinFile(name)
	reads := func(p string) bool {
		p = path.Clean(p)
		return p == "." || p == file || strings.HasPrefix(file, p+"/")
	}
	var users []string
	for _, user := range c.order {
		uses := false
		if n := g.Nodes[user]; n != nil {
			_, uses = n.Inputs[Input{kindFile, file}] // a COPY can read it too
		}
		if imageName, ok := strings.CutPrefix(user, imagePrefix); ok {
			image := c.Images[imageName]
			for _, value := range image.Args {
				ref, _, ok := pinRef(value)
				uses = uses || (ok && ref == name)
			}
			for _, files := range image.Contexts {
				uses = uses || slices.ContainsFunc(files, reads)
			}
		} else {
			uses = uses || slices.ContainsFunc(c.Tests[strings.TrimPrefix(user, "test.")].Files, reads)
		}
		if uses {
			users = append(users, user)
		}
	}
	if syft, ok := c.syftPin(); ok && syft == name {
		users = append(users, "sbom")
	}
	return users
}

// syftPin is the name of the pin for Syft, if the config has one.
func (c *Config) syftPin() (name string, ok bool) {
	if c.SBOM == nil {
		return "", false
	}
	name, _, ok = pinRef(c.SBOM.Syft)
	return name, ok
}

// Syft is the image that finds the packages of the other images.
func (g *Graph) Syft() (string, error) {
	if g.config.SBOM == nil {
		return "", fmt.Errorf("the config doesn't say which Syft to use: add syft = \"pin.NAME.ref\" to [sbom]")
	}
	const field = "sbom.syft"
	args, err := g.args(Image{Args: map[string]string{field: g.config.SBOM.Syft}})
	return args[field], err
}

// ImagePins returns the pins that go in the build of an image, and in the ones of the images below it.
func (g *Graph) ImagePins(image string) map[string]*pin.Pin {
	used := map[string]*pin.Pin{}
	images := []string{image}
	for i := 0; i < len(images); i++ {
		n := g.Nodes[imagePrefix+images[i]]
		for _, name := range n.pins {
			used[name] = g.pins[name]
		}
		for name, p := range g.pins {
			if _, ok := n.Inputs[Input{kindFile, g.config.PinFile(name)}]; ok { // a script can read it
				used[name] = p
			}
		}
		for in := range n.Inputs {
			if in.Kind == kindImage && !slices.Contains(images, in.Name) {
				images = append(images, in.Name)
			}
		}
	}
	return used
}

// HasPin says whether git has the file of a pin, even one that can't be read.
func (g *Graph) HasPin(name string) bool { return g.pins[name] != nil || g.pinErrors[name] != nil }

// Pins reads the pins of one version of the repository. The errors are for the ones that it can't read.
func Pins(tree *gittree.Tree, config *Config) (map[string]*pin.Pin, map[string]error) {
	pins, errs := map[string]*pin.Pin{}, map[string]error{}
	if config.Pin == nil {
		return pins, errs
	}
	for file := range tree.Under(config.Pin.Path) {
		name, isPin := strings.CutSuffix(path.Base(file), ".json")
		if !isPin || path.Dir(file) != path.Clean(config.Pin.Path) {
			continue
		}
		p, err := readPin(tree, name, file)
		if err != nil {
			errs[name] = fmt.Errorf("%s: %w", file, err)
			continue
		}
		pins[name] = p
	}
	return pins, errs
}

func readPin(tree *gittree.Tree, name, file string) (*pin.Pin, error) {
	if err := pin.CheckName(name); err != nil {
		return nil, err
	}
	text, err := tree.Read(file)
	if err != nil {
		return nil, err
	}
	return pin.Parse(text)
}

// Join makes one error of the errors from Pins, or nil without any.
func Join(errs map[string]error) error {
	var list []error
	for _, name := range slices.Sorted(maps.Keys(errs)) {
		list = append(list, errs[name])
	}
	return errors.Join(list...)
}

// args replaces the pins in the args of an image by their values.
func (g *Graph) args(image Image) (map[string]string, error) {
	args := make(map[string]string, len(image.Args))
	for _, arg := range slices.Sorted(maps.Keys(image.Args)) {
		value := image.Args[arg]
		if name, field, ok := pinRef(value); ok {
			p := g.pins[name]
			if err := g.pinErrors[name]; err != nil {
				return nil, err
			} else if p == nil {
				return nil, fmt.Errorf("%s uses %s%s, but git has no %s", arg, pinPrefix, name, g.config.PinFile(name))
			}
			var err error
			if value, err = p.Field(field); err != nil {
				return nil, fmt.Errorf("%s uses %s%s: %w", arg, pinPrefix, name, err)
			}
		}
		args[arg] = value
	}
	return args, nil
}

// checkTags fails when a build uses the tag of a pin, but not what the tag stands for. A tag can move,
// and the hash would stay the same.
func (g *Graph) checkTags(n *Node, image Image) error {
	tags, exact := map[string]string{}, map[string]bool{}
	for _, in := range sorted(n.pins) {
		name, field, _ := pinRef(image.Args[in.Name])
		if field == "tag" || field == "version" {
			tags[name] = in.Name + " uses " + image.Args[in.Name]
		} else {
			exact[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(tags)) {
		if !exact[name] {
			fields := g.pins[name].ExactFields()
			return fmt.Errorf("%s, but nothing in the build uses %s%s.%s. A tag can move, and the hash wouldn't change",
				tags[name], pinPrefix, name, strings.Join(fields, " or "+pinPrefix+name+"."))
		}
	}
	return nil
}

// CheckPins fails when an update of a pin needs a person.
func CheckPins(old, now *Graph) error {
	errs := map[string]error{}
	for name, p := range now.pins {
		if was := old.pins[name]; was != nil {
			if err := pin.CheckUpdate(was, p); err != nil {
				errs[name] = fmt.Errorf("%s: %w", now.config.PinFile(name), err)
			}
		}
	}
	return Join(errs)
}
