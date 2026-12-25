// Package gittree reads the files of a git commit, or of a working tree, without changing the checkout.
package gittree

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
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
	read  func(objects []string, use func(i int, content []byte) error) error
	attrs func(files []string) (string, error) // what git check-attr says about them
	tmp   string                               // the objects that only this tree has
}

// Close removes what Worktree wrote outside of the checkout.
func (t *Tree) Close() error {
	if t.tmp == "" {
		return nil
	}
	return os.RemoveAll(t.tmp)
}

// Open reads the tree of a commit, a branch or a tag.
func Open(repo, ref string) (*Tree, error) {
	id, err := git(repo, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{tree}")
	if err != nil {
		return nil, fmt.Errorf("%s isn't a commit, a branch or a tag here", ref)
	}
	return load(repo, nil, strings.TrimSpace(string(id)))
}

// Root is the folder at the top of the checkout.
func Root(repo string) (string, error) {
	out, err := git(repo, nil, "rev-parse", "--show-toplevel")
	return strings.TrimSuffix(string(out), "\n"), err
}

// Worktree reads the files on disk, except the ones that git ignores. Close the tree after use.
func Worktree(repo string) (_ *Tree, err error) {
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
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()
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

	t.tmp = tmp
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
	t := &Tree{
		files: map[string]string{},
		read:  func(objects []string, use func(int, []byte) error) error { return readObjects(repo, env, objects, use) },
		attrs: func(files []string) (string, error) {
			out, err := gitInput(repo, env, strings.Join(files, "\x00"), slices.Concat([]string{"check-attr", "-z", "--stdin"}, converts)...)
			return string(out), err
		},
	}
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
	t.read = func(objects []string, use func(int, []byte) error) error {
		for i, o := range objects {
			if err := use(i, []byte(o)); err != nil {
				return err
			}
		}
		return nil
	}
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
	var content []byte
	err := t.read([]string{object(meta)}, func(_ int, c []byte) error {
		content = c
		return nil
	})
	return content, err
}

// Export writes files to a new folder. files has the path of each one there, and its path in the tree.
//
// The folder only gets what git has. So the modes don't depend on the ones on disk, or on the umask.
func (t *Tree) Export(dir string, files map[string]string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir) // a link can't lead it out of the folder
	if err != nil {
		return err
	}
	defer root.Close()
	if err := t.checkConverted(slices.Sorted(maps.Values(files))); err != nil {
		return err
	}
	places := slices.Sorted(maps.Keys(files))
	objects := make([]string, len(places))
	for i, to := range places {
		meta, ok := t.files[files[to]]
		if !ok {
			return fmt.Errorf("%s: %w", files[to], ErrNotFound)
		} else if strings.HasPrefix(meta, "160000 ") {
			return fmt.Errorf("%s: it's a submodule, and git only has its commit", files[to])
		}
		objects[i] = object(meta)
	}
	err = t.read(objects, func(i int, content []byte) error {
		name := files[places[i]]
		if err := export(root, places[i], strings.Fields(t.files[name])[0], content); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return root.Chmod(name, 0o755)
	})
}

// converts has the attributes that make a file on disk different from what git stores.
var converts = []string{"filter", "ident", "working-tree-encoding", "eol"}

// checkConverted fails for a file that git converts. The tree only has what git stores.
func (t *Tree) checkConverted(files []string) error {
	files = slices.DeleteFunc(files, func(f string) bool { return strings.HasPrefix(t.files[f], "120000 ") }) // git never converts a link
	out, err := t.attrs(files)
	if err != nil {
		return err
	}
	fields := strings.Split(out, "\x00") // a file, an attribute and its value, for each one
	for ; len(fields) > 3; fields = fields[3:] {
		switch name, attr, value := fields[0], fields[1], fields[2]; {
		case value == "unspecified" || value == "unset" || (attr == "eol" && value != "crlf"):
		default:
			return fmt.Errorf("%s: git converts it (%s=%s in .gitattributes), so what git stores isn't what you see on disk", name, attr, value)
		}
	}
	return nil
}

func export(root *os.Root, to, gitMode string, content []byte) error {
	if err := root.MkdirAll(path.Dir(to), 0o755); err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	switch gitMode {
	case "120000":
		return root.Symlink(string(content), to)
	case "100755":
		mode = 0o755
	}
	// Two names that only differ in case are the same file on a Mac. That's an error, with O_EXCL.
	f, err := root.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	return errors.Join(err, f.Chmod(mode), f.Close())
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

// readObjects reads objects with one git, since starting one for each is slow.
func readObjects(dir string, env, objects []string, use func(i int, content []byte) error) error {
	cmd := exec.Command("git", "cat-file", "--batch")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(strings.Join(objects, "\n") + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	stop := func() { // it does nothing if git has finished
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	defer stop()
	r := bufio.NewReader(stdout)
	for i, o := range objects {
		// For each object: its name, its type and its size, then the content and a newline.
		var name, kind string
		var size int
		header, err := r.ReadString('\n')
		if _, scanErr := fmt.Sscan(header, &name, &kind, &size); err != nil || scanErr != nil || kind != "blob" {
			stop() // it's still writing to stderr
			return fmt.Errorf("git can't read %s: %s", o, strings.TrimSpace(header+stderr.String()))
		}
		content := make([]byte, size+1)
		if _, err := io.ReadFull(r, content); err != nil {
			return fmt.Errorf("git can't read %s: %w", o, err)
		}
		if err := use(i, content[:size]); err != nil {
			return err
		}
	}
	return nil
}

func git(dir string, env []string, args ...string) ([]byte, error) {
	return gitInput(dir, env, "", args...)
}

func gitInput(dir string, env []string, input string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Stdin = strings.NewReader(input)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
