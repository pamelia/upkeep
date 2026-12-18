package automation

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type ref struct {
	SHA  string
	Ref  string
	Repo struct {
		FullName string `json:"full_name"`
	}
}
type pull struct {
	Labels         []struct{ Name string }
	Number         int
	State, Title   string
	User           struct{ Login string }
	Head, Base     ref
	Draft          bool
	Mergeable      *bool
	MergeableState string `json:"mergeable_state"`
	Changed        int    `json:"changed_files"`
	Merged         bool
	MergeSHA       string `json:"merge_commit_sha"`
}

type change struct {
	CronJob                                   bool `json:",omitempty"`
	Directory                                 string
	Name, Namespace, Container, Before, After string
	Files                                     int // Zero denotes the original single Deployment path, including v1 journals.
}

var imageVersion = regexp.MustCompile(`^([a-z0-9._:/-]+:v?[0-9]+\.[0-9]+\.)([0-9]+)@sha256:([a-f0-9]{64})$`)
var commitID = regexp.MustCompile(`^[a-f0-9]{40}$`)

// A patch label or PR title alone is never evidence of a safe diff. Compare
// complete source blobs and admit only one pinned image change in a stateless
// Deployment. Unrecognized or generated resources stay in the review queue.
func classify(before, after []byte) (change, bool) {
	// YAML streams commonly put the service account and RBAC first.
	dec := yaml.NewDecoder(bytes.NewReader(before))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			return change{}, false
		}
		if d, ok := classifyDeployment(&doc, before, after); ok {
			return d, true
		}
	}
}

func classifyDeployment(doc *yaml.Node, before, after []byte) (change, bool) {
	var d struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string
		Metadata   struct{ Name, Namespace string }
		Spec       struct {
			Template struct {
				Spec struct {
					Containers []struct{ Name, Image string }
					Volumes    []struct {
						Claim any `yaml:"persistentVolumeClaim"`
					}
				}
			}
		}
	}
	if strings.Contains(string(before), "$imagepolicy") || doc.Decode(&d) != nil || d.Kind != "Deployment" || d.APIVersion != "apps/v1" || d.Metadata.Name == "" {
		return change{}, false
	}
	for _, v := range d.Spec.Template.Spec.Volumes {
		if v.Claim != nil {
			return change{}, false
		}
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		m := imageVersion.FindStringSubmatch(c.Image)
		if m == nil || strings.Contains(c.Image, "k3s") || !objectName.MatchString(c.Name) || strings.Count(string(before), c.Image) != 1 {
			continue
		}
		left, right, _ := strings.Cut(string(before), c.Image)
		candidate, ok := strings.CutPrefix(string(after), left)
		if !ok {
			continue
		}
		candidate, ok = strings.CutSuffix(candidate, right)
		if !ok {
			continue
		}
		n := imageVersion.FindStringSubmatch(candidate)
		if n == nil || m[1] != n[1] || m[3] == n[3] {
			continue
		}
		oldVersion, err1 := strconv.Atoi(m[2])
		newVersion, err2 := strconv.Atoi(n[2])
		if err1 != nil || err2 != nil || newVersion <= oldVersion || strconv.Itoa(newVersion) != n[2] {
			continue
		}
		return change{Name: d.Metadata.Name, Namespace: d.Metadata.Namespace, Container: c.Name, Before: c.Image, After: candidate}, true
	}
	return change{}, false
}

func (a api) file(ctx context.Context, repo, path, sha string) ([]byte, error) {
	var entry struct{ Content, Encoding, Type string }
	err := a.request(ctx, "GET", "/repos/"+repo+"/contents/"+(&url.URL{Path: path}).EscapedPath()+"?ref="+sha, nil, &entry)
	if err != nil {
		return nil, err
	}
	if entry.Type != "file" || entry.Encoding != "base64" {
		return nil, fmt.Errorf("cannot inspect %s", path)
	}
	return base64.StdEncoding.DecodeString(entry.Content)
}

func (d change) count() int { return max(1, d.Files) }
func (d change) subject() string {
	if d.Files > 0 {
		return d.Name + " dependencies"
	}
	return d.Name + " container image"
}

type changedFile struct{ Filename, Status string }

func (a api) diff(ctx context.Context, t Target, p pull, files []changedFile) (change, bool, error) {
	repo := t.Repository
	if p.Changed < 1 || p.Changed > 3 || !t.CIDriven && p.Changed != 1 {
		return change{}, false, nil
	}
	if len(files) != p.Changed {
		return change{}, false, nil
	}
	data := map[string]blobs{}
	for _, f := range files {
		path := f.Filename
		if _, dup := data[path]; dup || f.Status != "modified" || !safePath(path) {
			return change{}, false, nil
		}
		yaml := strings.HasSuffix(path, ".yaml") || strings.HasSuffix(path, ".yml")
		if !yaml && (!t.CIDriven || !dependencyFile(path)) {
			return change{}, false, nil
		}
		// A mapped target can only promote YAML for a single configured
		// CronJob. Leave other manifests in review without fetching blobs
		// that may exceed the Contents API limit.
		job := -1
		if yaml && t.mapped() {
			job = slices.IndexFunc(t.CronJobs, func(j CronJobTarget) bool { return j.Manifest == path })
			if len(files) != 1 || job < 0 {
				return change{}, false, nil
			}
		}
		before, err := a.file(ctx, repo, path, p.Base.SHA)
		if err != nil {
			return change{}, false, err
		}
		after, err := a.file(ctx, repo, path, p.Head.SHA)
		if err != nil {
			return change{}, false, err
		}
		if yaml && len(files) == 1 {
			if job >= 0 {
				c, ok := t.CronJobs[job].classify(before, after)
				return c, ok, nil
			}
			if c, ok := classify(before, after); ok {
				return c, true, nil
			}
		}
		data[path] = blobs{before, after}
	}
	if !t.CIDriven {
		return change{}, false, nil
	}
	d, ok := dependencyChange(repo, data)
	if d.Name == "Dockerfile" && !t.mapped() {
		return change{}, false, nil
	}
	if ok && t.mapped() {
		_, ok = t.delivery(d)
		if ok && (d.Name == "npm" || d.Name == "Dockerfile" && d.Files > 1) {
			ok = registryLock(data[path.Join(d.Directory, "package-lock.json")])
		}
	}
	return d, ok, nil
}

func (p pull) trusted(repo, branch, bot string) bool {
	return p.owned(repo, branch, bot) && strings.HasPrefix(p.Head.Ref, "mp/upkeep/")
}
func (p pull) owned(repo, branch, bot string) bool {
	return p.State == "open" && p.sameOrigin(repo, branch, bot)
}

func (p pull) sameOrigin(repo, branch, bot string) bool {
	return p.User.Login == bot && p.Head.Repo.FullName == repo && p.Base.Repo.FullName == repo &&
		p.Base.Ref == branch && !p.Draft &&
		commitID.MatchString(p.Head.SHA) && commitID.MatchString(p.Base.SHA)
}

func (a api) gate(ctx context.Context, repo string, p pull) (string, error) {
	var data struct {
		Total  int `json:"total_count"`
		Checks []struct {
			Name, Status, Conclusion string
			Head                     string `json:"head_sha"`
			App                      struct{ ID int }
		} `json:"check_runs"`
	}
	prefix := "/repos/" + repo
	err := a.request(ctx, "GET", prefix+"/commits/"+p.Head.SHA+"/check-runs?check_name=upgrade-gate&filter=latest", nil, &data)
	if err != nil {
		return "", err
	}
	if data.Total != 1 || len(data.Checks) != 1 {
		return "missing or ambiguous gate", nil
	}
	check := data.Checks[0]
	if check.Head != p.Head.SHA || check.App.ID != 15368 || check.Name != "upgrade-gate" {
		return "untrusted gate", nil
	}
	if check.Status != "completed" {
		return "pending", nil
	}
	if check.Conclusion != "success" {
		return "gate: " + check.Conclusion, nil
	}
	if p.Mergeable == nil || !*p.Mergeable || p.MergeableState != "clean" {
		return "merge blocked", nil
	}
	// A previous green run against an older branch tip cannot authorize a merge.
	var compare struct {
		Behind int `json:"behind_by"`
		Status string
	}
	err = a.request(ctx, "GET", prefix+"/compare/"+p.Base.SHA+"..."+p.Head.SHA, nil, &compare)
	if err != nil {
		return "", err
	}
	if compare.Behind != 0 || compare.Status != "ahead" {
		return "rebase required", nil
	}
	return "passed", nil
}

func (a api) merge(ctx context.Context, repo string, p pull) (string, error) {
	var result struct {
		Merged bool
		SHA    string
	}
	body := map[string]string{"merge_method": "squash", "sha": p.Head.SHA, "commit_title": p.Title, "commit_message": "Apply the verified dependency update from " + p.Head.Ref + "."}
	err := a.request(ctx, "PUT", fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, p.Number), body, &result)
	if err != nil {
		return "", err
	}
	if !result.Merged || !commitID.MatchString(result.SHA) {
		return "", fmt.Errorf("could not confirm merge for PR %d", p.Number)
	}
	return result.SHA, nil
}
