package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// What Syft writes for an image with one package, without the fields that otary doesn't touch.
const syftDocument = `{
  "spdxVersion": "SPDX-2.3",
  "creationInfo": {"created": "2026-12-26T00:00:00Z", "creators": ["Tool: syft-1.58.0"]},
  "packages": [
    {"name": "bash", "SPDXID": "SPDXRef-Package-bash", "versionInfo": "5.3", "checksums": ["bash"], "externalRefs": ["bash"]},
    {"name": "x", "SPDXID": "SPDXRef-Image", "versionInfo": "sha256:archive", "checksums": ["archive"], "externalRefs": ["archive"]}
  ],
  "relationships": [
    {"spdxElementId": "SPDXRef-Image", "relatedSpdxElement": "SPDXRef-Package-bash", "relationshipType": "CONTAINS"},
    {"spdxElementId": "SPDXRef-DOCUMENT", "relatedSpdxElement": "SPDXRef-Image", "relationshipType": "DESCRIBES"}
  ]
}`

// The image web has pins of its own, and base has the others. Nothing uses the pin other.
func sbomRepo(t *testing.T) testRepo {
	sum := strings.Repeat("c", 64)
	r := newRepo(t)
	r.write("otary.toml", `
[pin]
path = "pins"
[sbom]
syft = "pin.syft.ref"
[image.base]
context = "base"
args = { DEBIAN = "pin.debian.ref", TOOL = "pin.tool.tag", COMMIT = "pin.tool.commit", DATE = "pin.packages.date" }
[image.web]
context = "web"
args = { BASE = "image.base", SUM = "pin.server.sha256.amd64", COMMIT = "pin.private.commit" }
`)
	r.write("base/Containerfile", "ARG DEBIAN\nFROM ${DEBIAN}\nARG TOOL\nARG COMMIT\nARG DATE\nRUN get $TOOL $COMMIT $DATE\n")
	r.write("web/Containerfile", "ARG BASE\nFROM ${BASE}\nARG SUM\nARG COMMIT\nRUN get $SUM $COMMIT\n")
	r.write("pins/debian.json", `{"type": "image", "image": "docker.io/library/debian", "tag": "forky", "digest": "sha256:`+sum+`"}`)
	r.write("pins/other.json", toolPin("v3.0.0", commitB))
	r.write("pins/packages.json", `{"type": "snapshot", "url": "https://example.com/debian", "date": "20261218T000000Z"}`)
	r.write("pins/private.json", `{"type": "git", "url": "git@example.com:a/b.git", "tag": "v2", "commit": "`+commitB+`"}`)
	r.write("pins/server.json", `{"type": "release", "repo": "Example/Server", "files": {"arm64": {"tag": "v1.0.0+a", "sha256": "`+sum+`"}, "amd64": {"tag": "v1.0.0+a", "sha256": "`+sum+`"}}}`)
	r.write("pins/syft.json", `{"type": "image", "image": "example.com/syft", "tag": "v1", "digest": "sha256:`+sum+`"}`)
	r.write("pins/tool.json", `{"type": "git", "url": "https://github.com/Example/tool.git", "tag": "v1.0.0", "commit": "`+commitA+`"}`)
	return r
}

func TestSBOM(t *testing.T) {
	tmp := t.TempDir()
	r, f := sbomRepo(t), newFake(t)
	t.Setenv("TMPDIR", tmp)
	f.write("syft", syftDocument)
	f.write("images", "example.com/web:v7 linux/amd64\n")

	out, err := r.otary("sbom", "web", "--image", "example.com/web:v7")
	if err != nil {
		t.Fatal(err)
	}
	c := strings.Repeat("c", 64)
	wantLog := `save --quiet --format oci-archive --output TMP/image.tar 1d1d
run --rm --network none --security-opt label=disable --volume TMP/image.tar:/image.tar:ro --env SYFT_LINUX_KERNEL_CATALOG_MODULES=false example.com/syft@sha256:HASH` + c[12:] + ` scan oci-archive:/image.tar --quiet --output spdx-json@2.3 --source-name example.com/web:v7
`
	if got := f.log(); got != wantLog {
		t.Errorf("podman: got\n%s\nwant\n%s", got, wantLog)
	}

	var doc struct {
		CreationInfo            struct{ Creators []string }
		Packages, Relationships []map[string]any
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	lines := []string{strings.Join(doc.CreationInfo.Creators, ", ")}
	for _, list := range [][]map[string]any{doc.Packages, doc.Relationships} {
		for _, entry := range list {
			line, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, strings.ReplaceAll(string(line), `\u0026`, "&"))
		}
	}
	pin := func(name, version, source, location, purl string) string {
		refs := ""
		if purl != "" {
			refs = `"externalRefs":[{"referenceCategory":"PACKAGE-MANAGER","referenceLocator":"` + purl + `","referenceType":"purl"}],`
		}
		return `{"SPDXID":"SPDXRef-Pin-` + name + `","downloadLocation":"` + location + `",` + refs + `"filesAnalyzed":false,"name":"` + name + `","sourceInfo":"otary pin` + source + `","versionInfo":"` + version + `"}`
	}
	uses := func(name string) string {
		return `{"relatedSpdxElement":"SPDXRef-Image","relationshipType":"BUILD_DEPENDENCY_OF","spdxElementId":"SPDXRef-Pin-` + name + `"}`
	}
	want := []string{
		"Tool: syft-1.58.0, Tool: otary",
		`{"SPDXID":"SPDXRef-Package-bash","checksums":["bash"],"externalRefs":["bash"],"name":"bash","versionInfo":"5.3"}`,
		`{"SPDXID":"SPDXRef-Image","name":"x","versionInfo":"sha256:1d1d"}`,
		pin("debian", "forky", ": docker.io/library/debian@sha256:"+c, "NOASSERTION", "pkg:oci/debian@sha256%3A"+c+"?repository_url=docker.io%2Flibrary%2Fdebian&tag=forky"),
		pin("packages", "20261218T000000Z", "", "https://example.com/debian/20261218T000000Z/", ""),
		pin("private", "v2", ": commit "+commitB, "NOASSERTION", ""),
		pin("server", "v1.0.0+a", ": amd64 sha256:"+c+", arm64 sha256:"+c, "https://github.com/Example/Server/releases/tag/v1.0.0+a", "pkg:github/example/server@v1.0.0%2Ba"),
		pin("tool", "v1.0.0", ": commit "+commitA, "git+https://github.com/Example/tool.git@"+commitA, "pkg:github/example/tool@"+commitA),
		`{"relatedSpdxElement":"SPDXRef-Package-bash","relationshipType":"CONTAINS","spdxElementId":"SPDXRef-Image"}`,
		`{"relatedSpdxElement":"SPDXRef-Image","relationshipType":"DESCRIBES","spdxElementId":"SPDXRef-DOCUMENT"}`,
		uses("debian"), uses("packages"), uses("private"), uses("server"), uses("tool"),
	}
	if got, want := strings.Join(lines, "\n"), strings.Join(want, "\n"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}

	// Without --image, it's the one that build makes. Only base's own pins count.
	if out, err := r.otary("sbom", "base"); err == nil || !strings.Contains(err.Error(), "run otary build base") {
		t.Errorf("before the build: got %v\n%s", err, out)
	}
	f.write("history-debian@sha256:"+c, "")
	if _, err := r.otary("build", "base"); err != nil {
		t.Fatal(err)
	}
	f.log()
	out, err = r.otary("sbom", "base")
	if err != nil || strings.Contains(out, "SPDXRef-Pin-server") || !strings.Contains(out, "SPDXRef-Pin-tool") {
		t.Errorf("base: got %v\n%s", err, out)
	}
	if got := f.log(); !strings.HasSuffix(got, "--source-name localhost/otary/base:HASH\n") {
		t.Errorf("podman for base: got\n%s", got)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("left in the temporary folder: %v %v", left, err)
	}
}

func TestSBOMErrors(t *testing.T) {
	const image = "example.com/web:v7"
	for name, tc := range map[string]struct {
		args   []string
		syft   string
		config string // what replaces the scanner
		want   string
	}{
		"unknown image":         {args: []string{"nope"}, want: "there is no image nope"},
		"not in podman":         {args: []string{"web", "--image", "example.com/web:v8"}, want: "podman doesn't have example.com/web:v8: pull it first"},
		"a transport":           {args: []string{"web", "--image", "dir:/tmp"}, want: "--image"},
		"empty":                 {args: []string{"web", "--image", ""}, want: "--image"},
		"no scanner":            {args: []string{"web", "--image", image}, config: " ", want: "add syft"},
		"syft fails":            {args: []string{"web", "--image", image}, want: "podman run: exit status 1"},
		"not JSON":              {args: []string{"web", "--image", image}, syft: "x", want: "the document from Syft: invalid"},
		"no image in it":        {args: []string{"web", "--image", image}, syft: strings.Replace(syftDocument, "DESCRIBES", "OTHER", 1), want: "which image"},
		"another image in it":   {args: []string{"web", "--image", image}, syft: strings.Replace(syftDocument, `"SPDXID": "SPDXRef-Image"`, `"SPDXID": "x"`, 1), want: "which image"},
		"empty document":        {args: []string{"web", "--image", image}, syft: "{}", want: "which image"},
		"scanner without a pin": {args: []string{"web", "--image", image}, config: "[sbom]\nsyft = \"pin.nope.ref\"\n", want: "sbom.syft uses pin.nope, but git has no pins/nope.json"},
	} {
		t.Run(name, func(t *testing.T) {
			r, f := sbomRepo(t), newFake(t)
			f.write("images", image+" linux/arm64\n")
			if tc.syft != "" {
				f.write("syft", tc.syft)
			}
			if tc.config != "" {
				r.write("otary.toml", strings.Replace(r.read("otary.toml"), "[sbom]\nsyft = \"pin.syft.ref\"\n", tc.config, 1))
			}
			out, err := r.otary(append([]string{"sbom"}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || out != "" {
				t.Errorf("got %v, want %q\n%s", err, tc.want, out)
			}
		})
	}
}
