package automation

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
)

// Only the proposal hook can attest to the update type of every member of
// a batch. Titles, branch names and labels are editable and grant no authority.
func (t GitHubTarget) eligible(p pull, c signedCommit) bool {
	if !c.trusted(p) || p.Changed == 0 || p.Changed != len(c.Files) || p.Changed > 100 ||
		strings.TrimSpace(c.Commit.Message) != "chore(deps): update dependencies\n\nDependency policy "+t.PolicyID() {
		return false
	}
	bunLock, bunNix := false, false
	for _, f := range c.Files {
		name := f.Filename
		if f.Status != "modified" {
			return false
		}
		if path.Dir(name) == ".github/workflows" && path.Clean(name) == name && !strings.Contains(name, "\\") &&
			(path.Ext(name) == ".yml" || path.Ext(name) == ".yaml") && slices.Contains(t.Ecosystems, "github-actions") {
			continue
		}
		if !safePath(name) {
			return false
		}
		var manager string
		switch path.Base(name) {
		case "Cargo.toml", "Cargo.lock":
			manager = "cargo"
		case "go.mod", "go.sum":
			manager = "gomod"
		case "package.json":
			if slices.Contains(t.Ecosystems, "bun") {
				continue
			}
			manager = "npm"
		case "package-lock.json":
			manager = "npm"
		case "bun.lock":
			if t.BunNix && name != "bun.lock" {
				return false
			}
			bunLock = true
			manager = "bun"
		case "bun.nix":
			if !t.BunNix || name != "bun.nix" {
				return false
			}
			bunNix = true
			manager = "bun"
		case "Dockerfile":
			manager = "dockerfile"
		default:
			return false
		}
		if !slices.Contains(t.Ecosystems, manager) {
			return false
		}
	}
	return !bunNix || bunLock
}

func (a api) ciChecks(ctx context.Context, t GitHubTarget, sha string) (bool, error) {
	prefix := "/repos/" + t.Repository + "/commits/" + sha
	var data struct {
		Total int `json:"total_count"`
		Runs  []struct {
			Name, Status, Conclusion string
			Head                     string `json:"head_sha"`
			App                      struct{ ID int }
		} `json:"check_runs"`
	}
	if err := a.request(ctx, "GET", prefix+"/check-runs?filter=latest&per_page=100", nil, &data); err != nil {
		return false, err
	}
	if data.Total != len(data.Runs) || data.Total == 0 {
		return false, nil
	}
	all := t.Merge.RequireAllChecks == nil || *t.Merge.RequireAllChecks
	seen := map[string]bool{}
	for _, r := range data.Runs {
		required := slices.Contains(t.Merge.RequiredChecks, r.Name)
		if !all && !required {
			continue
		}
		if r.Head != sha || r.Status != "completed" || r.Conclusion != "success" {
			return false, nil
		}
		if required {
			if r.App.ID != 15368 || seen[r.Name] {
				return false, nil
			}
			seen[r.Name] = true
		}
	}
	if len(seen) != len(t.Merge.RequiredChecks) {
		return false, nil
	}
	if !all {
		return true, nil
	}
	// The combined status endpoint excludes checks and reports "pending" when
	// there are no legacy statuses. Require an explicit count, even for zero.
	var legacy struct {
		Total      *int `json:"total_count"`
		SHA, State string
		Statuses   []struct{ State string }
	}
	if err := a.request(ctx, "GET", prefix+"/status?per_page=100", nil, &legacy); err != nil {
		return false, err
	}
	if legacy.SHA != sha || legacy.Total == nil || *legacy.Total != len(legacy.Statuses) || (*legacy.Total > 0 && legacy.State != "success") {
		return false, nil
	}
	for _, s := range legacy.Statuses {
		if s.State != "success" {
			return false, nil
		}
	}
	return true, nil
}

func (a App) mergeOne(ctx context.Context, read api, t GitHubTarget) error {
	if t.Mode != "ci" || !t.Propose || !t.Merge.Enabled {
		return nil
	}
	repo := t.Repository
	bot := a.slug + "[bot]"
	target := Target{Repository: repo, Branch: t.Branch}
	var prs []pull
	if err := read.request(ctx, "GET", "/repos/"+repo+"/pulls?state=open&per_page=100&base="+t.Branch+"&sort=created&direction=asc", nil, &prs); err != nil {
		return err
	}
	for _, item := range prs {
		if !item.trusted(repo, t.Branch, bot) {
			continue
		}
		p, err := read.currentPull(ctx, target, item.Number)
		if err != nil {
			return err
		}
		if !p.trusted(repo, t.Branch, bot) || p.Head.SHA != item.Head.SHA || p.Mergeable == nil || !*p.Mergeable || p.MergeableState != "clean" {
			continue
		}
		c, err := read.signed(ctx, repo, p.Head.SHA)
		if err != nil {
			return err
		}
		if !t.eligible(p, c) {
			slog.Info("manual review required", "repository", repo, "pr", p.Number)
			continue
		}
		workflows := slices.ContainsFunc(c.Files, func(f changedFile) bool { return strings.HasPrefix(f.Filename, ".github/workflows/") })
		ok, err := read.ciChecks(ctx, t, p.Head.SHA)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		write, err := a.scoped(ctx, repo, true, false, workflows)
		if err != nil {
			return err
		}
		fresh, err := read.currentPull(ctx, target, p.Number)
		if err != nil {
			return err
		}
		if !fresh.trusted(repo, t.Branch, bot) || fresh.Head.SHA != p.Head.SHA || fresh.Base.SHA != p.Base.SHA ||
			fresh.Mergeable == nil || !*fresh.Mergeable || fresh.MergeableState != "clean" {
			return nil
		}
		if ok, err = read.ciChecks(ctx, t, p.Head.SHA); err != nil || !ok {
			return err
		}
		// The protected branch enforces required checks at GitHub's atomic write.
		fresh.Title = "chore(deps): update dependencies"
		sha, err := write.merge(ctx, repo, fresh)
		if err != nil {
			return fmt.Errorf("merge PR %d: %w", p.Number, err)
		}
		slog.Info("merged verified dependency proposal", "repository", repo, "pr", p.Number, "sha", sha)
		return nil
	}
	return nil
}
