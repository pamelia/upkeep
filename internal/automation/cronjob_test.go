package automation

import (
	"net/http"
	"strings"
	"testing"
)

var lifecycle = CronJobTarget{Manifest: "k8s/lifecycle.yaml", Namespace: "apps", Name: "backup", Container: "lifecycle", Image: "amazon/aws-cli"}

const cronManifest = `apiVersion: batch/v1
kind: CronJob
metadata: {name: backup, namespace: apps}
spec:
  schedule: "47 3 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: lifecycle
              image: amazon/aws-cli:2.44.0
              command: ["/bin/sh", "-ec", "run"]
`

func TestCronJobScope(t *testing.T) {
	next := strings.Replace(cronManifest, "2.44.0", "2.44.2", 1)
	for _, version := range []string{"2.44.2", "2.45.0", "2.44.0", "2.43.9", "3.0.0", "2.44.3-rc1", "2.44.2+build", "latest", "2.44.02", "2.45", "2.44.2@sha256:abc"} {
		_, ok := lifecycle.classify([]byte(cronManifest), []byte(strings.Replace(cronManifest, "2.44.0", version, 1)))
		if ok != (version == "2.44.2" || version == "2.45.0") {
			t.Errorf("version %s: %v", version, ok)
		}
	}
	for _, s := range []string{next + "#extra\n", strings.Replace(next, "run", "edit", 1), strings.Replace(next, "47 3", "47 4", 1), strings.Replace(next, "amazon/", "other/", 1)} {
		if _, ok := lifecycle.classify([]byte(cronManifest), []byte(s)); ok {
			t.Errorf("accepted extra change: %s", s)
		}
	}
	for _, s := range []string{
		cronManifest + "---\nkind: Service\n", cronManifest + "# amazon/aws-cli:2.44.0\n", cronManifest + "# $imagepolicy\n",
		strings.Replace(cronManifest, "image: ", "image: &ref ", 1),
		strings.Replace(cronManifest, "apps", "elsewhere", 1), strings.Replace(cronManifest, "backup", "other", 1),
		strings.Replace(cronManifest, "lifecycle", "other", 1), strings.Replace(cronManifest, "batch/v1", "apps/v1", 1),
		strings.Replace(cronManifest, "schedule:", "suspend: true\n  schedule:", 1),
	} {
		if _, ok := lifecycle.classify([]byte(s), []byte(strings.Replace(s, "2.44.0", "2.44.2", 1))); ok {
			t.Errorf("accepted ambiguous or unmapped input: %s", s)
		}
	}
}

func TestCronJobIgnoresTagInComment(t *testing.T) {
	before := strings.Replace(cronManifest, "amazon/aws-cli:2.44.0", `"amazon\x2faws-cli:2.44.0" # amazon/aws-cli:2.44.0`, 1)
	after := strings.Replace(before, "amazon/aws-cli:2.44.0", "amazon/aws-cli:2.44.2", 1)
	if _, ok := lifecycle.classify([]byte(before), []byte(after)); ok {
		t.Fatal("accepted a comment-only change")
	}
}

func TestCronJobPromotion(t *testing.T) {
	for _, test := range []string{"healthy", "stale Flux", "wrong owner", "suspended", "active", "failed run", "image drift", "unmapped", "extra file", "failed gate", "stale PR", "failed rollout", "branch advanced"} {
		t.Run(test, func(t *testing.T) {
			f := setup(t)
			f.r.EnableRecovery = false
			target := &f.r.Targets[0]
			target.Probes = nil
			target.CIDriven = true
			target.CronJobs = []CronJobTarget{lifecycle}
			if target.validateDelivery(false) != nil || target.validateDelivery(true) == nil {
				t.Fatal("invalid recovery setting")
			}
			f.image = "amazon/aws-cli:2.44.0"
			f.files = map[string]blobs{lifecycle.Manifest: {[]byte(cronManifest), []byte(strings.Replace(cronManifest, "2.44.0", "2.44.2", 1))}}
			inventory := "apps_backup_batch_CronJob"
			status := object{"lastScheduleTime": "2026-12-17T03:47:00Z", "lastSuccessfulTime": "2026-12-17T03:47:05Z"}
			switch test {
			case "stale Flux":
				f.flux = oldTree
			case "wrong owner":
				inventory = "apps_backup_apps_Deployment"
			case "active":
				status["active"] = []object{{"name": "running"}}
			case "failed run":
				status["lastSuccessfulTime"] = "2026-12-16T03:47:05Z"
			case "image drift":
				f.image = "amazon/aws-cli:2.43.1"
			case "unmapped":
				target.CronJobs[0].Manifest = "other.yaml"
			case "extra file":
				f.files["other.yaml"] = f.files[lifecycle.Manifest]
			case "failed gate":
				f.conclusion = "failure"
			case "stale PR":
				f.behind = 1
			}
			f.r.cluster.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != "GET" {
					t.Fatal("cluster write")
				}
				switch req.URL.Path {
				case "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/gitops/kustomizations":
					return response(object{"items": []object{{
						"metadata": object{"generation": 1}, "spec": object{"sourceRef": object{"kind": "GitRepository", "name": "source"}},
						"status": object{"lastAppliedRevision": "main@sha1:" + f.flux, "conditions": []object{{"type": "Ready", "status": "True", "observedGeneration": 1}},
							"inventory": object{"entries": []object{{"id": inventory}}}},
					}}})
				case "/apis/batch/v1/namespaces/apps/cronjobs/backup":
					pod := object{"containers": []object{{"name": "lifecycle", "image": f.image}}}
					return response(object{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": object{"name": "backup", "namespace": "apps"},
						"spec": object{"suspend": test == "suspended", "jobTemplate": object{"spec": object{"template": object{"spec": pod}}}}, "status": status})
				default:
					t.Fatal(req.URL.Path)
					return nil, nil
				}
			})}
			f.advance(1)
			switch test {
			case "healthy", "failed rollout", "branch advanced":
				if f.merges != 1 || f.r.Active == nil {
					t.Fatal("expected a single merge")
				}
			default:
				if f.merges != 0 || f.writeTokens != 0 {
					t.Fatal("unsafe merge")
				}
				return
			}
			f.flux = merged
			if test == "branch advanced" {
				f.tip = restored
			}
			if test == "healthy" {
				f.image = "amazon/aws-cli:2.44.2"
				f.advance(30)
				if f.r.Active == nil {
					t.Fatal("observation ended early")
				}
				f.advance(1)
				if f.r.Active != nil || f.r.LastVerified != repo || f.writes != 1 {
					t.Fatal("not verified")
				}
				return
			}
			if test == "failed rollout" {
				f.advance(15)
			}
			if f.tick() == nil || f.r.Frozen == "" || f.writes != 1 {
				t.Fatal("expected freeze without recovery")
			}
		})
	}
}
