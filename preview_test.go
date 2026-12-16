package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const inventoryEvent = `{"msg":"packageFiles with updates","config":{"gomod":[{"packageFile":"service/go.mod","deps":[
 {"depName":"k8s.io/client-go","currentValue":"v0.36.2","updates":[{"newValue":"v0.37.4","branchName":"mp/upkeep/group"}]},
 {"depName":"k8s.io/api","currentValue":"v0.36.2","updates":[{"newValue":"v0.37.4","branchName":"mp/upkeep/group"}]},
 {"depName":"example.org/young","currentValue":"v1.0.0","updates":[{"newValue":"v1.0.1","branchName":"mp/upkeep/young"}]}
]}]}}`
const commitEvent = `{"msg":"DRY-RUN: Would commit files to branch mp/upkeep/group","branchName":"mp/upkeep/group","files":[{"path":"service/go.mod"},{"path":"service/go.sum","rawContents":"PRIVATE"},{"path":"service/go.mod","contents":"PRIVATE"}],"message":"PRIVATE"}`
const finishedEvent = `{"msg":"Repository finished","result":"done"}`

func TestPreview(t *testing.T) {
	for _, failure := range []string{"", "lock file error", "Failed to update go.sum", "PR is older than 2 hours, raise PR with lock file errors"} {
		t.Run(failure, func(t *testing.T) {
			event := `{"branch":"mp/upkeep/group","msg":"` + failure + `","err":{"message":"PRIVATE"}}`
			p, s, err := plans(strings.NewReader(inventoryEvent+event+commitEvent+finishedEvent), "example/service")
			if err != nil || len(p) != 2 || len(p[0].Changes) != 2 || len(p[0].Files) != 2 || p[0].CI != "not-run" || p[1].Status != "held" || s.Held != 1 {
				t.Fatalf("%v %+v", err, s)
			}
			if failure != "" && (p[0].Status != "blocked" || s.Blocked != 1 || s.Proposed != 0) {
				t.Fatal("broken artifacts proposed")
			}
			if failure == "" && (p[0].Status != "would-propose" || s.Proposed != 1 || s.Blocked != 0) {
				t.Fatal("missing proposal")
			}
			data, _ := json.Marshal(p)
			if strings.Contains(string(data), "PRIVATE") {
				t.Fatal("debug data exposed")
			}
		})
	}
}
func TestInvalidPreview(t *testing.T) {
	for _, input := range []string{"", inventoryEvent + commitEvent, commitEvent + finishedEvent, inventoryEvent + inventoryEvent + finishedEvent, inventoryEvent + commitEvent + commitEvent + finishedEvent, inventoryEvent + `{"level":50}` + finishedEvent, inventoryEvent + finishedEvent + "PRIVATE", inventoryEvent + `{"msg":"Repository finished","result":"failed"}`} {
		if p, _, err := plans(strings.NewReader(input), "example/service"); err == nil || p != nil || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatal("unsafe or partial result")
		}
	}
	t.Setenv("UPKEEP_PROPOSE", "true")
	t.Setenv("UPKEEP_REPOSITORY", "example/service")
	if err := preview(); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatal("accepted write mode")
	}
}

func TestCuenvPreview(t *testing.T) {
	for _, result := range []string{"failed", "retry", "ready", "PRIVATE"} {
		t.Run(result, func(t *testing.T) {
			event := `{"msg":"Upkeep cuenv preflight","branchName":"mp/upkeep/group","cuenv":"` + result + `","output":"PRIVATE"}`
			rows, summary, err := plans(strings.NewReader(inventoryEvent+event+commitEvent+finishedEvent), "example/service")
			if result == "PRIVATE" {
				if err == nil || rows != nil {
					t.Fatal("accepted unexpected runner status")
				}
				return
			}
			if err != nil || len(rows) != 2 || rows[0].CI != "not-run" {
				t.Fatalf("unexpected preview: %+v %v", rows, err)
			}
			if result == "ready" {
				if summary.Proposed != 1 || rows[0].Reason != "" {
					t.Fatal("passing preflight blocked the proposal")
				}
			} else if summary.Blocked != 1 || summary.Proposed != 0 || rows[0].Reason != "cuenv-"+result {
				t.Fatalf("preflight block lost: %+v", summary)
			}
		})
	}
}
