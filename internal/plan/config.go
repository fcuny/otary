package plan

import (
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is otary.toml: the images of a repository, and the tests that use them.
type Config struct {
	Images map[string]Image `toml:"image"`
	Tests  map[string]Test  `toml:"test"`

	order []string // the names as the file has them: image.NAME and test.NAME
}

// Image is how to build one image.
type Image struct {
	Context     string              `toml:"context"`      // the folder with the Containerfile
	Target      string              `toml:"target"`       // the stage to build
	Args        map[string]string   `toml:"args"`         // build args. image.NAME is another image
	ReleaseArgs []string            `toml:"release_args"` // args that change for each release, and don't count
	Contexts    map[string][]string `toml:"contexts"`     // the files of each --build-context
}

// Test is a test suite, and what it depends on.
type Test struct {
	Images []string `toml:"images"`
	Files  []string `toml:"files"`
}

const imagePrefix = "image."

// ParseConfig reads otary.toml. It fails for a field that it doesn't know, to catch typos.
func ParseConfig(text []byte) (*Config, error) {
	c := &Config{}
	md, err := toml.Decode(string(text), c)
	if err != nil {
		return nil, err
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return nil, fmt.Errorf("unknown field %s", unknown[0])
	}
	seen := map[string]bool{}
	for _, key := range md.Keys() {
		if len(key) < 2 {
			continue
		}
		if name := key[0] + "." + key[1]; !seen[name] {
			seen[name] = true
			c.order = append(c.order, name)
		}
	}
	if len(c.order) == 0 {
		return nil, fmt.Errorf("no images and no tests")
	}
	for name, image := range c.Images {
		if image.Context == "" {
			return nil, fmt.Errorf("image.%s has no context", name)
		}
		for arg, value := range image.Args {
			if ref, ok := strings.CutPrefix(value, imagePrefix); ok {
				if _, ok := c.Images[ref]; !ok {
					return nil, fmt.Errorf("image.%s: %s uses image.%s, which doesn't exist", name, arg, ref)
				}
			}
		}
	}
	for name, test := range c.Tests {
		if len(test.Images)+len(test.Files) == 0 {
			return nil, fmt.Errorf("test.%s has no images and no files", name)
		}
		for _, ref := range test.Images {
			if _, ok := c.Images[ref]; !ok {
				return nil, fmt.Errorf("test.%s uses image.%s, which doesn't exist", name, ref)
			}
		}
	}
	return c, nil
}
