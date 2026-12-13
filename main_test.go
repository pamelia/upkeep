package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExtract(t *testing.T) {
	const input = `{"msg":"starting","level":30}
{"msg":"Extracted dependencies","packageFiles":{"gomod":[{"packageFile":"lib/go.mod","deps":[{"depName":"go","currentValue":"1.26.0","replaceString":"private text"}]}],"dockerfile":[{"packageFile":"Dockerfile","deps":[{"depName":"base","currentDigest":"sha256:abc","skipReason":"unsupported"}]}]}}`
	got, err := extract(strings.NewReader(input), "abc")
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != "abc" || got.Files["gomod"][0].Dependencies[0].Version != "1.26.0" {
		t.Fatalf("unexpected inventory: %#v", got)
	}
	dep := got.Files["dockerfile"][0].Dependencies[0]
	if dep.Skipped != "unsupported" || dep.Digest != "sha256:abc" {
		t.Fatalf("missing metadata: %#v", dep)
	}
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(string(raw), "private text") {
		t.Fatalf("unexpected output %s: %v", raw, err)
	}
	for _, broken := range []string{"", "{", input + input, input + `{"level":50}`, `{"msg":"Extracted dependencies","packageFiles":{}}`} {
		if _, err := extract(strings.NewReader(broken), "abc"); err == nil {
			t.Error("accepted incomplete or ambiguous scan")
		}
	}
}
