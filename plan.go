package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"fcuny.net/otary/internal/gittree"
	"fcuny.net/otary/internal/plan"
)

const configName = "otary.toml"

func newPlanCommand() *cobra.Command {
	var repo, since, head string
	var unpinned bool
	cmd := &cobra.Command{
		Use:   "plan --since REF",
		Short: "Say which images need a build and which tests need a run, and why",
		Long: `Plan compares two versions of a git repository. It builds nothing, and doesn't
change the checkout. Both versions have to be in the clone.

Without --head, it looks at the working tree, with the changes that you haven't
committed and the new files that git doesn't ignore.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPlan(cmd.OutOrStdout(), repo, since, head, unpinned)
		},
	}
	cmd.Flags().StringVarP(&repo, "repo", "C", ".", "a folder in the repository")
	cmd.Flags().StringVar(&since, "since", "", "the commit, branch or tag to compare with")
	cmd.Flags().StringVar(&head, "head", "", "the version to look at (default: the working tree)")
	cmd.Flags().BoolVar(&unpinned, "unpinned", false, "list the images and downloads that can change without changing a hash")
	_ = cmd.MarkFlagRequired("since")
	return cmd
}

func runPlan(w io.Writer, repo, since, head string, unpinned bool) error {
	old, err := gittree.Open(repo, since)
	if err != nil {
		return err
	}
	now, headName := (*gittree.Tree)(nil), head
	if head == "" {
		headName = "the working tree"
		now, err = gittree.Worktree(repo)
	} else {
		now, err = gittree.Open(repo, head)
	}
	if err != nil {
		return err
	}
	defer now.Close()

	config, err := readConfig(now)
	if err != nil {
		return fmt.Errorf("%s: %w", headName, err)
	}
	graph, err := plan.New(now, config)
	if err != nil {
		return err
	}

	// Each version is read with its own config. An older one may not have any.
	oldConfig, note := config, ""
	switch c, err := readConfig(old); {
	case errors.Is(err, gittree.ErrNotFound):
		note = fmt.Sprintf("%s has no %s, so this uses the current one for both.", since, configName)
	case err != nil:
		return fmt.Errorf("%s: %w", since, err)
	default:
		oldConfig = c
	}
	oldGraph := plan.NewPartial(old, oldConfig)
	if err := plan.CheckPins(oldGraph, graph); err != nil {
		return err
	}

	changed := gittree.Diff(old, now)
	unused := slices.DeleteFunc(slices.Clone(changed), func(f string) bool {
		return f == configName || oldGraph.Uses(f) || graph.Uses(f)
	})
	fmt.Fprintf(w, "%s to %s: %s changed", since, headName, count(len(changed), "file"))
	if len(unused) > 0 {
		fmt.Fprintf(w, ", %d used by no image or test", len(unused))
	}
	fmt.Fprintln(w)
	if note != "" {
		fmt.Fprintln(w, note)
	}
	fmt.Fprintln(w)

	rows := plan.Compare(oldGraph, graph)
	width := 0
	for _, r := range rows {
		width = max(width, len(r.Name))
	}
	for _, r := range rows {
		line := fmt.Sprintf("%-*s  %-5s  %s", width, r.Name, r.Action, r.Hash[:12])
		for i, reason := range r.Reasons {
			if i > 0 {
				line += "\n" + strings.Repeat(" ", width+2+5+2+12)
			}
			line += "  " + reason
		}
		fmt.Fprintln(w, line)
	}

	printList(w, "Changed, but used by no image or test:", unused)
	if unpinned {
		set := map[string]bool{}
		for _, n := range graph.Nodes {
			for _, u := range n.Unpinned {
				set[u] = true
			}
		}
		printList(w, "Can change without changing a hash:", slices.Sorted(maps.Keys(set)))
	}
	return nil
}

func readConfig(tree *gittree.Tree) (*plan.Config, error) {
	text, err := tree.Read(configName)
	if err != nil {
		return nil, err
	}
	config, err := plan.ParseConfig(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", configName, err)
	}
	return config, nil
}

func printList(w io.Writer, title string, items []string) {
	const most = 20
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", title)
	for i, item := range items {
		if i == most {
			fmt.Fprintf(w, "  and %d more\n", len(items)-most)
			break
		}
		fmt.Fprintf(w, "  %s\n", item)
	}
}

func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
