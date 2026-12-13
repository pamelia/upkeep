package automation

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func versions(before, after string) blobs { return blobs{[]byte(before), []byte(after)} }
func goPair() map[string]blobs {
	before := "module example.org/service\n\ngo 1.27.4\n\nrequire (\n k8s.io/api v0.36.2\n k8s.io/client-go v0.36.2\n)\n"
	return map[string]blobs{"api/go.mod": versions(before, strings.ReplaceAll(before, "0.36.2", "0.37.4")), "api/go.sum": versions("old", "new")}
}
func TestDependencyScope(t *testing.T) {
	m := `{"scripts":{"test":"run"},"dependencies":{"unit":"1.0.0"}}`
	n := strings.Replace(m, "1.0.0", "1.1.0", 1)
	lock := versions(`{"packages":{"":{"dependencies":{"unit":"1.0.0"}}}}`, `{"packages":{"":{"dependencies":{"unit":"1.1.0"}}}}`)
	helm := "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nspec:\n  chart:\n    spec:\n      chart: sample\n      version: 1.0.0\n"
	newer := strings.Replace(helm, "1.0.0", "1.1.0", 1)
	mod := goPair()["api/go.mod"]
	for _, tc := range []struct {
		name  string
		files map[string]blobs
		ok    bool
	}{
		{"module", goPair(), true},
		{"missing checksums", map[string]blobs{"go.mod": mod}, false},
		{"toolchain", map[string]blobs{"go.mod": versions(string(mod.before), strings.Replace(string(mod.before), "1.27.4", "1.27.5", 1))}, true},
		{"replacement", map[string]blobs{"go.mod": versions(string(mod.before), string(mod.after)+"\nreplace example.org/a => ../local\n")}, false},
		{"lock only", map[string]blobs{"web/package-lock.json": versions(`{"packages":{"":{},"node_modules/a":{"version":"1.0.0"}}}`, `{"packages":{"":{},"node_modules/a":{"version":"1.0.1"}}}`)}, true},
		{"lock changed declared ranges", map[string]blobs{"web/package-lock.json": lock}, false},
		{"unrelated YAML", map[string]blobs{"web.yaml": versions("kind: Role", "kind:   Role")}, false},
		{"npm pair", map[string]blobs{"package-lock.json": lock, "package.json": versions(m, n)}, true},
		{"changed scripts", map[string]blobs{"package-lock.json": lock, "package.json": versions(m, strings.Replace(n, "run", "skip", 1))}, false},
		{"stale lock", map[string]blobs{"package-lock.json": lock, "package.json": versions(m, strings.Replace(n, "1.1.0", "2.0.0", 1))}, false},
		{"missing lock", map[string]blobs{"package.json": versions(m, n)}, false},
		{"unrelated modules", map[string]blobs{"one/go.mod": mod, "two/go.sum": versions("old", "new")}, false},
		{"helm", map[string]blobs{"charts.yaml": versions(helm, newer)}, true},
		{"unrelated chart edit", map[string]blobs{"charts.yaml": versions(helm, newer+"  suspend: true\n")}, false},
		{"workflow", map[string]blobs{".github/workflows/test.yaml": versions(helm, newer)}, false},
		{"encrypted", map[string]blobs{"a.sops.yaml": versions(helm, newer)}, false},
		{"k3s", map[string]blobs{"a.yaml": versions(strings.Replace(helm, "sample", "k3s", 1), strings.Replace(newer, "sample", "k3s", 1))}, false},
		{"fabricated path", map[string]blobs{"a/../go.mod": mod}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := dependencyChange(repo, tc.files)
			if ok != tc.ok || ok && (d.Before == d.After || d.count() != len(tc.files)) {
				t.Fatalf("got %+v %v", d, ok)
			}
		})
	}
}

func ciFixture(t *testing.T) *fixture {
	f := setup(t)
	f.files = goPair()
	f.r.Targets[0].CIDriven = true
	f.revision = base
	return f
}
func TestCIRehearsal(t *testing.T) {
	f := ciFixture(t)
	f.r.EnableMerges = false
	f.r.EnableRecovery = false
	f.conclusion = "failure"
	f.advance(1)
	key := repo + "#1"
	blocked := f.r.LastStatus[key]
	if blocked.Status != "gate: failure" || !blocked.DryRun {
		t.Fatal(blocked)
	}
	f.advance(2)
	if f.r.LastStatus[key] != blocked {
		t.Fatal("repeated failure notice")
	}
	f.conclusion = "success"
	f.advance(1)
	if n := f.r.LastStatus[key]; n.Status != "dry run: eligible" || !n.DryRun || f.writeTokens != 0 || f.writes != 0 || f.r.Active != nil {
		t.Fatalf("unsafe rehearsal: %+v", n)
	}
}
func TestDependencyRestrictions(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"missing CI":     func(f *fixture) { f.missingGate = true },
		"off by default": func(f *fixture) { f.r.Targets[0].CIDriven = false },
		"unsigned":       func(f *fixture) { f.unsigned = true },
		"stale":          func(f *fixture) { f.checkSHA = base },
		"behind":         func(f *fixture) { f.behind = 1 },
		"wrong revision": func(f *fixture) { f.revision = head },
		"missing proof":  func(f *fixture) { f.revision = "" },
		"unhealthy":      func(f *fixture) { f.status = 500 },
		"other file":     func(f *fixture) { f.files["app.go"] = versions("before", "after") },
		"quarantined": func(f *fixture) {
			d, _ := dependencyChange(repo, f.files)
			f.r.Quarantine = []string{d.After}
			if err := f.r.save(); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := ciFixture(t)
			change(f)
			f.advance(1)
			if f.writes != 0 || f.writeTokens != 0 {
				t.Fatal("unexpected write access")
			}
		})
	}
	for _, result := range []string{"failure", "skipped", "cancelled", "timed_out", "neutral", ""} {
		t.Run(result, func(t *testing.T) {
			f := ciFixture(t)
			f.conclusion = result
			f.advance(1)
			if f.writes != 0 || f.writeTokens != 0 {
				t.Fatal("non-success advanced")
			}
		})
	}
}
func TestCIChangesAfterPreflight(t *testing.T) {
	f := ciFixture(t)
	f.failedRecheck = true
	f.advance(1)
	if f.gateReads != 2 || f.writes != 0 || f.r.Active != nil {
		t.Fatal("merged with a failed recheck")
	}
}

func TestDependencyRollout(t *testing.T) {
	f := ciFixture(t)
	f.advance(1)
	if f.merges != 1 || f.r.Active.Diff.Files != 2 {
		t.Fatal("expected a grouped change")
	}
	f.flux = merged
	f.advance(2)
	if !f.r.Active.HealthySince.IsZero() {
		t.Fatal("old build counted as healthy")
	}
	f.revision = merged
	f.advance(31)
	if f.r.Active != nil || f.r.LastStatus[repo+"#1"].Status != "verified" {
		t.Fatal("missing verification")
	}
}
func TestDependencyRecovery(t *testing.T) {
	f := ciFixture(t)
	f.advance(1)
	f.flux, f.revision, f.status = merged, merged, http.StatusServiceUnavailable
	f.advance(16)
	if !f.created {
		t.Fatal("recovery missing")
	}
	f.advance(1)
	if f.merges != 2 || !f.r.Active.Recovery || f.r.Active.Diff.Files != 2 {
		t.Fatal("expected complete revert")
	}
}
func TestNotificationDestination(t *testing.T) {
	for _, endpoint := range []string{"http://example.org", "https://user@example.org", "://"} {
		if sendNotice(context.Background(), endpoint, []byte("{}")) {
			t.Fatal("unexpected notification")
		}
	}
}
