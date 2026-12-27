package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/distribution/reference"
	"github.com/spf13/cobra"

	"fcuny.net/otary/internal/gittree"
	"fcuny.net/otary/internal/pin"
	"fcuny.net/otary/internal/plan"
)

func newSBOMCommand() *cobra.Command {
	var repo, image string
	cmd := &cobra.Command{
		Use:   "sbom NAME",
		Short: "Write the software bill of materials of an image",
		Long: `Sbom writes what Syft finds in an image, and the pins that its build uses, as SPDX 2.3 JSON.

Podman has to have the image. Without --image, it's the one that otary build makes.`,
		Example: `  otary sbom web > web.spdx.json
  otary sbom web --image ghcr.io/example/web:v7 > web.spdx.json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("image") {
				// Podman also takes a transport, such as dir:NAME. That isn't a valid name.
				if _, err := reference.Parse(image); err != nil {
					return fmt.Errorf("--image %q: %w", image, err)
				}
			}
			return writeSBOM(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), repo, args[0], image)
		},
	}
	cmd.Flags().StringVarP(&repo, "repo", "C", ".", "a folder in the repository")
	cmd.Flags().StringVar(&image, "image", "", "the image to look at (default: the one that otary build makes)")
	return cmd
}

func writeSBOM(ctx context.Context, out, log io.Writer, repo, name, ref string) error {
	tree, err := gittree.Worktree(repo)
	if err != nil {
		return err
	}
	defer tree.Close()
	config, err := readConfig(tree)
	if err != nil {
		return err
	}
	if _, ok := config.Images[name]; !ok {
		return fmt.Errorf("there is no image %s", name)
	}
	graph, err := plan.New(tree, config)
	if err != nil {
		return err
	}
	syft, err := graph.Syft()
	if err != nil {
		return err
	}

	b := &builder{log: log, graph: graph}
	hint := "pull it first"
	if ref == "" {
		ref, hint = b.ref(name), "run otary build "+name+", or use --image"
	}
	if found, err := b.exists(ctx, ref); err != nil {
		return err
	} else if !found {
		return fmt.Errorf("podman doesn't have %s: %s", ref, hint)
	}
	id, err := b.output(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		return err
	}
	text, err := b.scan(ctx, syft, ref, id)
	if err != nil {
		return err
	}
	doc, err := addPins(text, id, graph.ImagePins(name))
	if err != nil {
		return fmt.Errorf("the document from Syft: %w", err)
	}
	e := json.NewEncoder(out)
	e.SetEscapeHTML(false)
	return e.Encode(doc)
}

// scan returns what Syft finds in an image. It takes the ID, because a tag can move.
func (b *builder) scan(ctx context.Context, syft, ref, id string) (string, error) {
	tmp, err := os.MkdirTemp("", "otary")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	archive := filepath.Join(tmp, "image.tar")
	if err := b.podman(ctx, b.log, "save", "--quiet", "--format", "oci-archive", "--output", archive, id); err != nil {
		return "", fmt.Errorf("podman save: %w", err)
	}
	// SELinux would keep the container from reading the archive.
	return b.output(ctx, "run", "--rm", "--network", "none", "--security-opt", "label=disable",
		"--volume", archive+":/image.tar:ro", "--env", "SYFT_LINUX_KERNEL_CATALOG_MODULES=false",
		syft, "scan", "oci-archive:/image.tar", "--quiet", "--output", "spdx-json@2.3", "--source-name", ref)
}

// spdxPackage is what otary needs of a package in an SPDX document.
type spdxPackage struct {
	ID               string    `json:"SPDXID"`
	Name             string    `json:"name"`
	Version          string    `json:"versionInfo"`
	DownloadLocation string    `json:"downloadLocation"`
	FilesAnalyzed    bool      `json:"filesAnalyzed"`
	SourceInfo       string    `json:"sourceInfo"`
	ExternalRefs     []spdxRef `json:"externalRefs,omitempty"`
}

type spdxRef struct {
	Category string `json:"referenceCategory"`
	Type     string `json:"referenceType"`
	Locator  string `json:"referenceLocator"`
}

// addPins adds the pins to the document from Syft, and gives the image its ID as its version.
func addPins(text, id string, pins map[string]*pin.Pin) (map[string]any, error) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return nil, err
	}
	packages, _ := doc["packages"].([]any)
	relationships, _ := doc["relationships"].([]any)
	info, _ := doc["creationInfo"].(map[string]any)
	creators, _ := info["creators"].([]any)

	var image any
	for _, r := range relationships {
		if r, ok := r.(map[string]any); ok && r["relationshipType"] == "DESCRIBES" {
			image = r["relatedSpdxElement"]
		}
	}
	found := false
	for _, p := range packages {
		if p, ok := p.(map[string]any); ok && image != nil && p["SPDXID"] == image {
			found = true
			p["versionInfo"] = "sha256:" + id
			// Both have the digest of the archive that Syft read. No registry has it.
			delete(p, "checksums")
			delete(p, "externalRefs")
		}
	}
	if !found || info == nil {
		return nil, fmt.Errorf("it doesn't say which image it describes")
	}

	for _, name := range slices.Sorted(maps.Keys(pins)) {
		p := pinPackage(name, pins[name])
		packages = append(packages, p)
		relationships = append(relationships, map[string]any{
			"spdxElementId": p.ID, "relationshipType": "BUILD_DEPENDENCY_OF", "relatedSpdxElement": image,
		})
	}
	info["creators"] = append(creators, "Tool: otary")
	doc["packages"], doc["relationships"] = packages, relationships
	return doc, nil
}

// pinPackage describes a pin. The purl is the name that other tools have for the same thing.
func pinPackage(name string, p *pin.Pin) spdxPackage {
	pkg := spdxPackage{ID: "SPDXRef-Pin-" + name, Name: name, Version: p.Version(), DownloadLocation: "NOASSERTION", SourceInfo: "otary pin"}
	var purl string
	switch p.Type {
	case pin.Git:
		pkg.SourceInfo += ": commit " + p.Commit
		if u, err := url.Parse(p.URL); err == nil && u.Host != "" { // not for git@example.com:a/b
			pkg.DownloadLocation = "git+" + p.URL + "@" + p.Commit
			if repo := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"); u.Hostname() == "github.com" {
				purl = "pkg:github/" + strings.ToLower(repo) + "@" + p.Commit
			}
		}
	case pin.Image:
		pkg.SourceInfo += ": " + p.Image + "@" + p.Digest
		purl = "pkg:oci/" + path.Base(p.Image) + "@" + url.QueryEscape(p.Digest) +
			"?repository_url=" + url.QueryEscape(p.Image) + "&tag=" + url.QueryEscape(p.Tag)
	case pin.Release:
		purl = "pkg:github/" + strings.ToLower(p.Repo) + "@" + url.QueryEscape(p.Version())
		pkg.DownloadLocation = "https://github.com/" + p.Repo + "/releases/tag/" + url.PathEscape(p.Version())
		var sums []string
		for _, arch := range slices.Sorted(maps.Keys(p.Files)) {
			sums = append(sums, arch+" sha256:"+p.Files[arch].SHA256)
		}
		pkg.SourceInfo += ": " + strings.Join(sums, ", ")
	case pin.Snapshot:
		pkg.DownloadLocation = strings.TrimSuffix(p.URL, "/") + "/" + p.Date + "/"
	}
	if purl != "" {
		pkg.ExternalRefs = []spdxRef{{"PACKAGE-MANAGER", "purl", purl}}
	}
	return pkg
}
