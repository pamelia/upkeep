package automation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }
func response(v any) (*http.Response, error) {
	b, _ := json.Marshal(v)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
}
func content(s string) (*http.Response, error) {
	return response(object{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(s))})
}

func TestRepairChain(t *testing.T) {
	for _, test := range []string{"current", "stale", "refreshed", "unsigned", "bad parent", "changed base", "changed head", "extra path", "wrong subject"} {
		t.Run(test, func(t *testing.T) {
			f := setup(t)
			target := f.r.Targets[0]
			target.CIDriven = true
			p := f.pr(1)
			p.Changed = 2
			p.Labels = []struct{ Name string }{{repairLabel}}
			if test != "current" && test != "stale" {
				p.Head.SHA = restored
			}
			files := []changedFile{{"go.mod", "modified"}, {"go.sum", "modified"}}
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				path := strings.TrimPrefix(req.URL.Path, "/repos/"+repo)
				switch path {
				case "/pulls/1/files":
					return response(files)
				case "/commits/" + restored:
					parent := base
					if test == "bad parent" {
						parent = revert
					}
					return response(object{"sha": restored, "parents": []object{{"sha": head}, {"sha": parent}}})
				case "/commits/" + head, "/commits/" + merged:
					rev, parent, subject := head, merged, repairSubject
					changed := files
					if test == "wrong subject" {
						subject = "fix: unknown"
					}
					if path == "/commits/"+merged {
						rev, parent, subject = merged, revert, "chore(deps): update library"
						if test == "current" {
							parent = base
						}
						if test == "extra path" {
							changed = append(changed, changedFile{"main.go", "modified"})
						}
					}
					return response(object{"sha": rev, "parents": []object{{"sha": parent}}, "author": object{"login": f.actor}, "files": changed, "commit": object{"message": subject, "verification": object{"verified": test != "unsigned" || rev != merged}}})
				case "/contents/go.mod", "/contents/go.sum":
					rev := req.URL.Query().Get("ref")
					if test == "changed base" && rev == base || test == "changed head" && rev == restored {
						return content("different")
					}
					return content("expected")
				}
				t.Fatal(path)
				return nil, nil
			})}
			a := api{client, "https://github.test", "read"}
			got, err := a.lineage(context.Background(), target, p, test == "stale")
			want := test == "current" || test == "stale" || test == "refreshed"
			if err != nil || (len(got) == 2) != want {
				t.Fatal(got, err)
			}
		})
	}
}

func TestDelivery(t *testing.T) {
	for _, scenario := range []string{"flux", "pin", "unexpected diff", "wrong digest", "missing receipt", "wrong workflow", "failed build", "api unavailable", "dry pin", "changed squash"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			r := &f.r
			r.EnableRecovery = false
			d := Delivery{Directory: "web", Workflow: "build.yaml", Image: "example.org/web", Manifests: []string{"web.yaml"}, Namespace: "apps", Deployments: map[string]string{"web": "app"}, Automation: "images", Policy: "web"}
			old, tag := d.Image+":100-0000000", "200-"+merged[:7]
			next := d.Image + ":" + tag
			digest := "sha256:" + strings.Repeat("c", 64)
			id := d.Image + "@" + digest
			pin := scenario == "pin" || scenario == "api unavailable" || scenario == "dry pin" || scenario == "changed squash"
			if pin {
				d.Automation, d.Policy, d.APIService = "", "", "v1.example.org"
				old, next = d.Image+"@sha256:"+strings.Repeat("a", 64), id
			}
			target := r.Targets[0]
			target.CIDriven, target.Deliveries, target.Probes = true, []Delivery{d}, nil
			if err := target.validateDelivery(false); err != nil || target.validateDelivery(true) == nil {
				t.Fatal("delivery validation")
			}
			r.Targets[0] = target
			x := &promotion{Target: target, Base: base, Head: head, Tree: newTree, Merged: merged, Started: r.now, Number: 1, PreviousImage: old, Diff: change{Name: "npm", Directory: "web", Files: 1}}
			r.Active = x
			f.tip, f.flux = restored, restored
			if pin {
				x.PinPR = 2
				x.PinIntent = true
				x.PinTree = oldTree
				x.PinHead = revert
				f.merges = 2
			}
			if scenario == "changed squash" {
				x.PinTree = newTree
			}
			if scenario == "dry pin" {
				r.EnableMerges = false
				f.tip = merged
				x.PinIntent = false
				x.PinPR = 0
			}
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				path := strings.TrimPrefix(req.URL.Path, "/repos/"+repo)
				switch path {
				case "/actions/workflows/build.yaml/runs":
					workflow, result := ".github/workflows/build.yaml", "success"
					if scenario == "wrong workflow" {
						workflow = "other"
					}
					if scenario == "failed build" {
						result = "failure"
					}
					return response(object{"total_count": 1, "workflow_runs": []object{{"id": 1, "head_sha": merged, "head_branch": "main", "event": "push", "path": workflow, "status": "completed", "conclusion": result}}})
				case "/actions/runs/1/artifacts":
					name := "upkeep-image-" + strings.TrimPrefix(digest, "sha256:")
					if scenario == "missing receipt" {
						name = "other"
					}
					return response(object{"total_count": 1, "artifacts": []object{{"name": name}}})
				case "/apis/image.toolkit.fluxcd.io/v1/namespaces/gitops/imageupdateautomations/images":
					return response(object{"metadata": object{"generation": 1}, "spec": object{"sourceRef": object{"kind": "GitRepository", "name": "source"}}, "status": object{"observedGeneration": 1, "lastPushCommit": restored, "observedPolicies": object{"web": object{"name": d.Image, "tag": tag}}, "conditions": []object{{"type": "Ready", "status": "True"}}}})
				case "/commits/" + restored:
					return response(object{"sha": restored, "parents": []object{{"sha": merged}}, "files": []changedFile{{"web.yaml", "modified"}}})
				case "/contents/web.yaml":
					if req.URL.Query().Get("ref") == merged {
						return content(manifest(old))
					}
					if scenario == "unexpected diff" {
						return content(manifest(next) + "extra: field")
					}
					return content(manifest(next))
				case "/apis/apps/v1/namespaces/apps/deployments/web":
					return response(object{"metadata": object{"generation": 1}, "spec": object{"replicas": 1, "template": object{"spec": object{"containers": []object{{"name": "app", "image": next, "readinessProbe": object{}}}}}}, "status": object{"observedGeneration": 1, "replicas": 1, "updatedReplicas": 1, "availableReplicas": 1, "readyReplicas": 1}})
				case "/api/v1/namespaces/apps/pods":
					if req.URL.Query().Get("labelSelector") != "app=web" {
						t.Fatal("selector")
					}
					running := id
					if scenario == "wrong digest" {
						running = old
					}
					return response(object{"items": []object{{"spec": object{"containers": []object{{"name": "app", "image": next}}}, "status": object{"phase": "Running", "conditions": []object{{"type": "Ready", "status": "True"}}, "containerStatuses": []object{{"name": "app", "imageID": running, "ready": true}}}}}})
				case "/apis/apiregistration.k8s.io/v1/apiservices/v1.example.org":
					available := "True"
					if scenario == "api unavailable" {
						available = "False"
					}
					return response(object{"status": object{"conditions": []object{{"type": "Available", "status": available}}}})
				}
				return f.RoundTrip(req)
			})}
			r.app.client, r.cluster.client = client, client
			if err := r.save(); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 32; i++ {
				if err := f.tick(); err != nil {
					if r.Frozen == "" {
						t.Fatal(err)
					}
					break
				}
				if i < 31 && r.Active == nil {
					t.Fatal("observation ended early")
				}
			}
			switch scenario {
			case "flux", "pin":
				if r.Active != nil || r.Frozen != "" {
					t.Fatal("promotion not verified", r.Frozen)
				}
			case "dry pin":
				if r.Active == nil || f.writeTokens != 0 || !r.Active.HealthySince.Equal(time.Time{}) {
					t.Fatal("dry run wrote or advanced")
				}
			default:
				if r.Frozen == "" {
					t.Fatal("expected queue freeze")
				}
			}
		})
	}
}

func TestStagedRollout(t *testing.T) {
	for _, only := range []int{0, 2} {
		f := setup(t)
		f.r.Targets[0].OnlyPR = only
		f.r.Targets[0].ObserveOnly = only == 0
		if err := f.tick(); err != nil || f.writeTokens != 0 {
			t.Fatal("staging restriction failed", err)
		}
	}
}

func TestDigestPRGate(t *testing.T) {
	for _, scenario := range []string{"pass", "gate failure", "unsigned", "missing gate"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			r := &f.r
			r.EnableRecovery = false
			f.tip = merged
			d := Delivery{Directory: "web", Workflow: "build.yaml", Image: "example.org/web", Manifests: []string{"web.yaml"}, Namespace: "apps", Deployments: map[string]string{"web": "app"}}
			old, next := d.Image+"@sha256:"+strings.Repeat("a", 64), d.Image+"@sha256:"+strings.Repeat("b", 64)
			x := &promotion{Target: r.Targets[0], Base: base, Head: head, Tree: newTree, Merged: merged, Started: r.now, Number: 1, PreviousImage: old, Image: next}
			r.Active = x
			branch := "mp/upkeep-deploy/" + merged
			f.missingGate = scenario == "missing gate"
			if scenario == "gate failure" {
				f.conclusion = "failure"
			}
			var title string
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				path := strings.TrimPrefix(req.URL.Path, "/repos/"+repo)
				data := object{}
				if req.Method == "POST" && (path == "/pulls" || path == "/git/refs" || path == "/graphql") || req.Method == "PUT" {
					if req.Header.Get("Authorization") != "Bearer write" {
						t.Fatal("missing write credentials")
					}
					if err := json.NewDecoder(req.Body).Decode(&data); err != nil {
						t.Fatal(err)
					}
				}
				switch req.Method + " " + path {
				case "GET /git/matching-refs/heads/" + branch:
					return response([]object{})
				case "POST /git/refs":
					if data["ref"] != "refs/heads/"+branch || data["sha"] != merged {
						t.Fatal(data)
					}
					return response(object{})
				case "POST /graphql":
					input := data["variables"].(object)["input"].(object)
					file := input["fileChanges"].(object)["additions"].([]any)[0].(object)
					if input["expectedHeadOid"] != merged || file["path"] != "web.yaml" || file["contents"] != base64.StdEncoding.EncodeToString([]byte(manifest(next))) {
						t.Fatal(input)
					}
					return response(object{"data": object{"createCommitOnBranch": object{"commit": object{"oid": revert}}}})
				case "GET /contents/web.yaml":
					if req.URL.Query().Get("ref") == merged {
						return content(manifest(old))
					}
					return content(manifest(next))
				case "GET /commits/" + revert:
					return response(object{"sha": revert, "parents": []object{{"sha": merged}}, "author": object{"login": f.actor}, "commit": object{"verification": object{"verified": scenario != "unsigned"}}, "files": []changedFile{{"web.yaml", "modified"}}})
				case "POST /pulls":
					if data["base"] != "main" || data["head"] != branch {
						t.Fatal(data)
					}
					title = data["title"].(string)
					return response(f.pr(2))
				case "GET /pulls/2":
					p := f.pr(2)
					p.Head.Ref, p.Title = branch, title
					return response(p)
				case "PUT /pulls/2/merge":
					if data["sha"] != revert || data["merge_method"] != "squash" || !x.PinIntent || x.PinTree != oldTree {
						t.Fatal("unguarded merge")
					}
					f.merges++
					return response(object{"merged": true, "sha": restored})
				}
				return f.RoundTrip(req)
			})}
			r.app.client = client
			a := api{client, "https://github.test", "read"}
			if err := r.pin(context.Background(), a, x, d); err != nil || x.PinPR != 2 || x.PinIntent {
				t.Fatal("pin creation", err)
			}
			err := r.pin(context.Background(), a, x, d)
			if (f.merges == 1) != (scenario == "pass") || (err != nil) != (scenario == "gate failure" || scenario == "unsigned") {
				t.Fatal(f.merges, err)
			}
		})
	}
}

// A pull's base SHA can still be its original fork point after main advances.
// The gate, repair proof and deployment preflight must agree on the live ref.
func TestOriginalPullBase(t *testing.T) {
	for _, mode := range []string{"normal", "dry repair", "live repair", "changed modules", "advanced again"} {
		t.Run(mode, func(t *testing.T) {
			f := ciFixture(t)
			f.r.EnableMerges = mode != "dry repair"
			f.r.EnableRecovery = false
			f.tip, f.flux, f.revision = merged, merged, merged
			p := f.pr(1)
			if mode != "normal" {
				p.Labels = []struct{ Name string }{{repairLabel}}
			}
			var files []changedFile
			for name := range f.files {
				files = append(files, changedFile{name, "modified"})
			}
			updates := 0
			transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				path := strings.TrimPrefix(req.URL.Path, "/repos/"+repo)
				switch path {
				case "/pulls/1":
					return response(p)
				case "/compare/" + merged + "..." + head:
					return response(object{"status": "diverged", "behind_by": 2})
				case "/pulls/1/files":
					return response(files)
				case "/commits/" + head, "/commits/" + revert:
					rev, parent, subject := head, revert, repairSubject
					if path == "/commits/"+revert {
						rev, parent, subject = revert, base, "chore(deps): update library"
					}
					return response(object{"sha": rev, "parents": []object{{"sha": parent}}, "author": object{"login": f.actor}, "files": files, "commit": object{"message": subject, "verification": object{"verified": true}}})
				case "/pulls/1/update-branch":
					var body map[string]string
					if req.Method != "PUT" || req.Header.Get("Authorization") != "Bearer write" || json.NewDecoder(req.Body).Decode(&body) != nil || body["expected_head_sha"] != head {
						t.Fatal("unsafe refresh")
					}
					updates++
					return response(object{})
				case "/git/ref/heads/main":
					if mode == "advanced again" && req.Header.Get("Authorization") == "Bearer write" {
						return response(object{"object": object{"sha": restored}})
					}
				}
				if strings.HasPrefix(path, "/contents/") && mode == "changed modules" && req.URL.Query().Get("ref") == merged {
					return content("changed upstream")
				}
				return f.RoundTrip(req)
			})
			f.r.app.client = &http.Client{Transport: transport}
			if err := f.tick(); err != nil {
				t.Fatal(err)
			}
			if (updates == 1) != (mode == "live repair") || f.merges != 0 || f.r.Active != nil {
				t.Fatal("unexpected writes", updates, f.merges)
			}
			status := f.r.LastStatus[repo+"#1"].Status
			if mode == "dry repair" && (status != "dry run: refresh repair and rerun CI" || f.writeTokens != 0) || mode == "normal" && status != "rebase required" {
				t.Fatal(status)
			}
		})
	}
}
