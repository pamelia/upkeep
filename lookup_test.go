package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestReport(t *testing.T) {
	const event = `{"msg":"packageFiles with updates","config":{"flux":[{"packageFile":"app.yaml","deps":[
 {"depName":"app","currentValue":"1.0.0","updates":[{"newValue":"1.0.1","newDigest":"sha256:example","updateType":"patch","unknown":"private"}]},
 {"depName":"unavailable","warnings":[{"message":"private"}]},
 {"depName":"ignored","skipReason":"disabled"},
 {"depName":"current","updates":[]}
 ]}]}}`
	var out bytes.Buffer
	if err := report(strings.NewReader(event), &out, "abc"); err != nil {
		t.Fatal(err)
	}
	for _, item := range []string{`"depName":"app"`, `"newValue":"1.0.1"`, `"newDigest":"sha256:example"`, `"incomplete":true`, `"checked":2,"available":1,"skipped":1,"incomplete":1`} {
		if !strings.Contains(out.String(), item) {
			t.Fatalf("missing %s: %s", item, out.String())
		}
	}
	if strings.Contains(out.String(), "private") || strings.Contains(out.String(), `"depName":"current"`) {
		t.Fatal(out.String())
	}
	for _, bad := range []string{"", "{", event + event, event + `{"level":50}`, `{"msg":"packageFiles with updates","config":{"flux":[{"deps":[{"skipReason":"disabled"}]}]}}`} {
		if report(strings.NewReader(bad), &out, "abc") == nil {
			t.Error("accepted incomplete scan")
		}
	}
}
