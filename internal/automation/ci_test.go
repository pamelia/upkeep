package automation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHubTargets(t *testing.T) {
	const baseConfig = "targets:\n  - repository: example/service\n    branch: main\n    mode: propose\n    ecosystems: [cargo, bun]\n"
	cfg, err := ReadGitHubTargets(strings.NewReader(baseConfig))
	if err != nil || len(cfg) != 1 || cfg[0].Propose || cfg[0].Merge.Enabled || cfg[0].Merge.RequiredChecks[0] != "upgrade-gate" {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
	for _, extra := range []string{"merge: {enabled: true}", "enableMerge: true", "repairMode: propose", "batchMode: typo", "schedule: '* * * * *'", "branch: other", "\n---\ntargets: []", "\n  - {repository: EXAMPLE/service, branch: main, mode: ci, ecosystems: [npm]}"} {
		if _, err := ReadGitHubTargets(strings.NewReader(baseConfig + "    " + extra)); err == nil {
			t.Errorf("accepted %q", extra)
		}
	}
	for _, bad := range []string{"gitops", "ci-only", ""} {
		if _, err = ReadGitHubTargets(strings.NewReader(strings.Replace(baseConfig, "propose", bad, 1))); err == nil {
			t.Errorf("accepted mode %s", bad)
		}
	}
}

type ciTransport struct {
	*fixture
	scenario    string
	target      GitHubTarget
	tokenScopes []object
	tipReads    int
	baseChecks  int
}

func (f *ciTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	respond := func(value any) (*http.Response, error) {
		data, _ := json.Marshal(value)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	}
	switch strings.TrimPrefix(req.URL.Path, "/repos/"+repo) {
	case "":
		return respond(object{"default_branch": "main"})
	case "/app/installations/42/access_tokens":
		var b object
		if err := json.NewDecoder(req.Body).Decode(&b); err != nil {
			f.t.Fatal(err)
		}
		scope := b["permissions"].(object)
		f.tokenScopes = append(f.tokenScopes, scope)
		if scope["vulnerability_alerts"] == "read" {
			if len(scope) != 1 {
				f.t.Fatal("shared alerts token")
			}
			return respond(object{"token": "alerts"})
		}
		return respond(object{"token": scope["contents"]})
	case "/git/ref/heads/main":
		f.tipReads++
		if f.scenario == "base moved" && f.tipReads > 1 {
			return respond(object{"object": object{"sha": merged}})
		}
	case "/dependabot/alerts":
		if req.Header.Get("Authorization") != "Bearer alerts" {
			f.t.Fatal("wrong alerts token")
		}
		pkg := object{"name": "demo", "ecosystem": "npm"}
		makeAlert := func(severity string) object {
			return object{"state": "open", "dependency": object{"relationship": "direct", "manifest_path": "package-lock.json", "package": pkg},
				"security_vulnerability": object{"package": pkg, "severity": severity, "first_patched_version": object{"identifier": "1.0.2"}}}
		}
		return respond([]object{makeAlert("high"), makeAlert("medium")})
	case "/pulls":
		if req.URL.Query().Get("state") == "all" && f.target.SplitFailedBatches {
			p := f.pr(1)
			p.State = "closed"
			return respond([]pull{p})
		}
	case "/commits/" + head:
		msg := "chore(deps): update dependencies\n\nDependency policy " + f.target.PolicyID()
		if f.target.SplitFailedBatches {
			msg += "\nBatch " + strings.Repeat("a", 64)
		}
		filename := "Cargo.lock"
		if f.scenario == "source" {
			filename = "src/main.rs"
		}
		if f.scenario == "unsigned policy" {
			msg = "chore(deps): update dependencies"
		}
		if f.scenario == "workflow" {
			filename = ".github/workflows/check.yml"
		}
		return respond(object{"files": []changedFile{{filename, "modified"}}, "sha": head, "author": object{"login": "demo[bot]"}, "commit": object{"message": msg, "verification": object{"verified": !f.unsigned}}, "parents": []object{{"sha": base}}})
	case "/commits/" + head + "/status":
		state := "success"
		if f.scenario == "status failed" {
			state = "failure"
		}
		return respond(object{"sha": head, "state": state, "total_count": 1, "statuses": []object{{"state": state}}})
	case "/commits/" + base + "/check-runs":
		f.baseChecks++
		conclusion := "success"
		if f.scenario == "failed deployment" || f.scenario == "deployment changed" && f.baseChecks == 2 {
			conclusion = "failure"
		}
		return respond(object{"total_count": 1, "check_runs": []object{{"head_sha": base, "app": object{"id": 15368}, "name": "verify", "status": "completed", "conclusion": conclusion}}})
	case "/commits/" + head + "/check-runs":
		if f.scenario == "duplicate" || f.scenario == "extra pending" || f.scenario == "truncated" {
			run := object{"name": "upgrade-gate", "head_sha": head, "app": object{"id": 15368}, "status": "completed", "conclusion": "success"}
			other := run
			if f.scenario == "extra pending" {
				other = object{"name": "integration", "head_sha": head, "status": "in_progress"}
			}
			n := 2
			if f.scenario == "truncated" {
				n++
			}
			return respond(object{"total_count": n, "check_runs": []object{run, other}})
		}
	case "/pulls/1/merge":
		var b object
		if err := json.NewDecoder(req.Body).Decode(&b); err != nil || b["sha"] != head || b["merge_method"] != "squash" || req.Header.Get("Authorization") != "Bearer write" {
			f.t.Fatal("unsafe merge")
		}
		f.merges++
		return respond(object{"merged": true, "sha": merged})
	}
	return f.fixture.RoundTrip(req)
}

func TestGitHubJob(t *testing.T) {
	for _, scenario := range []string{"green", "deployed", "failed deployment", "deployment changed", "workflow", "preview", "propose", "unsigned", "unsigned policy", "stale", "fork", "failing", "missing", "wrong SHA", "untrusted", "rerun", "source", "base moved", "status failed", "duplicate", "extra pending", "truncated", "selected only"} {
		t.Run(scenario, func(t *testing.T) {
			target := GitHubTarget{Repository: repo, Branch: "main", Mode: "ci", Propose: true, Ecosystems: []string{"cargo"}}
			target.Merge.Enabled = true
			f := &ciTransport{fixture: setup(t), scenario: scenario}
			f.r.app.client.Transport = f
			switch scenario {
			case "deployed", "failed deployment", "deployment changed":
				target.Merge.VerificationChecks = []string{"verify"}
			case "preview":
				target.Propose = false
				target.Merge.Enabled = false
			case "propose":
				target.Mode = "propose"
				target.Merge.Enabled = false
			case "workflow":
				target.Ecosystems = []string{"github-actions"}
			case "unsigned":
				f.unsigned = true
			case "stale":
				f.tip = merged
			case "fork":
				f.actor = "stranger"
			case "failing":
				f.conclusion = "failure"
			case "missing":
				f.missingGate = true
			case "wrong SHA":
				f.checkSHA = merged
			case "untrusted":
				f.appID = 1
			case "rerun":
				f.failedRecheck = true
			case "selected only":
				target.Merge.RequireAllChecks = new(false)
				f.scenario = "extra pending"
			}
			if err := target.Validate(); err != nil {
				t.Fatal(err)
			}
			f.target = target
			dir := t.TempDir()
			if err := f.r.app.PrepareGitHub(context.Background(), target, dir); err != nil {
				t.Fatal(err)
			}
			if (f.merges == 1) != (scenario == "green" || scenario == "deployed" || scenario == "workflow" || scenario == "selected only") {
				t.Fatalf("merges=%d", f.merges)
			}
			for _, scope := range f.tokenScopes {
				if (scope["workflows"] == "write") != (scenario == "workflow" && scope["contents"] == "write") {
					t.Fatalf("workflow scope: %v", scope)
				}
				if scenario == "preview" && scope["contents"] != "read" {
					t.Fatal("preview has write token")
				}
			}
			data, err := os.ReadFile(filepath.Join(dir, "target.json"))
			var got GitHubTarget
			if err != nil || json.Unmarshal(data, &got) != nil || got.PolicyID() != target.PolicyID() {
				t.Fatal("worker policy mismatch")
			}
			if err := f.r.app.PrepareGitHub(context.Background(), target, dir); err == nil {
				t.Fatal("reused token directory")
			}
		})
	}
}

func TestFailedBatchHistory(t *testing.T) {
	target := GitHubTarget{Repository: repo, Branch: "main", Mode: "ci", Propose: true, Ecosystems: []string{"cargo"}, SplitFailedBatches: true}
	target.Merge.Enabled = true
	if target.Validate() == nil {
		t.Fatal("individual split accepted")
	}
	target.BatchMode = "all"
	if err := target.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"failure", "pending", "rerun", "other app", "unsigned", "stale", "wrong SHA", "truncated", "duplicate", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			f := &ciTransport{fixture: setup(t), scenario: scenario, target: target}
			f.r.app.client.Transport = f
			f.conclusion = "failure"
			switch scenario {
			case "pending":
				f.conclusion = "cancelled"
			case "rerun":
				f.conclusion = "success"
			case "other app":
				f.appID = 1
			case "unsigned":
				f.unsigned = true
			case "stale":
				f.tip = merged
			case "wrong SHA":
				f.checkSHA = merged
			case "missing":
				f.missingGate = true
			}
			ctx := context.Background()
			auth, err := f.r.app.installation(ctx, repo, false)
			if err != nil {
				t.Fatal(err)
			}
			batches, err := auth.failedBatches(ctx, target, "demo[bot]")
			if err != nil || (batches[strings.Repeat("a", 64)] == base) != (scenario == "failure") {
				t.Fatalf("evidence %v %v", batches, err)
			}
		})
	}
}

func TestSecurityPolicy(t *testing.T) {
	target := GitHubTarget{Repository: repo, Branch: "main", Mode: "propose", Ecosystems: []string{"npm"}}
	if err := target.Validate(); err != nil {
		t.Fatal(err)
	}
	id := target.PolicyID()
	for _, s := range []SecurityPolicy{{MinimumAgeHours: -1}, {NPMKeys: []string{"bad"}}, {DenyPackages: []string{""}}} {
		target.Security = &s
		if target.Validate() == nil {
			t.Fatal("invalid security policy")
		}
	}
	target.Security = &SecurityPolicy{ExpediteAlerts: true, MinimumAgeHours: 24}
	if target.PolicyID() == id {
		t.Fatal("changed policy shares fingerprint")
	}
	f := &ciTransport{fixture: setup(t), target: target}
	f.r.app.client.Transport = f
	dir := t.TempDir()
	if err := f.r.app.PrepareGitHub(context.Background(), target, dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "fixes.json"))
	var fixes []advisoryFix
	if err != nil || json.Unmarshal(data, &fixes) != nil || len(fixes) != 1 || fixes[0] != (advisoryFix{"npm", "demo", "package-lock.json", "1.0.2"}) {
		t.Fatalf("invalid alert selection: %s %v", data, err)
	}
	token, _ := os.ReadFile(filepath.Join(dir, "token"))
	if string(token) != "read" {
		t.Fatal("alert token passed to worker")
	}
}

// A failed worker start may leave the prepare unit's private runtime directory
// intact. Its next invocation needs to account for every optional policy file.
func TestSystemdPrepareRetry(t *testing.T) {
	target := GitHubTarget{Repository: repo, Branch: "main", Mode: "ci", Propose: true, Ecosystems: []string{"cargo", "npm"},
		BatchMode: "all", SplitFailedBatches: true, Security: &SecurityPolicy{ExpediteAlerts: true}}
	target.Merge.Enabled = true
	if err := target.Validate(); err != nil {
		t.Fatal(err)
	}
	f := &ciTransport{fixture: setup(t), target: target}
	f.r.app.client.Transport = f
	f.conclusion = "failure"
	dir := t.TempDir()
	prepare := func() {
		t.Helper()
		if err := f.r.app.PrepareGitHub(t.Context(), target, dir); err != nil {
			t.Fatal(err)
		}
	}
	prepare()
	for _, file := range []string{"failed.json", "fixes.json"} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || len(data) <= 2 || !json.Valid(data) {
			t.Fatalf("missing evidence in %s", file)
		}
	}
	unit, err := os.ReadFile("../../examples/github/systemd/upkeep-prepare.service")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(unit), "\n") {
		args, ok := strings.CutPrefix(line, "ExecStartPre=/usr/bin/rm -f ")
		if !ok {
			continue
		}
		for _, arg := range strings.Fields(args) {
			file, ok := strings.CutPrefix(arg, "/run/upkeep/")
			if !ok || !filepath.IsLocal(file) || filepath.Base(file) != file {
				t.Fatalf("unexpected runtime path %q", arg)
			}
			if err := os.Remove(filepath.Join(dir, file)); err != nil {
				t.Fatal(err)
			}
		}
	}
	prepare()
}
