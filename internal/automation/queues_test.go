package automation

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIndependentJournal(t *testing.T) {
	f := setup(t)
	r := &f.r
	r.EnableRecovery = false
	r.IndependentQueues = true
	first := r.Targets[0]
	first.Probes = nil
	first.CIDriven = true
	first.Deliveries = []Delivery{{Directory: "web", Image: "registry.example.org/web", Namespace: "ns", Deployments: map[string]string{"web": "app"}}}
	second := Target{Repository: "example/other", Source: "second", Deliveries: []Delivery{{Image: "registry.example.org/other"}}}
	r.Targets = []Target{first, second}
	r.Active = &promotion{Number: 1, Target: first, Head: head, Started: r.now}
	if err := r.split(); err != nil {
		t.Fatal(err)
	}
	if r.Version != 2 || r.Active != nil || r.Repositories[repo].Active.Number != 1 {
		t.Fatal("lost migration intent")
	}
	r.current = second.Repository
	r.Active = &promotion{Number: 2, Target: second, Head: base}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	restarted := runner{dir: r.dir}
	if restarted.load() == nil {
		t.Fatal("read split journal in shared mode")
	}
	restarted = runner{dir: r.dir, config: r.config, now: r.now}
	if err := restarted.load(); err != nil {
		t.Fatal(err)
	}
	if err := restarted.split(); err != nil {
		t.Fatal(err)
	}
	if restarted.Active != nil || restarted.Repositories[repo].Active.Head != head || restarted.Repositories[second.Repository].Active.Head != base {
		t.Fatal("lost concurrent merge intent")
	}
	restarted.Repositories[repo] = queueState{Frozen: "halt"}
	// The second lane must run even though the first is frozen.
	if err := restarted.reconcileQueues(context.Background()); err == nil || restarted.Repositories[second.Repository].Frozen != "observation deadline exceeded" || restarted.Repositories[repo].Frozen != "halt" {
		t.Fatalf("shared freeze or skipped target: %v", err)
	}
	if err := restarted.reconcileQueues(context.Background()); err != nil {
		t.Fatalf("persisted freeze prevented heartbeat: %v", err)
	}
	restarted.Targets = []Target{first}
	if restarted.split() == nil {
		t.Fatal("removed an active queue")
	}
}

func TestQueueMigrationGuards(t *testing.T) {
	a := Target{Repository: repo, Source: "app", Deliveries: []Delivery{{Image: "registry.example.org/web"}}}
	b := Target{Repository: "example/other", Source: "other", Deliveries: []Delivery{{Image: "registry.example.org/web"}}}
	r := runner{dir: t.TempDir(), config: config{Targets: []Target{a, b}}, journal: journal{Version: 1}}
	if r.split() == nil {
		t.Fatal("shared image")
	}
	r.Targets = []Target{a}
	r.Frozen = "halt"
	if r.split() == nil {
		t.Fatal("migrated frozen queue")
	}
	r.Frozen = ""
	r.Active = &promotion{Target: b}
	if r.split() == nil {
		t.Fatal("discarded unknown repository")
	}
}

func TestMappedRuntime(t *testing.T) {
	f := setup(t)
	target := f.r.Targets[0]
	target.CIDriven = true
	target.Probes = nil
	file := "web/Dockerfile"
	old := "FROM node:24-slim AS build\nRUN npm ci\n"
	next := strings.Replace(old, "24", "26", 1)
	f.files = map[string]blobs{file: {[]byte(old), []byte(next)}}
	check := func(want bool) {
		t.Helper()
		var paths []changedFile
		for name := range f.files {
			paths = append(paths, changedFile{name, "modified"})
		}
		c, ok, err := f.r.app.api.diff(context.Background(), target, f.pr(1), paths)
		if ok != want || err != nil || ok && (c.Files != len(paths) || c.Name != "Dockerfile") {
			t.Fatalf("runtime %+v %v %v", c, ok, err)
		}
	}
	check(false)
	target.Deliveries = []Delivery{{Directory: "other"}}
	check(false)
	target.Deliveries[0].Directory = "web"
	check(true)
	for _, bad := range []string{"FROM node:22-slim AS build", "FROM node:26 AS build", "FROM other/node:26-slim AS build", "FROM node:26-slim AS prod", "FROM python:26-slim AS build", "FROM node:26-slim AS build\nRUN echo extra"} {
		f.files[file] = blobs{[]byte(old), []byte(bad + "\nRUN npm ci\n")}
		check(false)
	}
	f.files[file] = blobs{[]byte(old), []byte(next)}
	pkg := func(major string) string { return "{\"devDependencies\":{\"@types/node\":\"^" + major + ".0.0\"}}" }
	lock := func(major string) []byte {
		return []byte("{\"packages\":{\"\": " + pkg(major) + ",\"node_modules/@types/node\":{\"version\":\"" + major + ".0.0\",\"resolved\":\"https://registry.npmjs.org/node\",\"integrity\":\"sha512-abc\"}}}")
	}
	for _, major := range []string{"25", "26"} {
		f.files["web/package.json"] = blobs{[]byte(pkg("24")), []byte(pkg(major))}
		check(false)
		f.files["web/package-lock.json"] = blobs{lock("24"), lock(major)}
		check(major == "26")
	}
	b := f.files["web/package-lock.json"]
	b.after = []byte(strings.Replace(string(b.after), "registry.npmjs.org", "other.example.org", 1))
	f.files["web/package-lock.json"] = b
	check(false)
}

func TestMappedTargetSkipsUnrelatedManifestBeforeFetch(t *testing.T) {
	target := Target{CIDriven: true, Deliveries: []Delivery{{Directory: "web"}}}
	for _, jobs := range [][]CronJobTarget{nil, {{Manifest: "jobs/backup.yaml"}}} {
		target.CronJobs = jobs
		// No API client is configured. Reading the provider bundle would fail.
		_, ok, err := (api{}).diff(context.Background(), target, pull{Changed: 1}, []changedFile{{"kubernetes/management/providers/core-v1.15.0.yaml", "modified"}})
		if ok || err != nil {
			t.Fatalf("want manual review, got eligible=%v err=%v", ok, err)
		}
	}
}

func TestProposalOnlyTarget(t *testing.T) {
	f := setup(t)
	r := &f.r
	r.EnableRecovery = false
	r.IndependentQueues = true
	platform := Target{Repository: "example/platform", Branch: "main", Namespace: "gitops", Source: "platform", ProposalsOnly: true}
	app := r.Targets[0]
	app.Probes = nil
	app.CIDriven = true
	app.CronJobs = []CronJobTarget{lifecycle}
	r.Targets = []Target{platform, app}
	// The fixture rejects requests for any repository other than the app.
	// An unrelated manifest must stay in review in the mapped queue.
	if err := r.reconcileQueues(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.Targets) != 2 || r.Targets[0].Repository != platform.Repository || f.writes != 0 {
		t.Fatal("changed the scheduler list or promoted an unmapped change")
	}
	r.Repositories[repo] = queueState{Active: &promotion{Target: app}}
	if err := r.reconcileQueues(context.Background()); err == nil || r.Repositories[repo].Frozen != "observation deadline exceeded" {
		t.Fatalf("mapped queue did not run: %v", err)
	}
}

func TestProposalOnlyJournal(t *testing.T) {
	platform := Target{Repository: repo, ProposalsOnly: true}
	r := runner{dir: t.TempDir(), config: config{IndependentQueues: true, Targets: []Target{platform}}, journal: journal{Version: 1}}
	active := &promotion{Target: Target{Repository: repo}}
	r.Active = active
	if r.split() == nil || r.Active != active {
		t.Fatal("abandoned shared rollout")
	}
	r.Active = nil
	if err := r.reconcileQueues(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.journal = journal{}
	if err := r.load(); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileQueues(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, q := range []queueState{{Active: active}, {Frozen: "halt"}} {
		r.Repositories[repo] = q
		if r.split() == nil || r.Repositories[repo] != q {
			t.Fatal("abandoned active or frozen queue")
		}
	}
	r.Repositories[repo] = queueState{}
	r.Targets[0].ProposalsOnly = false
	if r.split() == nil {
		t.Fatal("silently accepted missing delivery")
	}
}

func TestProposalOnlyRestrictions(t *testing.T) {
	if err := (Target{ProposalsOnly: true}).validateDelivery(false); err != nil {
		t.Fatal(err)
	}
	for _, target := range []Target{
		{CIDriven: true}, {CronJobs: []CronJobTarget{lifecycle}}, {Deliveries: []Delivery{{}}},
		{Probes: []Probe{{}}}, {OnlyPR: 1}, {ObserveOnly: true},
	} {
		target.ProposalsOnly = true
		if target.validateDelivery(false) == nil {
			t.Fatalf("accepted conflicting promotion settings: %+v", target)
		}
	}
}

func TestProposalOnlyConfig(t *testing.T) {
	const platform = `{"repository":"example/platform","branch":"main","namespace":"gitops","source":"platform","proposalsOnly":true}`
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	for data, want := range map[string]string{
		`{"targets":[` + platform + `]}`: "require independent queues",
		`{"independentQueues":true,"targets":[` + platform + `,{"repository":"Example/Platform","branch":"main","namespace":"gitops","source":"other"}]}`: "duplicate target",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := (App{}).Reconcile(context.Background(), path, dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q, got %v", want, err)
		}
	}
}
