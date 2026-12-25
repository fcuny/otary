package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"fcuny.net/otary/internal/gittree"
	"fcuny.net/otary/internal/plan"
)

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
	return cmd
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
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, name := range slices.Sorted(maps.Keys(pins)) {
		users := strings.Join(config.PinUsers(name), ", ")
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
