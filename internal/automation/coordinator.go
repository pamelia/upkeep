package automation

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"
)

type commit struct {
	SHA     string
	Tree    struct{ SHA string }
	Parents []struct{ SHA string }
}

func (a api) commit(ctx context.Context, repo, rev string) (commit, error) {
	var c commit
	err := a.request(ctx, "GET", "/repos/"+repo+"/git/commits/"+rev, nil, &c)
	if err == nil && (c.SHA != rev || !commitID.MatchString(c.Tree.SHA)) {
		err = errors.New("invalid commit identity")
	}
	return c, err
}

func (a api) tip(ctx context.Context, t Target) (string, error) {
	var ref struct{ Object struct{ SHA string } }
	err := a.request(ctx, "GET", "/repos/"+t.Repository+"/git/ref/heads/"+t.Branch, nil, &ref)
	if err == nil && !commitID.MatchString(ref.Object.SHA) {
		err = errors.New("missing branch tip")
	}
	return ref.Object.SHA, err
}

func (a api) pull(ctx context.Context, repo string, num int) (pull, error) {
	var p pull
	err := a.request(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d", repo, num), nil, &p)
	if err == nil && p.Number != num {
		err = errors.New("wrong PR number")
	}
	return p, err
}

// GitHub can return the original base SHA even after the target branch
// changes. Use the actual target ref for the comparison, signed history,
// dependency blobs and Flux checks. The final write checks the tip again.
func (a api) currentPull(ctx context.Context, t Target, num int) (pull, error) {
	p, err := a.pull(ctx, t.Repository, num)
	if err != nil || p.Base.Ref != t.Branch || p.Base.Repo.FullName != t.Repository || !commitID.MatchString(p.Base.SHA) {
		return p, err
	}
	p.Base.SHA, err = a.tip(ctx, t)
	return p, err
}

func (r *runner) tick(ctx context.Context) error {
	if r.Frozen != "" {
		return fmt.Errorf("circuit open: %s", r.Frozen)
	}
	if x := r.Active; x != nil {
		if !slices.ContainsFunc(r.Targets, func(t Target) bool { return reflect.DeepEqual(t, x.Target) }) {
			return r.freeze("active target changed")
		}
		if r.now.Sub(x.Started) > 3*time.Hour {
			return r.freeze("observation deadline exceeded")
		}
		client, err := r.app.installation(ctx, x.Target.Repository, r.EnableMerges && r.EnableRecovery)
		if err != nil {
			return err
		}
		return r.observe(ctx, client, x)
	}
	// Rotate after each completed rollout so a busy repository cannot starve the next.
	first := slices.IndexFunc(r.Targets, func(t Target) bool { return t.Repository == r.LastVerified }) + 1
	for i := range r.Targets {
		t := r.Targets[(first+i)%len(r.Targets)]
		if r.EnableMerges && t.ObserveOnly {
			continue
		}
		a, err := r.app.installation(ctx, t.Repository, false)
		if err != nil {
			return err
		}
		var pulls []pull
		if err = a.request(ctx, "GET", "/repos/"+t.Repository+"/pulls?state=open&per_page=100&base="+t.Branch, nil, &pulls); err != nil {
			return err
		}
		slices.SortFunc(pulls, func(a, b pull) int {
			if a.repaired() != b.repaired() {
				if a.repaired() {
					return -1
				}
				return 1
			}
			return a.Number - b.Number
		})
		for _, item := range pulls {
			if t.OnlyPR > 0 && item.Number != t.OnlyPR {
				continue
			}
			if !item.trusted(t.Repository, t.Branch, r.app.slug+"[bot]") {
				continue
			}
			p, err := a.currentPull(ctx, t, item.Number)
			if err != nil {
				return err
			}
			if !p.trusted(t.Repository, t.Branch, r.app.slug+"[bot]") {
				continue
			}
			status, err := a.gate(ctx, t.Repository, p)
			if err != nil {
				return err
			}
			stale := status == "rebase required" && p.repaired()
			if status != "passed" && !stale {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, status)
				// Keep the repair base stable while its refreshed head is being checked.
				if p.repaired() && r.EnableMerges && (status == "pending" || status == "missing or ambiguous gate" || status == "merge blocked") {
					break
				}
				continue
			}
			files, err := a.lineage(ctx, t, p, stale)
			if err != nil {
				return err
			}
			if len(files) == 0 {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "manual review: unverified head")
				continue
			}
			d, ok, err := a.diff(ctx, t, p, files)
			if err != nil {
				return err
			}
			if !ok || slices.Contains(r.Quarantine, d.After) {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "manual review")
				continue
			}
			prev, err := r.preflight(ctx, a, t, p.Base.SHA, d)
			if err != nil {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "preflight blocked")
				continue
			}
			if stale {
				if r.EnableMerges {
					return r.refresh(ctx, t, p)
				}
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "dry run: refresh repair and rerun CI")
				continue
			}
			if !r.EnableMerges {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "dry run: eligible")
				continue
			}
			write, err := r.app.installation(ctx, t.Repository, true)
			if err != nil {
				return err
			}
			head, err := a.commit(ctx, t.Repository, p.Head.SHA)
			if err != nil {
				return err
			}
			return r.promote(ctx, write, &promotion{PreviousImage: prev, Repaired: p.repaired(), Target: t, Diff: d, Number: p.Number, Head: p.Head.SHA, Base: p.Base.SHA, Tree: head.Tree.SHA, Started: r.now})
		}
	}
	return nil
}

func (r *runner) promote(ctx context.Context, a api, x *promotion) error {
	if !r.EnableMerges || x.Target.ObserveOnly || x.Target.OnlyPR > 0 && x.Target.OnlyPR != x.Number || x.Recovery && !r.EnableRecovery {
		return errors.New("writes disabled")
	}
	t := x.Target
	p, err := a.currentPull(ctx, t, x.Number)
	if err != nil {
		return err
	}
	if !p.trusted(t.Repository, t.Branch, r.app.slug+"[bot]") || p.repaired() != x.Repaired || p.Base.SHA != x.Base || p.Head.SHA != x.Head || p.Changed != x.Diff.count() {
		return errors.New("pull request changed")
	}
	status, err := a.gate(ctx, t.Repository, p)
	if err != nil {
		return err
	}
	if status != "passed" {
		r.notice(ctx, t.Repository, p.Number, p.Head.SHA, status)
		return nil
	}
	tip, err := a.tip(ctx, t)
	if err != nil {
		return err
	}
	if tip != x.Base {
		return errors.New("branch advanced")
	}
	p.Title = "chore(deps): update " + x.Diff.subject()
	if x.Recovery {
		p.Title = "revert(deps): restore " + x.Diff.subject()
	}
	r.Active = x
	if err = r.save(); err != nil {
		return err
	}
	x.Merged, err = a.merge(ctx, t.Repository, p)
	if err != nil {
		return err
	}
	r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "merged, awaiting deployment")
	return r.save()
}

// Verify a single-parent squash with exactly the tree that passed CI. The
// merge endpoint pins the PR head but cannot atomically pin the base.
func (r *runner) observe(ctx context.Context, a api, x *promotion) error {
	t := x.Target
	if x.Merged == "" {
		p, err := a.pull(ctx, t.Repository, x.Number)
		if err != nil {
			return err
		}
		if !p.Merged || p.Head.SHA != x.Head || !commitID.MatchString(p.MergeSHA) {
			return r.freeze("merge outcome uncertain")
		}
		x.Merged = p.MergeSHA
	}
	merged, err := a.commit(ctx, t.Repository, x.Merged)
	if err != nil {
		return err
	}
	if len(merged.Parents) != 1 || merged.Parents[0].SHA != x.Base || merged.Tree.SHA != x.Tree {
		return r.freeze("unexpected squash result")
	}
	tip, err := a.tip(ctx, t)
	if err != nil {
		return err
	}
	delivery, tracked := t.delivery(x.Diff)
	if !tracked && tip != x.Merged {
		return r.freeze("branch advanced during verification")
	}
	if !x.Recovering.IsZero() {
		return r.recover(ctx, a, x)
	}
	if x.Diff.CronJob {
		err = r.verifyCronJob(ctx, t, x.Merged, x.Diff, x.Diff.After)
	} else if tracked {
		if x.Deployed == "" {
			return r.advance(ctx, a, x, delivery, tip)
		}
		if tip != x.Deployed {
			return r.freeze("branch advanced after image promotion")
		}
		err = r.workloads(ctx, t, delivery, tip, x.Image, x.Digest)
	} else {
		err = r.verify(ctx, t, x.Merged, x.Diff, x.Diff.After)
	}
	if err == nil {
		if x.HealthySince.IsZero() || r.now.Sub(x.LastHealthy) > 3*time.Minute {
			x.HealthySince = r.now
		}
		x.FailingSince = time.Time{}
		x.LastHealthy = r.now
		if r.now.Sub(x.HealthySince) >= 30*time.Minute {
			r.notice(ctx, t.Repository, x.Number, x.Head, "verified")
			if x.Recovery {
				return r.freeze("recovery verified, review before resuming")
			}
			r.LastVerified = t.Repository
			r.Active = nil
			return nil
		}
		r.notice(ctx, t.Repository, x.Number, x.Head, "observing")
		return nil
	}
	r.notice(ctx, t.Repository, x.Number, x.Head, "deployment pending or unhealthy")
	if x.FailingSince.IsZero() || r.now.Sub(x.LastFailure) > 3*time.Minute {
		x.MissingSignal = false
		x.FailingSince = r.now
	}
	x.LastFailure = r.now
	x.MissingSignal = x.MissingSignal || !errors.Is(err, errUnhealthy)
	x.HealthySince = time.Time{}
	if r.now.Sub(x.FailingSince) < 15*time.Minute {
		return nil
	}
	if !slices.Contains(r.Quarantine, x.Diff.After) {
		r.Quarantine = append(r.Quarantine, x.Diff.After)
	}
	if x.Recovery || !r.EnableRecovery || !r.EnableMerges {
		r.notice(ctx, t.Repository, x.Number, x.Head, "deployment verification failed")
		return r.freeze("deployment verification failed")
	}
	if x.MissingSignal {
		return r.freeze("verification signal unavailable")
	}
	x.Recovering = r.now
	if err = r.save(); err != nil {
		return err
	}
	return r.recover(ctx, a, x)
}

type signedCommit struct {
	SHA    string
	Author struct{ Login string }
	Commit struct {
		Message      string
		Verification struct{ Verified bool }
	}
	Parents []struct{ SHA string }
	Files   []changedFile
}

func (signed signedCommit) trusted(p pull) bool {
	return signed.SHA == p.Head.SHA && signed.Author.Login == p.User.Login && signed.Commit.Verification.Verified &&
		len(signed.Parents) == 1 && signed.Parents[0].SHA == p.Base.SHA
}
