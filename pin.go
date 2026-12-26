package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"fcuny.net/otary/internal/gittree"
	"fcuny.net/otary/internal/pin"
	"fcuny.net/otary/internal/plan"
	"fcuny.net/otary/internal/source"
)

// pinSection is what init adds to the config. pin.RenovateConfig has the same folder.
const pinSection = "[pin]\npath = \"pins\"\n"

func newPinCommand() *cobra.Command {
	var repo string
	cmd := &cobra.Command{
		Use:   "pin",
		Short: "Manage the files that say which version of each dependency to use",
	}
	cmd.PersistentFlags().StringVarP(&repo, "repo", "C", ".", "a folder in the repository")
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "Show each pin, and the images and tests that use it",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return listPins(cmd.OutOrStdout(), repo) },
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "init",
		Short: "Add the folder for the pins to " + configName + ", and print the config for Renovate",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return initPins(cmd.OutOrStdout(), cmd.ErrOrStderr(), repo)
		},
	})
	cmd.AddCommand(newPinAddCommand(&repo))
	cmd.AddCommand(&cobra.Command{
		Use:   "remove NAME",
		Short: "Delete a pin that nothing uses",
		Args:  cobra.ExactArgs(1),
		RunE:  func(_ *cobra.Command, args []string) error { return removePin(repo, args[0]) },
	})
	return cmd
}

func newPinAddCommand(repo *string) *cobra.Command {
	var gitURL, image, release, tag, snapshot, date string
	var files []string
	cmd := &cobra.Command{
		Use:   "add NAME",
		Short: "Pin a version of a dependency",
		Example: `  otary pin add bootc --git https://github.com/bootc-dev/bootc --tag v1.17.5
  otary pin add debian --image docker.io/library/debian:forky
  otary pin add caddy --release caddyserver/caddy --tag v2.11.9 --file amd64=caddy_2.11.9_linux_amd64.deb
  otary pin add debian-packages --snapshot https://snapshot.debian.org/archive/debian --date 20261225T202854Z`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			byArch, err := parseFiles(files)
			if err != nil {
				return err
			}
			var find func(context.Context) (*pin.Pin, error)
			switch {
			case snapshot != "" && (date == "" || tag != "" || len(files) > 0):
				return fmt.Errorf("--snapshot needs --date, and nothing else")
			case snapshot != "":
				find = func(context.Context) (*pin.Pin, error) {
					return &pin.Pin{Type: pin.Snapshot, URL: snapshot, Date: date}, nil
				}
			case date != "":
				return fmt.Errorf("--date is for --snapshot")
			case image != "" && (tag != "" || len(files) > 0):
				return fmt.Errorf("--image only needs the image with its tag")
			case image != "":
				find = func(ctx context.Context) (*pin.Pin, error) { return source.Image(ctx, image) }
			case tag == "":
				return fmt.Errorf("--git and --release need --tag")
			case gitURL != "" && len(files) > 0:
				return fmt.Errorf("--file is for --release")
			case gitURL != "":
				find = func(ctx context.Context) (*pin.Pin, error) { return source.Git(ctx, gitURL, tag) }
			case len(files) == 0:
				return fmt.Errorf("--release needs --file")
			default:
				find = func(ctx context.Context) (*pin.Pin, error) { return source.Release(ctx, release, tag, byArch) }
			}
			return addPin(cmd.Context(), cmd.OutOrStdout(), *repo, args[0], find)
		},
	}
	cmd.Flags().StringVar(&gitURL, "git", "", "the URL of a git repository")
	cmd.Flags().StringVar(&image, "image", "", "a container image, with its tag")
	cmd.Flags().StringVar(&release, "release", "", "the OWNER/REPO of a GitHub release")
	cmd.Flags().StringVar(&tag, "tag", "", "the tag of the git repository or of the release")
	cmd.Flags().StringArrayVar(&files, "file", nil, "ARCH=NAME, a file of the release. Repeat it for several architectures")
	cmd.Flags().StringVar(&snapshot, "snapshot", "", "the URL of the snapshots of a distribution, without the date")
	cmd.Flags().StringVar(&date, "date", "", "the date of the snapshot in UTC, such as 20261225T202854Z")
	cmd.MarkFlagsOneRequired("git", "image", "release", "snapshot")
	cmd.MarkFlagsMutuallyExclusive("git", "image", "release", "snapshot")
	return cmd
}

func parseFiles(files []string) (map[string]string, error) {
	byArch := map[string]string{}
	for _, f := range files {
		arch, name, ok := strings.Cut(f, "=")
		if !ok || arch == "" || name == "" {
			return nil, fmt.Errorf("--file %s: use ARCH=NAME", f)
		}
		if byArch[arch] != "" {
			return nil, fmt.Errorf("--file has %s twice", arch)
		}
		byArch[arch] = name
	}
	return byArch, nil
}

func initPins(w, messages io.Writer, repo string) error {
	root, err := gittree.Root(repo)
	if err != nil {
		return err
	}
	file := filepath.Join(root, configName)
	text, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		err = checkSparse(repo, configName)
	}
	if err != nil {
		return err
	}
	section := pinSection
	if len(text) > 0 {
		if config, err := plan.ParseConfig(text); err == nil && config.Pin != nil {
			return fmt.Errorf("%s already has a [pin] section", configName)
		}
		section = "\n" + section
		if !strings.HasSuffix(string(text), "\n") {
			section = "\n" + section
		}
	}
	// With the section, since an arg can already use a pin.
	if _, err := plan.ParseConfig([]byte(string(text) + section)); err != nil {
		return fmt.Errorf("%s: %w", configName, err)
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(section)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	fmt.Fprintf(messages, "Added [pin] to %s. Add this to the config of Renovate:\n\n", configName)
	_, err = io.WriteString(w, pin.RenovateConfig)
	return err
}

// checkSparse fails for a file that is in git, but that a sparse checkout doesn't have on disk.
func checkSparse(repo, name string) error {
	tree, err := gittree.Worktree(repo)
	if err != nil {
		return err
	}
	defer tree.Close()
	if len(tree.Under(name)) > 0 {
		return fmt.Errorf("%s is in git, but not on disk: add it to the sparse checkout", name)
	}
	return nil
}

func addPin(ctx context.Context, w io.Writer, repo, name string, find func(context.Context) (*pin.Pin, error)) error {
	path, graph, err := pinPath(repo, name)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil || graph.HasPin(name) {
		return fmt.Errorf("the pin %s already exists", name)
	}
	p, err := find(ctx)
	if err != nil {
		return err
	}
	if err := p.Check(); err != nil {
		return err
	}
	text, err := p.Encode()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, text, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "%s  %s  %s\n", name, p.Version(), p.ID())
	return nil
}

func removePin(repo, name string) error {
	path, graph, err := pinPath(repo, name)
	if err != nil {
		return err
	}
	if users := graph.PinUsers(name); len(users) > 0 {
		return fmt.Errorf("the pin %s is used by %s", name, strings.Join(users, ", "))
	}
	err = os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		if graph.HasPin(name) {
			return fmt.Errorf("the pin %s is in git, but not on disk: add it to the sparse checkout", name)
		}
		return fmt.Errorf("there is no pin %s", name)
	}
	return err
}

// pinPath returns where a pin is on disk, and the graph that knows what uses it.
func pinPath(repo, name string) (path string, graph *plan.Graph, err error) {
	if err := pin.CheckName(name); err != nil {
		return "", nil, err
	}
	root, err := gittree.Root(repo)
	if err != nil {
		return "", nil, err
	}
	tree, config, err := pinConfig(repo)
	if err != nil {
		return "", nil, err
	}
	defer tree.Close()
	return filepath.Join(root, config.PinFile(name)), plan.NewPartial(tree, config), nil
}

// pinConfig reads the config of the working tree. It fails if the config doesn't say where the pins are.
// Close the tree after use.
func pinConfig(repo string) (*gittree.Tree, *plan.Config, error) {
	tree, err := gittree.Worktree(repo)
	if err != nil {
		return nil, nil, err
	}
	config, err := readConfig(tree)
	if err == nil && config.Pin == nil {
		err = fmt.Errorf("%s has no [pin] section: run otary pin init", configName)
	}
	if err != nil {
		tree.Close()
		return nil, nil, err
	}
	return tree, config, nil
}

func listPins(w io.Writer, repo string) error {
	tree, config, err := pinConfig(repo)
	if err != nil {
		return err
	}
	defer tree.Close()
	pins, errs := plan.Pins(tree, config)
	graph := plan.NewPartial(tree, config)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, name := range slices.Sorted(maps.Keys(pins)) {
		users := strings.Join(graph.PinUsers(name), ", ")
		if users == "" {
			users = "not used"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", name, pins[name].Version(), pins[name].ID(), users)
	}
	if err := table.Flush(); err != nil {
		return err
	}
	return plan.Join(errs)
}
