package automation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

// Reserve this label before committing. Renovate must not replace a coordinated
// change with the original failing update or retry a repaired PR indefinitely.
const repairLabel = "upkeep-repair"
const repairSubject = "fix(deps): align Go module consumers after failed CI"

type repairReport struct {
	PR      int               `json:"pr"`
	Head    string            `json:"head"`
	Status  string            `json:"status"`
	Module  string            `json:"module,omitempty"`
	Version string            `json:"version,omitempty"`
	Peers   map[string]string `json:"peers,omitempty"`
}

type repairer struct {
	api
	repo, bot  string
	write      bool
	candidates []candidateModule
}

// Repair uses the proposal token. It has no access to the App key or cluster.
// A separate switch is required even if regular proposals are enabled.
func Repair(ctx context.Context, input io.Reader, out io.Writer) error {
	repo := os.Getenv("UPKEEP_REPOSITORY")
	token, err := os.ReadFile("/run/upkeep/token")
	bot, botErr := os.ReadFile("/run/upkeep/bot")
	if err != nil || botErr != nil || len(token) == 0 || !repositoryName.MatchString(repo) || !regexp.MustCompile(`^[a-zA-Z0-9-]+\[bot\]$`).Match(bot) {
		return errors.New("missing or invalid repair identity")
	}
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r := repairer{api: api{client, "https://api.github.com", string(token)}, repo: repo, bot: string(bot),
		write: os.Getenv("UPKEEP_PROPOSE") == "true" && os.Getenv("UPKEEP_REPAIR") == "propose"}
	return r.run(ctx, input, out)
}

func (r *repairer) run(ctx context.Context, input io.Reader, out io.Writer) error {
	dec := json.NewDecoder(input)
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.New("invalid repair inventory")
		}
		var meta struct{ Manager string }
		if json.Unmarshal(raw, &meta) != nil {
			return errors.New("invalid inventory row")
		}
		if meta.Manager != "gomod" {
			continue
		}
		var row candidateModule
		if json.Unmarshal(raw, &row) != nil {
			return errors.New("invalid module candidate")
		}
		if row.Datasource == "go" && !row.Incomplete && row.SkipReason == "" {
			r.candidates = append(r.candidates, row)
		}
	}
	var prs []pull
	if err := r.request(ctx, "GET", "/repos/"+r.repo+"/pulls?state=open&per_page=100&base=main", nil, &prs); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	for _, p := range prs {
		if !p.trusted(r.repo, "main", r.bot) {
			continue
		}
		gate, err := r.gate(ctx, r.repo, p)
		if err != nil {
			return err
		}
		if gate != "gate: failure" {
			continue
		}
		result := repairReport{PR: p.Number, Head: p.Head.SHA, Status: "review"}
		if err = r.try(ctx, p, &result); err != nil {
			result.Status = "error"
			if err := enc.Encode(result); err != nil {
				return err
			}
			return err
		}
		if err = enc.Encode(result); err != nil {
			return err
		}
	}
	return nil
}

// Only accept compiler annotations from the failed Actions suite on this head.
// Raw annotations are untrusted. They can classify a failure but never supply
// a path, command, package name or version to the resolver.
func (r repairer) compilerFailure(ctx context.Context, p pull, modules []string) (string, error) {
	var runs struct {
		Checks []struct {
			ID                       int
			Name, Status, Conclusion string
			Head                     string `json:"head_sha"`
			App                      struct{ ID int }
			Suite                    struct{ ID int64 } `json:"check_suite"`
		} `json:"check_runs"`
	}
	prefix := "/repos/" + r.repo
	if err := r.request(ctx, "GET", prefix+"/commits/"+p.Head.SHA+"/check-runs?filter=latest&per_page=100", nil, &runs); err != nil {
		return "", err
	}
	var suite int64
	var found string
	for _, c := range runs.Checks {
		if c.Name == "upgrade-gate" && c.App.ID == 15368 && c.Head == p.Head.SHA && c.Status == "completed" && c.Conclusion == "failure" {
			suite = c.Suite.ID
		}
	}
	if suite == 0 {
		return "", nil
	}
	for _, c := range runs.Checks {
		if c.Suite.ID != suite || c.App.ID != 15368 || c.Head != p.Head.SHA || c.Conclusion != "failure" || c.Name == "upgrade-gate" {
			continue
		}
		var notes []struct{ Message string }
		if err := r.request(ctx, "GET", fmt.Sprintf("%s/check-runs/%d/annotations?per_page=100", prefix, c.ID), nil, &notes); err != nil {
			return "", err
		}
		for _, n := range notes {
			for _, module := range modules {
				if strings.Contains(n.Message, module+"/") && (strings.Contains(n.Message, "unknown field") || strings.Contains(n.Message, "cannot use") || strings.Contains(n.Message, "undefined:")) {
					if found != "" && found != module {
						return "", nil
					}
					found = module
				}
			}
		}
	}
	return found, nil
}

func (r repairer) try(ctx context.Context, item pull, result *repairReport) error {
	p, err := r.pull(ctx, r.repo, item.Number)
	if err != nil {
		return err
	}
	if !p.trusted(r.repo, "main", r.bot) || item.Head.SHA != p.Head.SHA || item.Base.SHA != p.Base.SHA || p.Changed != 2 {
		return nil
	}
	for _, label := range p.Labels {
		if label.Name == repairLabel {
			result.Status = "exhausted"
			return nil
		}
	}
	var c signedCommit
	if err := r.request(ctx, "GET", "/repos/"+r.repo+"/commits/"+p.Head.SHA, nil, &c); err != nil {
		return err
	}
	if !c.trusted(p) || len(c.Files) != 2 {
		return nil
	}
	file := ""
	for _, f := range c.Files {
		if f.Status != "modified" || !safePath(f.Filename) {
			return nil
		}
		if path.Base(f.Filename) == "go.mod" {
			file = f.Filename
		}
	}
	if file == "" {
		return nil
	}
	sum := strings.TrimSuffix(file, ".mod") + ".sum"
	if c.Files[0].Filename != sum && c.Files[1].Filename != sum {
		return nil
	}
	base, err := r.file(ctx, r.repo, file, p.Base.SHA)
	if err != nil {
		return err
	}
	head, err := r.file(ctx, r.repo, file, p.Head.SHA)
	if err != nil {
		return err
	}
	mod, deps := indirectUpgrades(base, head)
	if len(deps) == 0 {
		return nil
	}
	result.Module, err = r.compilerFailure(ctx, p, deps)
	if err != nil || result.Module == "" {
		return err
	}
	dir, err := os.MkdirTemp("", "upkeep-repair-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	checksum, err := r.file(ctx, r.repo, sum, p.Base.SHA)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path.Join(dir, "go.mod"), base, 0600); err != nil {
		return err
	}
	if err = os.WriteFile(path.Join(dir, "go.sum"), checksum, 0600); err != nil {
		return err
	}
	ok, err := r.sources(ctx, p.Base.SHA, path.Dir(file), dir)
	if err != nil || !ok {
		return err
	}
	files, err := resolve(ctx, dir, file, base, mod, r.candidates, result)
	if err != nil || files == nil {
		return err
	}
	result.Status = "would-repair"
	if !r.write {
		return nil
	}
	if err := r.publish(ctx, p, files, *result); err != nil {
		return err
	}
	result.Status = "repaired"
	return nil
}

// Read only regular Go source from the immutable base. Never checkout the PR,
// execute project code, copy credentials, follow links or include nested modules.
func (r repairer) sources(ctx context.Context, sha, root, dir string) (bool, error) {
	var tree struct {
		Truncated bool
		Tree      []struct {
			Path, Mode string
			Size       int
		}
	}
	if err := r.request(ctx, "GET", "/repos/"+r.repo+"/git/trees/"+sha+"?recursive=1", nil, &tree); err != nil {
		return false, err
	}
	if tree.Truncated {
		return false, nil
	}
	prefix := ""
	if root != "." {
		prefix = root + "/"
	}
	var names []string
	size := 0
	for _, entry := range tree.Tree {
		name, ok := strings.CutPrefix(entry.Path, prefix)
		if !ok {
			continue
		}
		if name == "go.work" || strings.HasSuffix(name, "/go.mod") || strings.HasPrefix(name, "vendor/") {
			return false, nil
		}
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		size += entry.Size
		if entry.Mode != "100644" || !safePath(name) || len(names) >= 60 || size > 4<<20 {
			return false, nil
		}
		names = append(names, name)
	}
	for _, name := range names {
		data, err := r.file(ctx, r.repo, prefix+name, sha)
		if err != nil {
			return false, err
		}
		dest := path.Join(dir, name)
		if err = os.MkdirAll(path.Dir(dest), 0700); err != nil {
			return false, err
		}
		if err = os.WriteFile(dest, data, 0600); err != nil {
			return false, err
		}
	}
	return len(names) > 0, nil
}

func (r repairer) publish(ctx context.Context, p pull, files map[string][]byte, plan repairReport) error {
	current, err := r.pull(ctx, r.repo, p.Number)
	if err != nil {
		return err
	}
	if !current.trusted(r.repo, "main", r.bot) || current.Head.SHA != p.Head.SHA || current.Base.SHA != p.Base.SHA || current.Head.Ref != p.Head.Ref {
		return errors.New("proposal changed")
	}
	gate, err := r.gate(ctx, r.repo, current)
	if err != nil {
		return err
	}
	if gate != "gate: failure" {
		return errors.New("gate changed")
	}
	var labels []struct{ Name string }
	if err = r.request(ctx, "POST", fmt.Sprintf("/repos/%s/issues/%d/labels", r.repo, p.Number), map[string][]string{"labels": {repairLabel}}, &labels); err != nil {
		return err
	}
	for _, label := range labels {
		if label.Name != repairLabel {
			continue
		}
		_, err := r.createCommit(ctx, r.repo, p.Head.Ref, p.Head.SHA, files, repairSubject, fmt.Sprintf("Resolve %s at %s from the updated consumers instead of the failed standalone version. Regenerate go.sum for CI.", plan.Module, plan.Version))
		return err
	}
	return errors.New("repair reservation not confirmed")
}

func (a api) createCommit(ctx context.Context, repo, branch, expected string, files map[string][]byte, title, message string) (string, error) {
	var additions []map[string]string
	for name, data := range files {
		additions = append(additions, map[string]string{"path": name, "contents": base64.StdEncoding.EncodeToString(data)})
	}
	input := map[string]any{
		"branch":          map[string]string{"repositoryNameWithOwner": repo, "branchName": branch},
		"expectedHeadOid": expected,
		"message": map[string]string{
			"headline": title,
			"body":     message,
		},
		"fileChanges": map[string]any{"additions": additions},
	}
	body := map[string]any{"query": `mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid } } }`, "variables": map[string]any{"input": input}}
	var response struct {
		Errors []json.RawMessage
		Data   struct {
			CreateCommitOnBranch struct{ Commit struct{ OID string } }
		}
	}
	if err := a.request(ctx, "POST", "/graphql", body, &response); err != nil {
		return "", err
	}
	if len(response.Errors) > 0 || !commitID.MatchString(response.Data.CreateCommitOnBranch.Commit.OID) {
		return "", errors.New("signed commit not confirmed")
	}
	return response.Data.CreateCommitOnBranch.Commit.OID, nil
}
