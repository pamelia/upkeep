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

func (r *runner) tick(ctx context.Context) error {
	if r.Frozen != "" {
		return fmt.Errorf("circuit open: %s", r.Frozen)
	}
	if x := r.Active; x != nil {
		if !slices.ContainsFunc(r.Targets, func(t Target) bool { return reflect.DeepEqual(t, x.Target) }) {
			return r.freeze("active target changed")
		}
		client, err := r.app.installation(ctx, x.Target.Repository, r.EnableMerges && r.EnableRecovery)
		if err != nil {
			return err
		}
		return r.observe(ctx, client, x)
	}
	for _, t := range r.Targets {
		a, err := r.app.installation(ctx, t.Repository, false)
		if err != nil {
			return err
		}
		var pulls []pull
		if err = a.request(ctx, "GET", "/repos/"+t.Repository+"/pulls?state=open&per_page=100&base="+t.Branch, nil, &pulls); err != nil {
			return err
		}
		for _, item := range pulls {
			if !item.trusted(t.Repository, t.Branch, r.app.slug+"[bot]") {
				continue
			}
			p, err := a.pull(ctx, t.Repository, item.Number)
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
			if status != "passed" {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, status)
				continue
			}
			// A bot-authored PR can still be edited by another contributor.
			var signed signedCommit
			if err := a.request(ctx, "GET", "/repos/"+t.Repository+"/commits/"+p.Head.SHA, nil, &signed); err != nil {
				return err
			}
			if !signed.trusted(p) {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "manual review: unverified head")
				continue
			}

			d, ok, err := a.diff(ctx, t, p, signed.Files)
			if err != nil {
				return err
			}
			if !ok || slices.Contains(r.Quarantine, d.After) {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "manual review")
				continue
			}
			if err = r.verify(ctx, t, p.Base.SHA, d, d.Before); err != nil {
				r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "preflight blocked")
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
			return r.promote(ctx, write, &promotion{Target: t, Diff: d, Number: p.Number, Head: p.Head.SHA, Base: p.Base.SHA, Tree: head.Tree.SHA, Started: r.now})
		}
	}
	return nil
}

func (r *runner) promote(ctx context.Context, a api, x *promotion) error {
	if !r.EnableMerges || x.Recovery && !r.EnableRecovery {
		return errors.New("writes disabled")
	}
	t := x.Target
	p, err := a.pull(ctx, t.Repository, x.Number)
	if err != nil {
		return err
	}
	if !p.trusted(t.Repository, t.Branch, r.app.slug+"[bot]") || p.Base.SHA != x.Base || p.Head.SHA != x.Head || p.Changed != x.Diff.count() {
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
	if tip != x.Merged {
		return r.freeze("branch advanced during verification")
	}
	if r.now.Sub(x.Started) > 3*time.Hour {
		return r.freeze("observation deadline exceeded")
	}
	if !x.Recovering.IsZero() {
		return r.recover(ctx, a, x)
	}
	if err = r.verify(ctx, t, x.Merged, x.Diff, x.Diff.After); err == nil {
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
	SHA     string
	Author  struct{ Login string }
	Commit  struct{ Verification struct{ Verified bool } }
	Parents []struct{ SHA string }
	Files   []changedFile
}

func (signed signedCommit) trusted(p pull) bool {
	return signed.SHA == p.Head.SHA && signed.Author.Login == p.User.Login && signed.Commit.Verification.Verified &&
		len(signed.Parents) == 1 && signed.Parents[0].SHA == p.Base.SHA
}
