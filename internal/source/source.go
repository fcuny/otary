// Package source asks where a dependency comes from what exactly a version is: the commit of a tag,
// the digest of an image, or the checksum of a file.
package source

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"fcuny.net/otary/internal/pin"
)

// github is the only host that gets a GitHub token.
var github = "https://api.github.com"

// Git pins a tag of a git repository. It uses git, with its credentials.
func Git(ctx context.Context, repo, tag string) (*pin.Pin, error) {
	u, err := url.Parse(repo)
	if err != nil && strings.Contains(repo, "://") {
		return nil, fmt.Errorf("the URL isn't valid") // err has the URL, and that can have a password
	}
	if err == nil && u.User != nil {
		if _, password := u.User.Password(); password || u.Scheme != "ssh" {
			return nil, fmt.Errorf("the URL has credentials, and they would end up in the pin: use a git credential helper")
		}
	}
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--tags", "--", repo, "refs/tags/"+tag, "refs/tags/"+tag+"^{}")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0") // fail instead of waiting for a password
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-remote: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	refs := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if id, ref, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
			refs[ref] = id
		}
	}
	commit := refs["refs/tags/"+tag+"^{}"] // an annotated tag is an object of its own
	if commit == "" {
		commit = refs["refs/tags/"+tag]
	}
	if commit == "" {
		return nil, fmt.Errorf("%s has no tag %s", repo, tag)
	}
	return &pin.Pin{Type: pin.Git, URL: repo, Tag: tag, Commit: commit}, nil
}

// Image pins the digest of an image. If there is one for each architecture, the digest covers them all.
func Image(ctx context.Context, ref string) (*pin.Pin, error) {
	tag, err := name.NewTag(ref, name.StrictValidation)
	if err != nil {
		return nil, fmt.Errorf("%w: use the full name, such as docker.io/library/debian:forky", err)
	}
	image, err := remote.Get(tag, remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain))
	if err != nil {
		return nil, err
	}
	return &pin.Pin{Type: pin.Image, Image: strings.TrimSuffix(ref, ":"+tag.TagStr()), Tag: tag.TagStr(), Digest: image.Digest.String()}, nil
}

// Release pins files of a GitHub release. files has the name of each one, by architecture.
func Release(ctx context.Context, repo, tag string, files map[string]string) (*pin.Pin, error) {
	if strings.Count(repo, "/") != 1 {
		return nil, fmt.Errorf("%s isn't a GitHub repository: use OWNER/REPO", repo)
	}
	var release struct {
		Assets []struct{ Name, Digest string }
	}
	if err := get(ctx, "/repos/"+repo+"/releases/tags/"+url.PathEscape(tag), &release); err != nil {
		return nil, fmt.Errorf("release %s of %s: %w", tag, repo, err)
	}
	p := &pin.Pin{Type: pin.Release, Repo: repo, Files: map[string]pin.File{}}
	var names []string
	for _, a := range release.Assets {
		names = append(names, a.Name)
	}
	for arch, file := range files {
		i := slices.Index(names, file)
		if i < 0 {
			return nil, fmt.Errorf("release %s of %s has no file %s, only %s", tag, repo, file, strings.Join(names, ", "))
		}
		sum, ok := strings.CutPrefix(release.Assets[i].Digest, "sha256:")
		if !ok {
			return nil, fmt.Errorf("GitHub has no checksum for %s: it only has them since June 2025", file)
		}
		p.Files[arch] = pin.File{Tag: tag, SHA256: sum}
	}
	return p, nil
}

func get(ctx context.Context, path string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, github+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	token := githubToken(ctx)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		hint := ""
		if token == "" {
			hint = ". There is no GitHub token: set GH_TOKEN or run gh auth login, if the repository is private or if this is the rate limit"
		}
		return fmt.Errorf("GitHub says %s%s", resp.Status, hint)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v)
}

// githubToken finds a token where gh does. It returns nothing without one: a public repository doesn't need it.
func githubToken(ctx context.Context) string {
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := os.Getenv(name); token != "" {
			return token
		}
	}
	out, err := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
