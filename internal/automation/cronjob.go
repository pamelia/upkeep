package automation

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/semver"
)

// CronJobTarget identifies one directly deployed third-party image, with no
// application build or image writeback between the squash and Flux.
type CronJobTarget struct {
	Manifest  string `json:"manifest"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Container string `json:"container"`
	Image     string `json:"image"`
}

func (t Target) mapped() bool { return len(t.Deliveries) != 0 || len(t.CronJobs) != 0 }

func (t Target) validateCronJobs(recovery bool) error {
	files, jobs := map[string]bool{}, map[string]bool{}
	for _, j := range t.CronJobs {
		key := j.Namespace + "/" + j.Name
		ext := path.Ext(j.Manifest)
		if !t.CIDriven || recovery || len(t.Probes) != 0 || !safePath(j.Manifest) ||
			(ext != ".yaml" && ext != ".yml") || files[j.Manifest] || jobs[key] ||
			!objectName.MatchString(j.Namespace) || !objectName.MatchString(j.Name) ||
			!objectName.MatchString(j.Container) || !imageRepo.MatchString(j.Image) || strings.Contains(j.Image, "k3s") {
			return errors.New("invalid or duplicate CronJob target")
		}
		files[j.Manifest], jobs[key] = true, true
	}
	return nil
}

type cronJob struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string
	Metadata   struct{ Namespace, Name string }
	Spec       struct {
		Suspend     bool
		JobTemplate struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct{ Name, Image string }
					}
				}
			}
		} `yaml:"jobTemplate"`
	}
	Status struct {
		LastScheduleTime, LastSuccessfulTime time.Time
		Active                               []struct{}
	}
}

func (j cronJob) image(namespace, name, container string) string {
	if j.APIVersion != "batch/v1" || j.Kind != "CronJob" || j.Metadata.Namespace != namespace ||
		j.Metadata.Name != name || j.Spec.Suspend {
		return ""
	}
	var image string
	for _, c := range j.Spec.JobTemplate.Spec.Template.Spec.Containers {
		if c.Name == container {
			if image != "" || c.Image == "" {
				return ""
			}
			image = c.Image
		}
	}
	return image
}

// Aliases can turn a single token replacement into multiple field changes.
func hasAnchor(n *yaml.Node) bool {
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return true
	}
	for _, child := range n.Content {
		if hasAnchor(child) {
			return true
		}
	}
	return false
}

func (j CronJobTarget) classify(before, after []byte) (change, bool) {
	var doc yaml.Node
	var job cronJob
	dec := yaml.NewDecoder(bytes.NewReader(before))
	if dec.Decode(&doc) != nil || dec.Decode(new(yaml.Node)) != io.EOF || hasAnchor(&doc) ||
		doc.Decode(&job) != nil || bytes.Contains(before, []byte("$imagepolicy")) {
		return change{}, false
	}
	old := job.image(j.Namespace, j.Name, j.Container)
	if !strings.HasPrefix(old, j.Image+":") || bytes.Count(before, []byte(old)) != 1 {
		return change{}, false
	}
	left, right, _ := bytes.Cut(before, []byte(old))
	next, ok := bytes.CutPrefix(after, left)
	if !ok {
		return change{}, false
	}
	next, ok = bytes.CutSuffix(next, right)
	if !ok || !bytes.HasPrefix(next, []byte(j.Image+":")) {
		return change{}, false
	}
	// Only canonical stable X.Y.Z tags, on the same major and repository.
	v1, v2 := "v"+strings.TrimPrefix(old, j.Image+":"), "v"+strings.TrimPrefix(string(next), j.Image+":")
	if semver.Canonical(v1) != v1 || semver.Canonical(v2) != v2 || semver.Prerelease(v1) != "" || semver.Prerelease(v2) != "" ||
		semver.Major(v1) != semver.Major(v2) || semver.Compare(v1, v2) >= 0 {
		return change{}, false
	}
	// A quoted image may contain escapes and leave the literal tag only in a comment.
	var updated cronJob
	if yaml.Unmarshal(after, &updated) != nil || updated.image(j.Namespace, j.Name, j.Container) != string(next) {
		return change{}, false
	}
	return change{CronJob: true, Namespace: j.Namespace, Name: j.Name, Container: j.Container, Before: old, After: string(next)}, true
}

// Verify delivery without creating a Job or waiting a full schedule interval.
// The previous successful run establishes health, not execution of a new tag.
func (v verifier) verifyCronJob(ctx context.Context, t Target, revision string, c change, image string) error {
	var flux struct{ Items []release }
	if err := v.cluster.request(ctx, "GET", "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/"+t.Namespace+"/kustomizations", nil, &flux); err != nil {
		return err
	}
	if _, err := t.owner(flux.Items, revision, c); err != nil {
		return err
	}
	var job cronJob
	if err := v.cluster.request(ctx, "GET", "/apis/batch/v1/namespaces/"+c.Namespace+"/cronjobs/"+c.Name, nil, &job); err != nil {
		return err
	}
	s := job.Status
	if job.image(c.Namespace, c.Name, c.Container) != image || len(s.Active) != 0 || s.LastScheduleTime.IsZero() || s.LastSuccessfulTime.Before(s.LastScheduleTime) {
		return errUnhealthy
	}
	return nil
}
