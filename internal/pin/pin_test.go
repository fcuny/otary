package pin

import (
	"strings"
	"testing"
)

var (
	a = strings.Repeat("a", 64)
	b = strings.Repeat("b", 64)
	c = strings.Repeat("c", 40)
	d = strings.Repeat("d", 40)
)

func git(tag, commit string) *Pin {
	return &Pin{Type: Git, URL: "https://example.com/tool", Tag: tag, Commit: commit}
}

func image(tag, digest string) *Pin {
	return &Pin{Type: Image, Image: "example.com:5000/os/debian", Tag: tag, Digest: "sha256:" + digest}
}

func release(tag, amd64, arm64 string) *Pin {
	return &Pin{Type: Release, Repo: "example/tool", Files: map[string]File{"amd64": {Tag: tag, SHA256: amd64}, "arm64": {Tag: tag, SHA256: arm64}}}
}

func snapshot(date string) *Pin {
	return &Pin{Type: Snapshot, URL: "https://example.com/packages", Date: date}
}

// What Encode writes, Parse has to read, and a Renovate update only changes the lines it has to.
func TestEncode(t *testing.T) {
	p := git("v1.0.0", c)
	p.Versioning = `regex:^v(?<major>\d+)$`
	want := `{
  "type": "git",
  "url": "https://example.com/tool",
  "tag": "v1.0.0",
  "commit": "` + c + `",
  "versioning": "regex:^v(?<major>\\d+)$"
}
`
	for _, p := range []*Pin{p, image("forky", a), release("v1.0.0", a, b), snapshot("20261225T202854Z")} {
		text, err := p.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if p.Type == Git && string(text) != want {
			t.Errorf("got %s", text)
		}
		again, err := Parse(text)
		if err != nil {
			t.Fatalf("%v: %s", err, text)
		}
		if text2, _ := again.Encode(); string(text2) != string(text) {
			t.Errorf("got %s, want %s", text2, text)
		}
	}
}

func TestParseErrors(t *testing.T) {
	gitPin := `{"type": "git", "url": "u", "tag": "v1", "commit": "` + c + `"}`
	imagePin := `{"type": "image", "image": "debian", "tag": "forky", "digest": "sha256:` + a + `"}`
	releasePin := `{"type": "release", "repo": "o/r", "files": {"amd64": {"tag": "v1", "sha256": "` + a + `"}, "arm64": {"tag": "v1", "sha256": "` + b + `"}}}`
	snapshotPin := `{"type": "snapshot", "url": "u", "date": "20261225T202854Z"}`
	for name, tc := range map[string]struct{ text, from, to, want string }{
		"unknown field":         {gitPin, `"url"`, `"note": "x", "url"`, "unknown object member name"},
		"unknown field in file": {releasePin, `"tag"`, `"url": "x", "tag"`, "unknown object member name"},
		"no commit":             {gitPin, `, "commit": "` + c + `"`, "", "no commit"},
		"a short commit":        {gitPin, c, "cccc", "isn't a commit"},
		"another type's field":  {gitPin, `"url"`, `"digest": "x", "url"`, "has no digest"},
		"unknown type":          {gitPin, `"git"`, `"tarball"`, "isn't a type of pin"},
		"a field in capitals":   {gitPin, `"tag"`, `"Tag"`, "Tag"},
		"a field twice":         {gitPin, `"tag"`, `"tag": "v0", "tag"`, "duplicate"},
		"a file field twice":    {releasePin, `"tag"`, `"tag": "v0", "tag"`, "duplicate"},
		"two pins":              {gitPin, "}", "} {}", "after top-level value"},
		"a tag in the image":    {imagePin, `"debian"`, `"debian:forky"`, "have their own fields"},
		"a short digest":        {imagePin, a, "aaaa", "isn't a digest"},
		"no algorithm":          {imagePin, "sha256:", "", "isn't a digest"},
		"a move of an image":    {imagePin, `"image",`, `"image", "accepted_move": "x",`, "has no accepted_move"},
		"a move of a release":   {releasePin, `"release",`, `"release", "accepted_move": "x",`, "has no accepted_move"},
		"different tags":        {releasePin, `"v1"`, `"v2"`, "different tags"},
		"no tag for a file":     {releasePin, `"tag": "v1", `, "", "no tag"},
		"a bad checksum":        {releasePin, a, "aaaa", "isn't a checksum"},
		"a URL as the repo":     {releasePin, "o/r", "https://github.com/o/r", "OWNER/REPO"},
		"no date":               {snapshotPin, `, "date": "20261225T202854Z"`, "", "no date"},
		"a day":                 {snapshotPin, "20261225T202854Z", "20261225", "isn't a date"},
		"a day that isn't":      {snapshotPin, "20261225T202854Z", "20260230T000000Z", "isn't a date"},
		"half a second":         {snapshotPin, "54Z", "54.5Z", "isn't a date"},
		"a date in the future":  {snapshotPin, "2026", "9999", "in the future"},
		"a tag for a snapshot":  {snapshotPin, `"url"`, `"tag": "forky", "url"`, "has no tag"},
		"no files":              {`{"type": "release", "repo": "o/r"}`, "", "", "no files"},
	} {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(tc.text, tc.from, tc.to, 1)
			if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
	for _, text := range []string{gitPin, imagePin, releasePin, snapshotPin} {
		if _, err := Parse([]byte(text)); err != nil {
			t.Errorf("%v: %s", err, text)
		}
	}
}

func TestField(t *testing.T) {
	for _, tc := range []struct {
		pin         *Pin
		field, want string
	}{
		{git("v1.0.0", c), "tag", "v1.0.0"},
		{git("v1.0.0", c), "version", "1.0.0"},
		{git("1.0.0", c), "version", "1.0.0"},
		{git("v1.0.0", c), "commit", c},
		{image("forky", a), "ref", "example.com:5000/os/debian@sha256:" + a},
		{image("forky", a), "digest", "sha256:" + a},
		{image("forky", a), "tag", "forky"},
		{release("v2.0.0", a, b), "version", "2.0.0"},
		{release("v2.0.0", a, b), "tag", "v2.0.0"},
		{release("v2.0.0", a, b), "sha256.arm64", b},
		{snapshot("20261225T202854Z"), "date", "20261225T202854Z"},
	} {
		if got, err := tc.pin.Field(tc.field); err != nil || got != tc.want {
			t.Errorf("%s of a %s pin: got %q, %v", tc.field, tc.pin.Type, got, err)
		}
	}
	for field, want := range map[string]string{"sha256": "sha256.ARCH", "sha256.riscv64": "only for amd64, arm64", "digest": "no field digest"} {
		if _, err := release("v1", a, b).Field(field); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", field, err, want)
		}
	}
	if _, err := git("v1", c).Field("sha256.amd64"); err == nil {
		t.Error("a git pin has no checksum")
	}
	if _, err := snapshot("20261225T202854Z").Field("tag"); err == nil || !strings.HasSuffix(err.Error(), "no field tag, only date") {
		t.Errorf("a snapshot has no tag: got %v", err)
	}
}

func TestCheckUpdate(t *testing.T) {
	accepted := git("v1", d)
	accepted.AcceptedMove = d
	stale := git("v1", d)
	stale.AcceptedMove = c
	elsewhere := git("v1", d)
	elsewhere.URL = "https://example.com/fork"
	acceptedFile := release("v1", a, a)
	acceptedFile.Files["arm64"] = File{Tag: "v1", SHA256: a, AcceptedMove: a}
	sameFile := release("v2", b, b)
	sameFile.Files["arm64"] = File{Tag: "v2", SHA256: b, AcceptedMove: b}
	otherFile := release("v2", b, b)
	otherFile.Files["arm64"] = File{Tag: "v2", SHA256: b, AcceptedMove: a}
	for name, tc := range map[string]struct {
		old, now *Pin
		want     string // empty: the update is fine
	}{
		"a new tag":                       {git("v1", c), git("v2", d), ""},
		"two tags for a commit":           {git("v1", c), git("v2", c), ""},
		"a moved tag":                     {git("v1", c), git("v1", d), "the tag v1 moved"},
		"accepted":                        {git("v1", c), accepted, ""},
		"another move accepted":           {git("v1", c), stale, "the tag v1 moved"},
		"another repository":              {git("v1", c), elsewhere, ""},
		"a new image digest":              {image("forky", a), image("forky", b), ""},
		"a new release":                   {release("v1", a, b), release("v2", b, a), ""},
		"a new date":                      {snapshot("20261218T000000Z"), snapshot("20261225T202854Z"), ""},
		"an older date":                   {snapshot("20261225T202854Z"), snapshot("20261218T000000Z"), ""},
		"a changed file":                  {release("v1", a, b), release("v1", a, a), "checksum for arm64"},
		"an accepted file":                {release("v1", a, b), acceptedFile, ""},
		"a release without the arm64 one": {release("v1", a, b), release("v2", b, b), "still the one of v1"},
		"the same file in both, accepted": {release("v1", a, b), sameFile, ""},
		"another file accepted":           {release("v1", a, b), otherFile, "set accepted_move to the checksum"},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckUpdate(tc.old, tc.now)
			if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestChange(t *testing.T) {
	elsewhere := git("v1", c)
	elsewhere.URL = "https://example.com/fork"
	for _, tc := range []struct {
		old, now *Pin
		want     string
	}{
		{git("v1", c), git("v2", d), "v1 -> v2"},
		{git("v1", c), git("v1", d), "v1 cccccccccccc -> dddddddddddd"},
		{git("v1", c), elsewhere, "https://example.com/tool -> https://example.com/fork"},
		{image("forky", a), image("forky", b), "forky aaaaaaaaaaaa -> bbbbbbbbbbbb"},
		{release("v1", a, b), release("v1", a, a), "v1 arm64 bbbbbbbbbbbb -> aaaaaaaaaaaa"},
		{snapshot("20261218T000000Z"), snapshot("20261225T202854Z"), "20261218T000000Z -> 20261225T202854Z"},
		{git("v1", c), git("v1", c), ""},
	} {
		if got := Change(tc.old, tc.now); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
