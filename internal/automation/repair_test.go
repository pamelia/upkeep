package automation

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const baseMod = `module example.org/service

go 1.25.0

require example.org/client v1.0.0

require example.org/schema v1.0.0 // indirect
`

func TestRepairGraphBoundaries(t *testing.T) {
	f, targets := indirectUpgrades([]byte(baseMod), []byte(strings.Replace(baseMod, "schema v1.0.0", "schema v1.3.0", 1)))
	if len(targets) != 1 || targets[0] != "example.org/schema" {
		t.Fatal(targets)
	}
	for _, bad := range []string{strings.Replace(baseMod, "client v1.0.0", "client v1.1.0", 1), baseMod + "replace example.org/schema => ../schema\n", strings.Replace(baseMod, "schema v1.0.0", "schema v0.9.0", 1)} {
		if _, targets := indirectUpgrades([]byte(baseMod), []byte(bad)); len(targets) != 0 {
			t.Fatal("unsafe update")
		}
	}
	graph := "example.org/client@v1.0.0 example.org/schema@v1.0.0"
	var row candidateModule
	if err := json.Unmarshal([]byte(repairInventory), &row); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		graph, file string
		age         time.Duration
		want        int
	}{
		{graph, "go.mod", 72 * time.Hour, 1},
		{graph, "go.mod", 0, 1},
		{graph, "go.mod", -time.Second, 0},
		{graph, "x/go.mod", 72 * time.Hour, 0}, {"", "go.mod", 72 * time.Hour, 0},
	} {
		got := peers(f, tc.graph, tc.file, targets[0], []candidateModule{row}, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).Add(tc.age))
		if len(got) != tc.want {
			t.Fatal(tc, got)
		}
	}
}

const repairInventory = `{"manager":"gomod","datasource":"go","file":"go.mod","depName":"example.org/client","currentValue":"v1.0.0","updates":[{"newValue":"v1.1.0","updateType":"minor","releaseTimestamp":"2025-01-01T00:00:00Z"}]}`

func TestRepairFromFailedGate(t *testing.T) {
	bin := t.TempDir()
	// No registry or GitHub traffic. Tidy simulates a consumer selecting a
	// newer schema that is older than the broken standalone proposal.
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(`#!/bin/sh
set -eu
test "$GOTOOLCHAIN" = local
test "$GOWORK" = off
test -z "${GH_TOKEN:-}"
case "$2" in
graph) echo 'example.org/client@v1.0.0 example.org/schema@v1.0.0' ;;
tidy) grep -q 'client v1.1.0' go.mod
 sed 's/schema v1.0.0/schema v1.2.0/' go.mod > mod && mv mod go.mod; echo refreshed > go.sum ;;
*) exit 1 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_TOKEN", "dummy")
	for _, tc := range []struct {
		mode, want string
		writes     int
	}{
		{"preview", "would-repair", 0}, {"apply", "repaired", 2}, {"unrelated", "review", 0}, {"stale", "review", 0}, {"unsigned", "review", 0}, {"retried", "exhausted", 0}, {"green", "", 0}, {"race", "error", 0},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			base := strings.Repeat("a", 40)
			head := strings.Repeat("b", 40)
			var calls, writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				route := strings.TrimPrefix(q.URL.Path, "/repos/owner/service")
				if q.Method != "GET" {
					writes.Add(1)
				}
				response := func(v any) {
					if err := json.NewEncoder(w).Encode(v); err != nil {
						t.Error(err)
					}
				}
				pr := func() pull {
					p := pull{Number: 9, State: "open", Changed: 2}
					p.Head.Ref = "mp/upkeep/schema"
					p.Base.Ref = "main"
					p.Head.SHA = head
					p.Base.SHA = base
					p.Base.Repo.FullName = "owner/service"
					p.Head.Repo = p.Base.Repo
					p.User.Login = "demo[bot]"
					if tc.mode == "retried" {
						p.Labels = append(p.Labels, struct{ Name string }{repairLabel})
					}
					return p
				}
				switch route {
				case "/pulls":
					response([]pull{pr()})
				case "/pulls/9":
					p := pr()
					if calls.Add(1) > 1 && tc.mode == "race" {
						p.Head.SHA = base
					}
					response(p)
				case "/commits/" + head + "/check-runs":
					conclusion := "failure"
					if tc.mode == "green" {
						conclusion = "success"
					}
					run := fmt.Sprintf(`"app":{"id":15368},"head_sha":"%s","status":"completed","conclusion":"%s","check_suite":{"id":12}`, head, conclusion)
					extra := ""
					if q.URL.Query().Get("check_name") == "" {
						extra = `,{"id":11,"name":"build",` + run + `}`
					}
					fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"name":"upgrade-gate",%s}%s]}`, run, extra)
				case "/commits/" + head:
					parent := base
					if tc.mode == "stale" {
						parent = head
					}
					fmt.Fprintf(w, `{"sha":"%s","parents":[{"sha":"%s"}],"author":{"login":"demo[bot]"},"commit":{"verification":{"verified":%t}},"files":[{"filename":"go.mod","status":"modified"},{"filename":"go.sum","status":"modified"}]}`, head, parent, tc.mode != "unsigned")
				case "/contents/go.mod", "/contents/go.sum", "/contents/main.go":
					content := baseMod
					if q.URL.Query().Get("ref") == head {
						content = strings.Replace(content, "schema v1.0.0", "schema v1.3.0", 1)
					}
					response(map[string]string{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))})
				case "/check-runs/11/annotations":
					msg := "unknown field in example.org/schema/common"
					if tc.mode == "unrelated" {
						msg = "network problem"
					}
					response([]map[string]string{{"message": msg}})
				case "/git/trees/" + base:
					fmt.Fprint(w, `{"tree":[{"path":"main.go","mode":"100644","size":10}]}`)
				case "/issues/9/labels":
					fmt.Fprint(w, `[{"name":"upkeep-repair"}]`)
				case "/graphql":
					var payload struct {
						Variables struct {
							Input struct {
								ExpectedHeadOid string
								Branch          struct{ BranchName string }
								FileChanges     struct{ Additions []struct{ Path string } }
							}
						}
					}
					if err := json.NewDecoder(q.Body).Decode(&payload); err != nil {
						t.Error(err)
					}
					input := payload.Variables.Input
					if input.ExpectedHeadOid != head || input.Branch.BranchName != "mp/upkeep/schema" || len(input.FileChanges.Additions) != 2 {
						t.Error("wrong mutation")
					}
					fmt.Fprintf(w, `{"data":{"createCommitOnBranch":{"commit":{"oid":"%s"}}}}`, strings.Repeat("c", 40))
				default:
					t.Errorf("unexpected request %s", route)
					http.Error(w, "missing", 404)
				}
			}))
			defer server.Close()
			r := repairer{api: api{server.Client(), server.URL, "stub"}, repo: "owner/service", bot: "demo[bot]", write: tc.mode != "preview"}
			var out bytes.Buffer
			err := r.run(context.Background(), strings.NewReader(repairInventory+"\n"+`{"checked":1,"incomplete":0}`), &out)
			if (err != nil) != (tc.mode == "race") {
				t.Fatal(err)
			}
			var res repairReport
			if out.Len() > 0 {
				if err := json.Unmarshal(out.Bytes(), &res); err != nil {
					t.Fatal(err)
				}
			}
			if res.Status != tc.want || int(writes.Load()) != tc.writes {
				t.Fatal(res, writes.Load())
			}
			if tc.mode == "preview" && res.Version != "v1.2.0" {
				t.Fatal(res)
			}
		})
	}
}
