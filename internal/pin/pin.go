// Package pin reads and writes the files that say which version of a dependency to use. It has no I/O.
package pin

import (
	"bytes"
	_ "embed"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// RenovateConfig makes Renovate update the pins in the folder pins.
//
//go:embed for-renovate.json
var RenovateConfig string

// The types of pin.
const (
	Git      = "git"
	Image    = "image"
	Release  = "release"
	Snapshot = "snapshot" // the packages of a distribution on a date
)

// Pin is the exact version of a dependency. The order of the fields is the order in the file.
type Pin struct {
	Type         string          `json:"type"`
	URL          string          `json:"url,omitempty"`   // git and snapshot
	Image        string          `json:"image,omitempty"` // image, without its tag
	Repo         string          `json:"repo,omitempty"`  // release: OWNER/REPO
	Tag          string          `json:"tag,omitempty"`   // git and image
	Commit       string          `json:"commit,omitempty"`
	Digest       string          `json:"digest,omitempty"`
	Date         string          `json:"date,omitempty"`          // snapshot
	Files        map[string]File `json:"files,omitempty"`         // release, by architecture
	Versioning   string          `json:"versioning,omitempty"`    // for Renovate
	AcceptedMove string          `json:"accepted_move,omitempty"` // git: the commit that the tag may have moved to
}

// File is a file of a release.
type File struct {
	Tag          string `json:"tag"` // the same in all files. Renovate can't update one tag for several checksums
	SHA256       string `json:"sha256"`
	AcceptedMove string `json:"accepted_move,omitempty"` // the checksum that a person checked
}

var (
	validName   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	validArch   = regexp.MustCompile(`^[a-z0-9_-]+$`)
	validCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	validSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	validRepo   = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
)

// CheckName fails for a name that a pin can't have.
func CheckName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("%q can't be the name of a pin: use lowercase letters, digits and hyphens, and start with a letter", name)
	}
	return nil
}

// Parse reads a pin. It fails for a field that is unknown, missing or of another type of pin.
//
// The first version of the JSON package takes a field in capitals, or twice. Renovate and jq would
// then read another value than otary.
func Parse(text []byte) (*Pin, error) {
	p := &Pin{}
	if err := jsonv2.Unmarshal(text, p, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	return p, p.Check()
}

// Check fails for a pin that isn't complete.
func (p *Pin) Check() error {
	fields := []struct {
		name  string
		set   bool
		types []string // that need it
	}{
		{"url", p.URL != "", []string{Git, Snapshot}},
		{"image", p.Image != "", []string{Image}},
		{"repo", p.Repo != "", []string{Release}},
		{"tag", p.Tag != "", []string{Git, Image}},
		{"commit", p.Commit != "", []string{Git}},
		{"digest", p.Digest != "", []string{Image}},
		{"date", p.Date != "", []string{Snapshot}},
		{"files", len(p.Files) > 0, []string{Release}},
	}
	if !slices.Contains([]string{Git, Image, Release, Snapshot}, p.Type) {
		return fmt.Errorf("%q isn't a type of pin", p.Type)
	}
	for _, f := range fields {
		if needed := slices.Contains(f.types, p.Type); needed && !f.set {
			return fmt.Errorf("no %s", f.name)
		} else if !needed && f.set {
			return fmt.Errorf("a pin of type %s has no %s", p.Type, f.name)
		}
	}
	if p.AcceptedMove != "" && p.Type != Git {
		return fmt.Errorf("a pin of type %s has no accepted_move", p.Type)
	}
	switch p.Type {
	case Git:
		if !validCommit.MatchString(p.Commit) {
			return fmt.Errorf("%q isn't a commit", p.Commit)
		}
	case Image:
		if strings.Contains(p.Image, "@") || strings.Contains(p.Image[strings.LastIndex(p.Image, "/")+1:], ":") {
			return fmt.Errorf("the tag and the digest of %s have their own fields", p.Image)
		}
		if sum, ok := strings.CutPrefix(p.Digest, "sha256:"); !ok || !validSHA256.MatchString(sum) {
			return fmt.Errorf("%q isn't a digest", p.Digest)
		}
	case Release:
		if !validRepo.MatchString(p.Repo) {
			return fmt.Errorf("%q isn't a repository: use OWNER/REPO", p.Repo)
		}
		tag := p.Version()
		for _, arch := range p.arches() {
			switch f := p.Files[arch]; {
			case !validArch.MatchString(arch):
				return fmt.Errorf("%q isn't an architecture", arch)
			case f.Tag == "":
				return fmt.Errorf("the file for %s has no tag", arch)
			case f.Tag != tag:
				return fmt.Errorf("the files have different tags: %s and %s", tag, f.Tag)
			case !validSHA256.MatchString(f.SHA256):
				return fmt.Errorf("%q isn't a checksum", f.SHA256)
			}
		}
	case Snapshot:
		const layout = "20060102T150405Z"
		date, err := time.Parse(layout, p.Date)
		if err != nil || date.Format(layout) != p.Date { // Parse also takes fractions of a second
			return fmt.Errorf("%q isn't a date: use one such as 20261225T202854Z", p.Date)
		}
		if date.After(time.Now()) {
			return fmt.Errorf("the date %s is in the future: the server would answer with today's packages", p.Date)
		}
	}
	return nil
}

// Encode is the content of the file.
func (p *Pin) Encode() ([]byte, error) {
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false) // versioning can have a <
	e.SetIndent("", "  ")
	err := e.Encode(p)
	return out.Bytes(), err
}

func (p *Pin) arches() []string { return slices.Sorted(maps.Keys(p.Files)) }

// Version is the tag, or the date of a snapshot.
func (p *Pin) Version() string {
	if p.Type == Snapshot {
		return p.Date
	}
	for _, arch := range p.arches() {
		return p.Files[arch].Tag
	}
	return p.Tag
}

// ID says in a few characters what the tag stands for.
func (p *Pin) ID() string {
	switch {
	case p.Type == Git:
		return short(p.Commit)
	case p.Type == Image:
		return short(p.Digest)
	case p.Type == Snapshot:
		return Snapshot // the date says it all
	case len(p.Files) == 1:
		return short(p.Files[p.arches()[0]].SHA256)
	}
	return fmt.Sprintf("%d files", len(p.Files))
}

func short(id string) string { return strings.TrimPrefix(id, "sha256:")[:12] }

// Field returns a value that a build can use.
func (p *Pin) Field(name string) (string, error) {
	if arch, ok := strings.CutPrefix(name, "sha256."); ok && p.Type == Release {
		if f, ok := p.Files[arch]; ok {
			return f.SHA256, nil
		}
		return "", fmt.Errorf("it has no file for %s, only for %s", arch, strings.Join(p.arches(), ", "))
	}
	fields := map[string]string{"tag": p.Version()}
	switch p.Type {
	case Snapshot:
		fields = map[string]string{"date": p.Date}
	case Git:
		fields["version"], fields["commit"] = strings.TrimPrefix(p.Version(), "v"), p.Commit
	case Image:
		fields["ref"], fields["digest"] = p.Image+"@"+p.Digest, p.Digest
	case Release:
		fields["version"] = strings.TrimPrefix(p.Version(), "v")
	}
	if v, ok := fields[name]; ok {
		return v, nil
	}
	names := slices.Sorted(maps.Keys(fields))
	if p.Type == Release {
		names = append(names, "sha256.ARCH")
	}
	return "", fmt.Errorf("it has no field %s, only %s", name, strings.Join(names, ", "))
}

// ExactFields lists the fields that say what the tag stands for.
func (p *Pin) ExactFields() []string {
	return map[string][]string{Git: {"commit"}, Image: {"ref", "digest"}, Release: {"sha256.ARCH"}}[p.Type]
}

// source is what the pin follows.
func (p *Pin) source() string { return p.URL + p.Image + p.Repo }

// Change says what is different between two versions of a pin.
func Change(old, now *Pin) string {
	var changes []string
	if old.source() != now.source() {
		changes = append(changes, old.source()+" -> "+now.source())
	}
	if was, is := old.Version(), now.Version(); was != is {
		return strings.Join(append(changes, was+" -> "+is), ", ") // the rest follows from it
	}
	if was, is := old.ID(), now.ID(); was != is {
		changes = append(changes, fmt.Sprintf("%s %s -> %s", now.Version(), was, is))
	} else {
		for _, arch := range now.arches() {
			if was, ok := old.Files[arch]; ok && was.SHA256 != now.Files[arch].SHA256 {
				changes = append(changes, fmt.Sprintf("%s %s %s -> %s", now.Version(), arch, short(was.SHA256), short(now.Files[arch].SHA256)))
			}
		}
	}
	return strings.Join(changes, ", ")
}

// CheckUpdate fails for an update that needs a person: a tag that moved, or a release without one of
// the files. Renovate proposes both like any other update.
func CheckUpdate(old, now *Pin) error {
	if old.Type != now.Type || old.source() != now.source() {
		return nil
	}
	moved := func(what, was, is, accepted string) error {
		if was == is || accepted == is {
			return nil
		}
		return fmt.Errorf("the tag %s moved: its %s was %s, and is now %s. Find out why. To accept it, set accepted_move to the new one", now.Version(), what, was, is)
	}
	if now.Type == Git && old.Tag == now.Tag {
		return moved("commit", old.Commit, now.Commit, now.AcceptedMove)
	}
	for _, arch := range now.arches() { // only a release has any. The tag of an image can move
		was, ok := old.Files[arch]
		is := now.Files[arch]
		if !ok {
			continue
		}
		if was.Tag == is.Tag {
			if err := moved("checksum for "+arch, was.SHA256, is.SHA256, is.AcceptedMove); err != nil {
				return err
			}
		} else if was.SHA256 == is.SHA256 && is.AcceptedMove != is.SHA256 {
			return fmt.Errorf("the checksum for %s is still the one of %s: %s may not have the file. If it has the same one, set accepted_move to the checksum", arch, was.Tag, is.Tag)
		}
	}
	return nil
}
