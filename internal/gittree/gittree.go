// Package gittree reads the files of a git commit, or of a working tree, without changing the checkout.
package gittree

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// ErrNotFound says that a tree doesn't have a file.
var ErrNotFound = errors.New("no such file")

// Tree is the content of a repository at one moment.
type Tree struct {
	files map[string]string // path: mode, type and object name
	read  func(object string) ([]byte, error)
}

// Open reads the tree of a commit, a branch or a tag.
func Open(repo, ref string) (*Tree, error) {
	id, err := git(repo, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{tree}")
	if err != nil {
		return nil, fmt.Errorf("%s isn't a commit, a branch or a tag here", ref)
	}
	return load(repo, nil, strings.TrimSpace(string(id)))
}

// Worktree reads the files on disk, except the ones that git ignores.
func Worktree(repo string) (*Tree, error) {
	out, err := git(repo, nil, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-path", "index", "--git-path", "objects")
	if err != nil {
		return nil, err
	}
	paths := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(paths) != 3 {
		return nil, fmt.Errorf("can't find the working tree of %s", repo)
	}
	top, index, objects := paths[0], paths[1], paths[2]

	// git needs somewhere to write the index and the new objects. Neither goes to the checkout.
	tmp, err := os.MkdirTemp("", "otary")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	tmpIndex := filepath.Join(tmp, "index")
	switch err := copyIndex(index, tmpIndex); {
	case errors.Is(err, fs.ErrNotExist): // nothing was ever added
	case err != nil:
		return nil, err
	}
	env := []string{"GIT_INDEX_FILE=" + tmpIndex, "GIT_OBJECT_DIRECTORY=" + tmp, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objects}
	// Without --sparse, git skips the changes outside the folders of a sparse checkout.
	if _, err := git(top, env, "add", "--all", "--sparse"); err != nil {
		return nil, err
	}
	id, err := git(top, env, "write-tree")
	if err != nil {
		return nil, err
	}
	t, err := load(top, env, strings.TrimSpace(string(id)))
	if err != nil {
		return nil, err
	}

	// The temporary objects go away with this function, so read the text files that a plan can need now.
	texts := map[string][]byte{}
	for name, meta := range t.files {
		if base := path.Base(name); base == "Containerfile" || name == "otary.toml" {
			if texts[object(meta)], err = t.read(object(meta)); err != nil {
				return nil, err
			}
		}
	}
	t.read = func(o string) ([]byte, error) {
		if text, ok := texts[o]; ok {
			return text, nil
		}
		return nil, fmt.Errorf("object %s wasn't read from the working tree", o)
	}
	return t, nil
}

// copyIndex copies git's index, so that git only reads the files that changed.
//
// The copy keeps the time of the original. When a file has the same size as before, git trusts its
// time, unless it's as recent as the index. With a newer index, git would miss an edit made right
// after a git add.
func copyIndex(from, to string) error {
	info, err := os.Stat(from) // before reading it: an older time is the safe one
	if err != nil {
		return err
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		return err
	}
	return os.Chtimes(to, info.ModTime(), info.ModTime())
}

func load(repo string, env []string, id string) (*Tree, error) {
	out, err := git(repo, env, "ls-tree", "-r", "-z", "--full-tree", id)
	if err != nil {
		return nil, err
	}
	t := &Tree{files: map[string]string{}, read: func(o string) ([]byte, error) { return git(repo, env, "cat-file", "blob", o) }}
	for entry := range strings.SplitSeq(string(out), "\x00") {
		if meta, name, ok := strings.Cut(entry, "\t"); ok {
			t.files[name] = meta
		}
	}
	return t, nil
}

// FromMap makes a tree from file contents, for tests.
func FromMap(files map[string]string) *Tree {
	t := &Tree{files: map[string]string{}}
	for name, content := range files {
		t.files[name] = "100644 blob " + content
	}
	t.read = func(o string) ([]byte, error) { return []byte(o), nil }
	return t
}

// Link adds a symbolic link, for tests.
func (t *Tree) Link(name, target string) {
	t.files[name] = "120000 blob " + target
}

// Read returns the content of a file.
func (t *Tree) Read(name string) ([]byte, error) {
	meta, ok := t.files[name]
	if !ok {
		return nil, fmt.Errorf("%s: %w", name, ErrNotFound)
	}
	return t.read(object(meta))
}

// Under returns the files at or below a path, with what identifies the content and mode of each.
func (t *Tree) Under(dir string) map[string]string {
	dir = path.Clean(dir)
	found := map[string]string{}
	for name, meta := range t.files {
		if dir == "." || name == dir || strings.HasPrefix(name, dir+"/") {
			found[name] = meta
		}
	}
	return found
}

// ThroughSymlink says whether a path is a symbolic link, or goes through one.
func (t *Tree) ThroughSymlink(name string) bool {
	for p := path.Clean(name); p != "." && p != "/"; p = path.Dir(p) {
		if strings.HasPrefix(t.files[p], "120000 ") {
			return true
		}
	}
	return false
}

// Diff lists the files that aren't the same in both trees.
func Diff(a, b *Tree) []string {
	changed := map[string]bool{}
	for name := range a.files {
		changed[name] = a.files[name] != b.files[name]
	}
	for name := range b.files {
		changed[name] = a.files[name] != b.files[name]
	}
	maps.DeleteFunc(changed, func(_ string, c bool) bool { return !c })
	return slices.Sorted(maps.Keys(changed))
}

func object(meta string) string {
	return strings.SplitN(meta, " ", 3)[2]
}

func git(dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
