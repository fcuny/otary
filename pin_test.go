package main

import (
	"os"
	"strings"
	"testing"
)

var (
	commitA = strings.Repeat("a", 40)
	commitB = strings.Repeat("b", 40)
)

func toolPin(tag, commit string) string {
	return "{\n  \"type\": \"git\",\n  \"url\": \"https://example.com/tool\",\n  \"tag\": \"" + tag + "\",\n  \"commit\": \"" + commit + "\"\n}\n"
}

func TestPinsInPlanAndList(t *testing.T) {
	tmp := t.TempDir()
	r := newRepo(t)
	t.Setenv("TMPDIR", tmp)
	r.write("otary.toml", "[pin]\npath = \"pins\"\n[image.base]\ncontext = \"base\"\nargs = { TOOL = \"pin.tool.tag\" }\n")
	r.write("base/Containerfile", "FROM scratch\nARG TOOL\nRUN get $TOOL\n")
	r.write("pins/tool.json", toolPin("v1.0.0", commitA))
	r.write("pins/spare.json", toolPin("v3.0.0", commitB))

	want := "spare  v3.0.0  bbbbbbbbbbbb  not used\ntool   v1.0.0  aaaaaaaaaaaa  image.base\n"
	if got, err := r.otary("pin", "list"); err != nil || got != want { // without any commit
		t.Errorf("got %v\n%s\nwant\n%s", err, got, want)
	}

	r.commit("pins")
	r.write("pins/tool.json", toolPin("v1.0.1", commitB))
	r.write("pins/spare.json", toolPin("v3.0.1", commitA))
	got, err := r.otary("plan", "--since", "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2 files changed, 1 used by no image or test", "tool v1.0.0 -> v1.0.1\n", "test:\n  pins/spare.json\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}

	r.write("pins/tool.json", toolPin("v1.0.0", commitB))
	if _, err := r.otary("plan", "--since", "main"); err == nil || !strings.Contains(err.Error(), "pins/tool.json: the tag v1.0.0 moved") {
		t.Errorf("a moved tag: got %v", err)
	}
	r.write("pins/tool.json", "{}")
	if got, err := r.otary("pin", "list"); err == nil || !strings.HasPrefix(got, "spare") {
		t.Errorf("list shows the good pins, and fails for the bad one: got %v\n%s", err, got)
	}
	r.write("otary.toml", "[image.base]\ncontext = \"base\"\n")
	if _, err := r.otary("pin", "list"); err == nil || !strings.Contains(err.Error(), "otary pin init") {
		t.Errorf("without a [pin] section: got %v", err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("left in the temporary folder: %v %v", left, err)
	}
}
