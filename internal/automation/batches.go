package automation

import (
	"context"
	"regexp"
	"slices"
	"strings"
)

var batchID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (t GitHubTarget) matchesPolicy(message string) bool {
	policy, id, found := strings.Cut(strings.TrimSpace(message), "\nBatch ")
	return policy == "chore(deps): update dependencies\n\nDependency policy "+t.PolicyID() &&
		found == t.SplitFailedBatches && (!found || batchID.MatchString(id))
}

func (data checkRuns) failed(t GitHubTarget, sha string) bool {
	if data.Total != len(data.Runs) {
		return false
	}
	seen := map[string]bool{}
	failed := false
	for _, r := range data.Runs {
		if !slices.Contains(t.Merge.RequiredChecks, r.Name) {
			continue
		}
		if r.Head != sha || r.Status != "completed" || r.App.ID != 15368 || seen[r.Name] {
			return false
		}
		seen[r.Name] = true
		failed = failed || r.Conclusion == "failure"
	}
	return failed && len(seen) == len(t.Merge.RequiredChecks)
}

// Rebuild evidence on each run. Include pruned parent PRs, but never reuse
// failures across base revisions, policy changes or successful retries.
func (a api) failedBatches(ctx context.Context, t GitHubTarget, bot string) (map[string]string, error) {
	result := map[string]string{}
	prefix := "/repos/" + t.Repository
	var items []pull
	if err := a.request(ctx, "GET", prefix+"/pulls?state=all&per_page=100&base="+t.Branch+"&sort=updated&direction=desc", nil, &items); err != nil {
		return nil, err
	}
	tip, err := a.tip(ctx, Target{Repository: t.Repository, Branch: t.Branch})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, p := range items {
		if (p.State != "open" && p.State != "closed") || !p.sameOrigin(t.Repository, t.Branch, bot) ||
			!strings.HasPrefix(p.Head.Ref, "mp/upkeep/") || p.Base.SHA != tip {
			continue
		}
		c, err := a.signed(ctx, t.Repository, p.Head.SHA)
		if err != nil {
			return nil, err
		}
		p.Changed = len(c.Files) // list responses omit changed_files
		if !t.eligible(p, c) {
			continue
		}
		_, id, _ := strings.Cut(strings.TrimSpace(c.Commit.Message), "\nBatch ")
		if seen[id] {
			continue
		}
		seen[id] = true
		checks, err := a.checks(ctx, prefix+"/commits/"+p.Head.SHA)
		if err != nil {
			return nil, err
		}
		if checks.failed(t, p.Head.SHA) {
			result[id] = tip
		}
	}
	return result, nil
}
