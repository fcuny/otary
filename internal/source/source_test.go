package source

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"fcuny.net/otary/internal/pin"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestGit(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	first := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "tag", "light")
	git(t, dir, "tag", "-a", "-m", "x", "v1.0.0") // an object of its own
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "second")
	git(t, dir, "tag", "other/v1.0.0")
	git(t, dir, "branch", "a-branch")
	if git(t, dir, "rev-parse", "v1.0.0") == first {
		t.Fatal("v1.0.0 isn't an annotated tag")
	}
	for _, tag := range []string{"light", "v1.0.0"} {
		p, err := Git(t.Context(), dir, tag)
		if err != nil {
			t.Fatal(err)
		}
		if p.Commit != first || p.Tag != tag || p.URL != dir || p.Check() != nil {
			t.Errorf("%s: got %+v, want the commit %s", tag, p, first)
		}
	}
	for _, tag := range []string{"v1.0", "a-branch", "v*", "v2.0.0"} {
		if _, err := Git(t.Context(), dir, tag); err == nil || !strings.Contains(err.Error(), "has no tag "+tag) {
			t.Errorf("%s: got %v", tag, err)
		}
	}
	for _, url := range []string{"https://user:secret@example.invalid/x", "https://secret@example.invalid/x", "https://user:%zzsecret@example.invalid/x", "ssh://user:secret@example.invalid/x"} {
		if _, err := Git(t.Context(), url, "v1"); err == nil || !strings.Contains(err.Error(), "the URL") || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: got %v", url, err)
		}
	}
	if _, err := Git(t.Context(), "--upload-pack=touch "+dir+"/hacked", "v1"); err == nil || !strings.Contains(err.Error(), "'--upload-pack=touch") {
		t.Errorf("a URL that looks like a flag: got %v", err)
	}
}

func TestImage(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir()) // no login
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	ref := strings.TrimPrefix(server.URL, "http://") + "/os/debian:forky"
	tag, err := name.NewTag(ref)
	if err != nil {
		t.Fatal(err)
	}
	index, err := random.Index(10, 1, 2) // two architectures
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(tag, index); err != nil {
		t.Fatal(err)
	}
	want, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}
	p, err := Image(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if p.Digest != want.String() || p.Tag != "forky" || p.Image+":forky" != ref || p.Check() != nil {
		t.Errorf("got %+v, want the digest of the index, %s", p, want)
	}
	for _, bad := range []string{"debian:forky", "docker.io/library/debian", ref + "@" + want.String()} {
		if _, err := Image(t.Context(), bad); err == nil || !strings.Contains(err.Error(), "full name") {
			t.Errorf("%s: got %v", bad, err)
		}
	}
	if _, err := Image(t.Context(), strings.Replace(ref, "forky", "sid", 1)); err == nil {
		t.Error("no error for a tag that doesn't exist")
	}
}

func TestRelease(t *testing.T) {
	sum := strings.Repeat("a", 64)
	var auth string
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/example/tool/releases/tags/v1.0.0+build.1", func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		fmt.Fprintf(w, `{"assets": [{"name": "tool_amd64", "digest": "sha256:%s"}, {"name": "old", "digest": null}]}`, sum)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	defer func(was string) { github = was }(github)
	github = server.URL
	t.Setenv("GH_TOKEN", "secret")

	p, err := Release(t.Context(), "example/tool", "v1.0.0+build.1", map[string]string{"amd64": "tool_amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Files["amd64"]; got != (pin.File{Tag: "v1.0.0+build.1", SHA256: sum}) || p.Repo != "example/tool" || p.Check() != nil {
		t.Errorf("got %+v", p)
	}
	if auth != "Bearer secret" {
		t.Errorf("got the authorization %q", auth)
	}
	for _, tc := range []struct{ repo, tag, file, want string }{
		{"example/tool", "v1.0.0+build.1", "tool_arm64", "has no file tool_arm64, only tool_amd64, old"},
		{"example/tool", "v1.0.0+build.1", "old", "no checksum for old"},
		{"example/tool", "v2.0.0", "tool_amd64", "404"},
		{"https://github.com/example/tool", "v1.0.0", "tool_amd64", "OWNER/REPO"},
	} {
		_, err := Release(t.Context(), tc.repo, tc.tag, map[string]string{"amd64": tc.file})
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s %s %s: got %v, want %q", tc.repo, tc.tag, tc.file, err, tc.want)
		}
	}
}

func TestReleaseWithoutToken(t *testing.T) {
	var auth []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		http.Error(w, "no", http.StatusForbidden)
	}))
	defer server.Close()
	defer func(was string) { github = was }(github)
	github = server.URL
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("PATH", "") // no gh
	_, err := Release(t.Context(), "example/tool", "v1", nil)
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "GH_TOKEN") {
		t.Errorf("got %v", err)
	}
	if len(auth) != 1 || auth[0] != "" {
		t.Errorf("got the authorization %q", auth)
	}
}

// Another host must not get the token.
func TestTokenStaysOnGitHub(t *testing.T) {
	got := "nothing"
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		fmt.Fprint(w, "{}")
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1), http.StatusFound)
	}))
	defer server.Close()
	defer func(was string) { github = was }(github)
	github = server.URL
	t.Setenv("GH_TOKEN", "secret")
	if _, err := Release(t.Context(), "example/tool", "v1", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Errorf("the other host got %q", got)
	}
}
