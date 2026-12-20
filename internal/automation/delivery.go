package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Delivery connects a source directory to a trusted publisher and the workloads
// it builds. A Flux writer advances a tag. Otherwise we promote one digest by PR.
type Delivery struct {
	Directory   string            `json:"directory"`
	Workflow    string            `json:"workflow"`
	Image       string            `json:"image"`
	Manifests   []string          `json:"manifests"`
	Namespace   string            `json:"namespace"`
	Deployments map[string]string `json:"deployments"`
	Automation  string            `json:"automation,omitempty"`
	Policy      string            `json:"policy,omitempty"`
	APIService  string            `json:"apiService,omitempty"`
}

var imageRepo = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]+(/[a-z0-9._-]+)+$`)
var tagSuffix = regexp.MustCompile(`^[0-9]+-[0-9a-f]{7}$`)
var sha256Hex = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (t Target) validateDelivery(recovery bool) error {
	if t.ProposalsOnly && (t.mapped() || t.CIDriven || len(t.Probes) != 0 || t.OnlyPR != 0 || t.ObserveOnly || recovery) {
		return errors.New("proposal-only targets cannot configure promotion")
	}
	if t.OnlyPR < 0 || recovery && (t.OnlyPR != 0 || t.ObserveOnly) {
		return errors.New("invalid PR restriction")
	}
	if err := t.validateCronJobs(recovery); err != nil {
		return err
	}
	dirs := map[string]bool{}
	for _, d := range t.Deliveries {
		if !t.CIDriven || len(t.Probes) > 0 || recovery || !objectName.MatchString(d.Namespace) || len(d.Deployments) == 0 ||
			!objectName.MatchString(d.Workflow) || !imageRepo.MatchString(d.Image) || strings.Contains(d.Image, "k3s") ||
			d.Directory != "." && !safePath(d.Directory) || dirs[d.Directory] || len(d.Manifests) == 0 ||
			(d.APIService != "" && !objectName.MatchString(d.APIService)) {
			return errors.New("invalid delivery configuration")
		}
		dirs[d.Directory] = true
		if d.Automation == "" {
			if len(d.Manifests) != 1 || d.Policy != "" {
				return errors.New("digest delivery requires one manifest")
			}
		} else if !objectName.MatchString(d.Automation) || !objectName.MatchString(d.Policy) {
			return errors.New("invalid Flux automation or policy")
		}
		seen := map[string]bool{}
		for _, m := range d.Manifests {
			if !safePath(m) || seen[m] {
				return errors.New("invalid image manifest")
			}
			seen[m] = true
		}
		for name, container := range d.Deployments {
			if !objectName.MatchString(name) || !objectName.MatchString(container) {
				return errors.New("invalid deployment identity")
			}
		}
	}
	return nil
}

func (t Target) delivery(c change) (Delivery, bool) {
	if !c.CronJob && (c.Name == "npm" || c.Name == "Go" || c.Name == "Dockerfile") {
		for _, d := range t.Deliveries {
			if c.Directory == d.Directory {
				return d, true
			}
		}
	}
	return Delivery{}, false
}

// Restrict changed npm artifacts to integrity-pinned registry tarballs.
func registryLock(b blobs) bool {
	type entry struct {
		Resolved, Integrity    string
		Link, HasInstallScript bool
	}
	type lock struct{ Packages map[string]json.RawMessage }
	var old, next lock
	if json.Unmarshal(b.before, &old) != nil || json.Unmarshal(b.after, &next) != nil {
		return false
	}
	for name, raw := range next.Packages {
		if name == "" || bytes.Equal(old.Packages[name], raw) {
			continue
		}
		var e entry
		if !strings.HasPrefix(name, "node_modules/") || strings.Contains(strings.ToLower(name), "k3s") ||
			json.Unmarshal(raw, &e) != nil || e.Link || e.HasInstallScript ||
			!strings.HasPrefix(e.Resolved, "https://registry.npmjs.org/") || !strings.HasPrefix(e.Integrity, "sha512-") {
			return false
		}
	}
	return true
}

func (d Delivery) reference(data []byte) (string, error) {
	var ref string
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "-" {
			fields = fields[1:]
		}
		if len(fields) < 2 || fields[0] != "image:" {
			continue
		}
		value := strings.Trim(fields[1], "'\"")
		if !(strings.HasPrefix(value, d.Image+"@") || strings.HasPrefix(value, d.Image+":")) {
			continue
		}
		if ref != "" || strings.Count(string(data), value) != 1 {
			return "", errors.New("ambiguous image")
		}
		if d.Automation != "" {
			tag, ok := strings.CutPrefix(value, d.Image+":")
			if !ok || !tagSuffix.MatchString(tag) {
				return "", errors.New("unexpected image tag")
			}
		} else if !sha256Hex.MatchString(strings.TrimPrefix(value, d.Image+"@sha256:")) {
			return "", errors.New("invalid digest pin")
		}
		ref = value
	}
	if ref == "" {
		return "", errors.New("missing image")
	}
	return ref, nil
}

func (a api) baseline(ctx context.Context, t Target, d Delivery, sha string) (string, error) {
	var ref string
	for _, file := range d.Manifests {
		data, err := a.file(ctx, t.Repository, file, sha)
		if err != nil {
			return "", err
		}
		current, err := d.reference(data)
		if err != nil || ref != "" && ref != current {
			return "", errors.New("inconsistent image references")
		}
		ref = current
	}
	return ref, nil
}

// Verify a single writeback commit byte for byte, including comments and
// whitespace. No additional paths or changes outside the image token may ride along.
func (a api) writeback(ctx context.Context, t Target, d Delivery, base, tip, old, next string) error {
	var c signedCommit
	if err := a.request(ctx, "GET", "/repos/"+t.Repository+"/commits/"+tip, nil, &c); err != nil {
		return err
	}
	if c.SHA != tip || len(c.Parents) != 1 || c.Parents[0].SHA != base || len(c.Files) != len(d.Manifests) || old == next {
		return errors.New("unexpected image commit")
	}
	for _, file := range d.Manifests {
		found := false
		for _, f := range c.Files {
			if f.Filename == file && f.Status == "modified" {
				found = true
			}
		}
		if !found {
			return errors.New("unexpected image path")
		}
		before, err := a.file(ctx, t.Repository, file, base)
		if err != nil {
			return err
		}
		after, err := a.file(ctx, t.Repository, file, tip)
		if err != nil {
			return err
		}
		prev, err := d.reference(before)
		if err != nil || prev != old || strings.Replace(string(before), old, next, 1) != string(after) {
			return errors.New("unexpected manifest diff")
		}
	}
	return nil
}

// Query the configured push workflow for the exact squash. The marker names
// the published OCI digest, not the digest of the GitHub artifact zip.
func (a api) published(ctx context.Context, t Target, d Delivery, sha string) (string, error) {
	var runs struct {
		Total int `json:"total_count"`
		Runs  []struct {
			ID                              int64
			Head                            string `json:"head_sha"`
			Branch                          string `json:"head_branch"`
			Event, Path, Status, Conclusion string
		} `json:"workflow_runs"`
	}
	prefix := "/repos/" + t.Repository + "/actions/"
	if err := a.request(ctx, "GET", prefix+"workflows/"+d.Workflow+"/runs?event=push&head_sha="+sha+"&branch="+url.QueryEscape(t.Branch), nil, &runs); err != nil {
		return "", err
	}
	if runs.Total == 0 && len(runs.Runs) == 0 {
		return "", errBuilding
	}
	if runs.Total != 1 || len(runs.Runs) != 1 {
		return "", errors.New("missing or ambiguous build")
	}
	run := runs.Runs[0]
	if run.ID <= 0 || run.Head != sha || run.Branch != t.Branch || run.Event != "push" || run.Path != ".github/workflows/"+d.Workflow {
		return "", errors.New("build pending or unsuccessful")
	}
	if run.Status != "completed" {
		return "", errBuilding
	}
	if run.Conclusion != "success" {
		return "", errors.New("image build failed")
	}
	var files struct {
		Total     int `json:"total_count"`
		Artifacts []struct {
			Name    string
			Expired bool
		}
	}
	if err := a.request(ctx, "GET", fmt.Sprintf("%sruns/%d/artifacts?per_page=100", prefix, run.ID), nil, &files); err != nil {
		return "", err
	}
	var digest string
	if files.Total != len(files.Artifacts) {
		return "", errors.New("incomplete artifact list")
	}
	for _, artifact := range files.Artifacts {
		hex, ok := strings.CutPrefix(artifact.Name, "upkeep-image-")
		if !ok {
			continue
		}
		if artifact.Expired || digest != "" || !sha256Hex.MatchString(hex) {
			return "", errors.New("untrusted image marker")
		}
		digest = "sha256:" + hex
	}
	if digest == "" {
		return "", errors.New("missing published digest")
	}
	return digest, nil
}
