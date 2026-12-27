package plan

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is otary.toml: the images of a repository, and the tests that use them.
type Config struct {
	Pin    *PinConfig       `toml:"pin"`
	SBOM   *SBOMConfig      `toml:"sbom"`
	Images map[string]Image `toml:"image"`
	Tests  map[string]Test  `toml:"test"`

	order []string // the names as the file has them: image.NAME and test.NAME
}

// PinConfig says where the pins are.
type PinConfig struct {
	Path string `toml:"path"`
}

// SBOMConfig says what finds the packages of an image.
type SBOMConfig struct {
	Syft string `toml:"syft"` // pin.NAME.ref
}

// Image is how to build one image.
type Image struct {
	Context     string              `toml:"context"`      // the folder with the Containerfile
	Target      string              `toml:"target"`       // the stage to build
	Args        map[string]string   `toml:"args"`         // build args. image.NAME is another image, and pin.NAME.FIELD is a value of a pin
	ReleaseArgs []string            `toml:"release_args"` // args that change for each release. Only their default counts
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
		if len(key) < 2 || key[0] == "pin" || key[0] == "sbom" {
			continue
		}
		if name := key[0] + "." + key[1]; !seen[name] {
			seen[name] = true
			c.order = append(c.order, name)
		}
	}
	if c.Pin != nil {
		if p := c.Pin.Path; p == "" || p != path.Clean(p) || p == "." || path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") {
			return nil, fmt.Errorf("pin.path is %q: it has to be a folder of the repository", p)
		}
	}
	if c.SBOM != nil {
		if name, field, ok := pinRef(c.SBOM.Syft); !ok || name == "" || field != "ref" {
			return nil, fmt.Errorf("sbom.syft is %q: use pin.NAME.ref", c.SBOM.Syft)
		} else if c.Pin == nil {
			return nil, fmt.Errorf("sbom.syft uses a pin, but there is no [pin] section")
		}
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
			if ref, field, ok := pinRef(value); ok && (ref == "" || field == "") {
				return nil, fmt.Errorf("image.%s: %s is %q: use pin.NAME.FIELD", name, arg, value)
			} else if ok && c.Pin == nil {
				return nil, fmt.Errorf("image.%s: %s uses a pin, but there is no [pin] section", name, arg)
			}
			if slices.Contains(image.ReleaseArgs, arg) {
				return nil, fmt.Errorf("image.%s: %s is in args and in release_args", name, arg)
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
