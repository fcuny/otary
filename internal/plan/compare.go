package plan

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"fcuny.net/otary/internal/pin"
)

// Row says what to do with an image or a test.
type Row struct {
	Name    string
	Action  string // skip, build or run
	Hash    string
	Reasons []string // the changes at the origin of it, not the ones in between
}

// Compare says what changed between two versions, in the order of the config.
func Compare(old, now *Graph) []Row {
	c := &comparison{old: old, now: now, origins: map[string]map[string][]string{}}
	rows := make([]Row, 0, len(now.config.order))
	for _, name := range now.config.order {
		n := now.Nodes[name]
		row := Row{Name: name, Action: "skip", Hash: n.Hash}
		if o := old.Nodes[name]; o == nil || o.Hash != n.Hash {
			row.Action = "build"
			if strings.HasPrefix(name, "test.") {
				row.Action = "run"
			}
			row.Reasons = c.reasons(name)
		}
		rows = append(rows, row)
	}
	return rows
}

type comparison struct {
	old, now *Graph
	origins  map[string]map[string][]string
}

// reasons lists the changes behind a node, its own first, with the images that they came through.
func (c *comparison) reasons(name string) []string {
	origins := c.from(name)
	var reasons []string
	if _, ok := origins[name]; ok {
		reasons = append(reasons, strings.Join(c.own(name), "; "))
	}
	for _, origin := range slices.Sorted(maps.Keys(origins)) {
		if origin == name {
			continue
		}
		var through []string
		for _, n := range origins[origin] {
			through = append(through, strings.TrimPrefix(n, imagePrefix))
		}
		reasons = append(reasons, fmt.Sprintf("%s (%s)", strings.Join(c.own(origin), "; "), strings.Join(through, " > ")))
	}
	return reasons
}

// from finds the nodes whose own inputs changed, with the shortest way from each one to this node.
func (c *comparison) from(name string) map[string][]string {
	if found, ok := c.origins[name]; ok {
		return found
	}
	found := map[string][]string{}
	if len(c.own(name)) > 0 {
		found[name] = nil
	}
	if o := c.old.Nodes[name]; o != nil {
		n := c.now.Nodes[name]
		for _, in := range sorted(n.Inputs) {
			if was, ok := o.Inputs[in]; in.Kind != kindImage || !ok || was == n.Inputs[in] {
				continue
			}
			dep := imagePrefix + in.Name
			for origin, way := range c.from(dep) {
				way = append(slices.Clone(way), dep)
				if best, ok := found[origin]; !ok || (origin != name && len(way) < len(best)) {
					found[origin] = way
				}
			}
		}
	}
	c.origins[name] = found
	return found
}

// own lists what changed in the inputs of a node, without the images that it needs.
func (c *comparison) own(name string) []string {
	o, n := c.old.Nodes[name], c.now.Nodes[name]
	if o == nil {
		if err := c.old.Errors[name]; err != nil {
			return []string{fmt.Sprintf("can't compare: %v", err)}
		}
		return []string{"new"}
	}
	var changes, files, config []string
	instructions := false
	updated := map[string]bool{} // the pins that already have their change in the list
	both := maps.Clone(o.Inputs)
	maps.Copy(both, n.Inputs)
	for _, in := range sorted(both) {
		was, had := o.Inputs[in]
		is, has := n.Inputs[in]
		if had && has && was == is {
			continue
		}
		switch in.Kind {
		case kindArg:
			update := ""
			name := n.pins[in]
			if name != "" && name == o.pins[in] {
				update = pin.Change(c.old.pins[name], c.now.pins[name]) // empty if the config uses another field
			}
			switch {
			case update != "":
				if !updated[name] {
					updated[name] = true
					changes = append(changes, name+" "+update)
				}
			case had && has:
				changes = append(changes, fmt.Sprintf("%s %s -> %s", in.Name, was, is))
			case has:
				config = append(config, fmt.Sprintf("%s is now %s", in.Name, is))
			default:
				config = append(config, in.Name+" isn't used any more")
			}
		case kindInstructions:
			instructions = true
			changes = append(changes, in.Name)
		case kindFile:
			files = append(files, in.Name)
		case kindContext:
			config = append(config, "the files of the context "+in.Name)
		case kindImage:
			if !had {
				config = append(config, "now uses "+imagePrefix+in.Name)
			} else if !has {
				config = append(config, "no longer uses "+imagePrefix+in.Name)
			}
		}
	}
	if !instructions { // otherwise the Containerfile already says it
		changes = append(changes, config...)
	}
	if len(files) > 0 {
		text := files[0]
		if len(files) > 1 {
			text += fmt.Sprintf(" and %d more", len(files)-1)
		}
		changes = append(changes, text)
	}
	return changes
}

func sorted(inputs map[Input]string) []Input {
	return slices.SortedFunc(maps.Keys(inputs), func(a, b Input) int {
		if a.Kind != b.Kind {
			return strings.Compare(a.Kind, b.Kind)
		}
		return strings.Compare(a.Name, b.Name)
	})
}
