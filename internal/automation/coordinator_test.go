package automation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const repo = "example/service"

var (
	base     = strings.Repeat("1", 40)
	head     = strings.Repeat("2", 40)
	merged   = strings.Repeat("3", 40)
	revert   = strings.Repeat("4", 40)
	restored = strings.Repeat("5", 40)
	oldTree  = strings.Repeat("6", 40)
	newTree  = strings.Repeat("7", 40)
	oldImage = "registry.example.org/web:1.2.3@sha256:" + strings.Repeat("a", 64)
	newImage = "registry.example.org/web:1.2.4@sha256:" + strings.Repeat("b", 64)
)

func manifest(image string) string {
	return "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}\nspec:\n  template:\n    spec:\n      containers:\n        - name: app\n          image: " + image + "\n"
}

func TestClassification(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		want                bool
	}{
		{"patch", manifest(oldImage), manifest(newImage), true},
		{"multiple documents", "kind: ServiceAccount\n---\n" + manifest(oldImage), "kind: ServiceAccount\n---\n" + manifest(newImage), true},
		{"downgrade", manifest(newImage), manifest(oldImage), false},
		{"floating", manifest(oldImage), manifest("registry.example.org/web:1.2.4"), false},
		{"minor", manifest(oldImage), manifest(strings.Replace(newImage, "1.2", "1.3", 1)), false},
		{"extra edit", manifest(oldImage), manifest(newImage) + "# changed", false},
		{"state", manifest(oldImage) + "      volumes: [{persistentVolumeClaim: {claimName: data}}]", manifest(newImage) + "      volumes: [{persistentVolumeClaim: {claimName: data}}]", false},
		{"managed", manifest(oldImage) + "# $imagepolicy", manifest(newImage) + "# $imagepolicy", false},
		{"other registry", manifest(oldImage), manifest("evil/" + newImage), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := classify([]byte(tc.before), []byte(tc.after)); ok != tc.want {
				t.Fatal("unexpected classification")
			}
		})
	}
}

type fixture struct {
	expectProposer                                   bool
	files                                            map[string]blobs
	revision                                         string
	writeTokens                                      int
	missingGate, failedRecheck                       bool
	t                                                *testing.T
	r                                                runner
	tip, flux, image, actor, conclusion, checkSHA    string
	behind, appID, status, merges, writes, gateReads int
	lost, created, branch, badTree, unsigned         bool
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, tip: base, flux: base, image: oldImage, actor: "demo[bot]", conclusion: "success", checkSHA: head, appID: 15368, status: 200}
	client := &http.Client{Transport: f}
	f.r = runner{now: time.Unix(100000, 0).UTC(), dir: t.TempDir(), app: App{api{client, "https://github.test", "jwt"}, "demo"}, verifier: verifier{api{client, "https://kube.test", "cluster"}, client}, config: config{Targets: []Target{{Repository: repo, Branch: "main", Namespace: "gitops", Source: "source", Probes: []Probe{{"https://probe.test/health", 200}}}}}}
	if err := f.r.load(); err != nil {
		t.Fatal(err)
	}
	if err := f.r.save(); err != nil {
		t.Fatal(err)
	}
	f.r.EnableMerges = true
	f.r.EnableRecovery = true
	return f
}
func (f *fixture) tick() error {
	f.t.Helper()
	f.r.now = f.r.now.Add(time.Minute)
	f.r.journal = journal{}
	if err := f.r.load(); err != nil {
		return err
	}
	if err := f.r.tick(context.Background()); err != nil {
		return err
	}
	return f.r.save()
}
func (f *fixture) advance(n int) {
	f.t.Helper()
	for range n {
		if err := f.tick(); err != nil {
			f.t.Fatal(err)
		}
	}
}
func (f *fixture) pr(n int) pull {
	p := pull{Number: n, State: "open", Changed: 1, Mergeable: new(true), MergeableState: "clean"}
	if f.files != nil {
		p.Changed = len(f.files)
	}
	p.Head.Repo.FullName = repo
	p.Base.Repo.FullName = repo
	p.User.Login = f.actor
	p.Base.Ref = "main"
	p.Base.SHA = base
	p.Head.SHA = head
	p.Head.Ref = "mp/upkeep/web"
	if n == 2 {
		p.Head.Ref = "mp/upkeep/revert-" + merged
		p.Head.SHA = revert
		p.Base.SHA = merged
	}
	if f.merges >= n {
		p.State = "closed"
		p.Merged = true
		p.MergeSHA = f.tip
	}
	return p
}

type object = map[string]any

func (f *fixture) RoundTrip(req *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(req.URL.Path, "/repos/"+repo)
	token := req.Header.Get("Authorization")
	var body object
	if req.Body != nil {
		_ = json.NewDecoder(req.Body).Decode(&body)
	}
	if req.Method != "GET" && !strings.HasSuffix(path, "/access_tokens") {
		if token != "Bearer write" {
			f.t.Fatalf("mutation without write token %s", path)
		}
		f.writes++
	}
	respond := func(value any) (*http.Response, error) {
		data, _ := json.Marshal(value)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	}
	if file, ok := strings.CutPrefix(path, "/contents/"); ok && f.files != nil {
		data, found := f.files[file]
		if !found {
			f.t.Fatal("unknown file")
		}
		contents := data.before
		if req.URL.Query().Get("ref") == head {
			contents = data.after
		}
		return respond(object{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString(contents)})
	}
	switch path {
	case "/installation":
		if token != "Bearer jwt" {
			f.t.Fatal("wrong App credentials")
		}
		return respond(object{"id": 42})
	case "/app/installations/42/access_tokens":
		if token != "Bearer jwt" || fmt.Sprint(body["repositories"]) != "[service]" {
			f.t.Fatal("unexpected installation scope")
		}
		permissions := body["permissions"].(object)
		if f.expectProposer && permissions["issues"] != "read" || !f.expectProposer && permissions["issues"] != nil {
			f.t.Fatal("incorrect issue permission for token role")
		}
		if permissions["pull_requests"] != permissions["contents"] || permissions["checks"] != "read" {
			f.t.Fatal("wrong permissions")
		}
		if permissions["contents"] == "write" {
			f.writeTokens++
		}
		return respond(object{"token": permissions["contents"]})
	case "/pulls":
		if req.Method == "POST" {
			if !f.branch || body["head"] != "mp/upkeep/revert-"+merged || body["base"] != "main" {
				f.t.Fatal("invalid recovery PR")
			}
			f.created = true
			return respond(f.pr(2))
		}
		if req.URL.Query().Get("state") == "all" {
			if f.created {
				return respond([]pull{f.pr(2)})
			}
			return respond([]pull{})
		}
		if f.merges != 0 {
			f.t.Fatal("overlapping upgrades")
		}
		return respond([]pull{f.pr(1)})
	case "/pulls/1":
		return respond(f.pr(1))
	case "/pulls/2":
		return respond(f.pr(2))
	case "/contents/app/web.yaml":
		image := oldImage
		if req.URL.Query().Get("ref") == head {
			image = newImage
		}
		return respond(object{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(manifest(image)))})
	case "/commits/" + head + "/check-runs", "/commits/" + revert + "/check-runs":
		f.gateReads++
		if f.missingGate {
			return respond(object{"total_count": 0, "check_runs": []object{}})
		}
		if f.failedRecheck && f.gateReads == 2 {
			f.conclusion = "failure"
		}
		sha := f.checkSHA
		if strings.Contains(path, revert) {
			sha = revert
		}
		return respond(object{"total_count": 1, "check_runs": []object{{"name": "upgrade-gate", "head_sha": sha, "app": object{"id": f.appID}, "status": "completed", "conclusion": f.conclusion}}})
	case "/compare/" + base + "..." + head, "/compare/" + merged + "..." + revert:
		return respond(object{"behind_by": f.behind, "status": "ahead"})
	case "/commits/" + head:
		files := []changedFile{{"app/web.yaml", "modified"}}
		if f.files != nil {
			files = nil
			for path := range f.files {
				files = append(files, changedFile{path, "modified"})
			}
		}
		return respond(object{"files": files, "sha": head, "author": object{"login": "demo[bot]"}, "commit": object{"verification": object{"verified": !f.unsigned}}, "parents": []object{{"sha": base}}})
	case "/git/ref/heads/main":
		return respond(object{"object": object{"sha": f.tip}})
	case "/git/commits/" + base, "/git/commits/" + head, "/git/commits/" + merged, "/git/commits/" + revert, "/git/commits/" + restored:
		id := strings.TrimPrefix(path, "/git/commits/")
		tree, parent := newTree, base
		if id == base || id == revert || id == restored {
			tree, parent = oldTree, merged
		}
		if f.badTree && id == merged {
			tree = oldTree
		}
		return respond(object{"sha": id, "tree": object{"sha": tree}, "parents": []object{{"sha": parent}}})
	case "/pulls/1/merge", "/pulls/2/merge":
		expected, next := head, merged
		if path == "/pulls/2/merge" {
			expected, next = revert, restored
		}
		if f.r.Active == nil || f.r.Active.Head != expected || body["sha"] != expected || body["merge_method"] != "squash" {
			f.t.Fatal("unsafe merge")
		}
		data, err := os.ReadFile(filepath.Join(f.r.dir, "state.json"))
		if err != nil || !strings.Contains(string(data), expected) {
			f.t.Fatal("merge intent not persisted")
		}
		f.merges++
		f.tip = next
		if f.lost {
			return nil, io.ErrUnexpectedEOF
		}
		return respond(object{"sha": next, "merged": true})
	case "/git/matching-refs/heads/mp/upkeep/revert-" + merged:
		return respond([]object{})
	case "/git/commits":
		if body["tree"] != oldTree || fmt.Sprint(body["parents"]) != "["+merged+"]" {
			f.t.Fatal("wrong revert tree")
		}
		return respond(object{"sha": revert})
	case "/git/refs":
		if body["sha"] != revert || body["ref"] != "refs/heads/mp/upkeep/revert-"+merged {
			f.t.Fatal("wrong revert ref")
		}
		f.branch = true
		return respond(object{})
	case "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/gitops/kustomizations":
		if token != "Bearer cluster" {
			f.t.Fatal("wrong API token")
		}
		return respond(object{"items": []object{{"metadata": object{"name": "platform", "generation": 1}, "spec": object{"sourceRef": object{"kind": "GitRepository", "name": "source"}}, "status": object{"lastAppliedRevision": "main@sha1:" + f.flux, "conditions": []object{{"type": "Ready", "status": "True", "observedGeneration": 1}}, "inventory": object{"entries": []object{{"id": "apps_web_apps_Deployment"}}}}}}})
	case "/apis/apps/v1/namespaces/apps/deployments/web":
		return respond(object{"metadata": object{"generation": 2}, "spec": object{"replicas": 1, "template": object{"spec": object{"containers": []object{{"name": "app", "image": f.image}}}}}, "status": object{"observedGeneration": 2, "replicas": 1, "updatedReplicas": 1, "availableReplicas": 1, "readyReplicas": 1}})
	case "/health":
		if token != "" {
			f.t.Fatal("leaked credential to probe")
		}
		res, _ := respond(nil)
		res.StatusCode = f.status
		res.Header = http.Header{"X-Upkeep-Revision": {f.revision}}
		return res, nil
	}
	f.t.Fatalf("unexpected request %s %s", req.Method, path)
	return nil, io.EOF
}

func TestRestrictions(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"dry run":       func(f *fixture) { f.r.EnableMerges = false; f.r.EnableRecovery = false },
		"unsigned":      func(f *fixture) { f.unsigned = true },
		"fork actor":    func(f *fixture) { f.actor = "user" },
		"skipped":       func(f *fixture) { f.conclusion = "skipped" },
		"stale":         func(f *fixture) { f.checkSHA = base },
		"behind":        func(f *fixture) { f.behind = 1 },
		"spoofed check": func(f *fixture) { f.appID = 42 },
		"no probe":      func(f *fixture) { f.r.Targets[0].Probes = nil },
		"bad health":    func(f *fixture) { f.status = 503 },
		"old revision":  func(f *fixture) { f.flux = head },
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			change(f)
			f.advance(1)
			if f.writes != 0 || f.r.Active != nil {
				t.Fatal("unexpected write")
			}
		})
	}
}
func TestInterruptedMerge(t *testing.T) {
	f := setup(t)
	f.lost = true
	if f.tick() == nil || f.merges != 1 {
		t.Fatal("expected lost response")
	}
	f.flux, f.image = merged, newImage
	f.advance(30)
	if f.r.Active == nil || f.merges != 1 {
		t.Fatal("queue released early")
	}
	f.advance(1)
	if f.r.Active != nil || f.merges != 1 {
		t.Fatal("did not confirm rollout")
	}
}
func TestRecovery(t *testing.T) {
	f := setup(t)
	f.advance(1)
	f.flux, f.image, f.status = merged, newImage, 503
	f.advance(16)
	if !f.created || f.merges != 1 {
		t.Fatal("missing recovery PR")
	}
	f.conclusion = "failure"
	f.advance(1)
	if f.merges != 1 {
		t.Fatal("merged a red recovery")
	}
	f.conclusion = "success"
	f.advance(1)
	if !f.r.Active.Recovery || f.merges != 2 {
		t.Fatal("recovery not merged")
	}
	f.flux, f.image, f.status = restored, oldImage, 200
	f.advance(30)
	if f.tick() == nil || !strings.Contains(f.r.Frozen, "recovery verified") || len(f.r.Quarantine) != 1 || f.r.Quarantine[0] != newImage {
		t.Fatal("missing circuit breaker")
	}
	if f.tick() == nil || f.merges != 2 {
		t.Fatal("freeze did not persist")
	}
}
func TestDrift(t *testing.T) {
	for _, drift := range []string{"base", "tree", "telemetry"} {
		t.Run(drift, func(t *testing.T) {
			f := setup(t)
			f.advance(1)
			switch drift {
			case "base":
				f.tip = head
			case "tree":
				f.badTree = true
			case "telemetry":
				f.advance(15)
			}
			if f.tick() == nil || f.r.Frozen == "" || f.writes != 1 {
				t.Fatal("expected freeze without recovery")
			}
		})
	}
}
func TestLockAndJournal(t *testing.T) {
	r := runner{dir: t.TempDir(), config: config{EnableMerges: true}}
	if r.load() == nil {
		t.Fatal("accepted missing journal")
	}
	lock, err := r.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err = r.lock(); err == nil {
		t.Fatal("allowed concurrent runner")
	}
	if err = os.WriteFile(filepath.Join(r.dir, "state.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if r.load() == nil {
		t.Fatal("accepted corrupt journal")
	}
}

func TestMissingTelemetryCannotTriggerRevert(t *testing.T) {
	f := setup(t)
	f.advance(2)
	f.flux, f.image, f.status = merged, newImage, 503
	f.advance(14)
	if f.tick() == nil || f.writes != 1 || f.r.Frozen != "verification signal unavailable" {
		t.Fatal("missing telemetry permitted destructive recovery")
	}
}
