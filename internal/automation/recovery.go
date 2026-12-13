package automation

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Recovery never force-pushes. Reuse an existing recovery PR only if its
// entire tree and parent still match the exact pre-upgrade snapshot.
func (r *runner) recover(ctx context.Context, a api, x *promotion) error {
	if !r.EnableMerges || !r.EnableRecovery || x.Recovery {
		return r.freeze("recovery disabled or already attempted")
	}
	if r.now.Sub(x.Recovering) > time.Hour {
		return r.freeze("recovery timed out")
	}
	t := x.Target
	prefix := "/repos/" + t.Repository
	original, err := a.commit(ctx, t.Repository, x.Base)
	if err != nil {
		return err
	}
	branch := "mp/upkeep/revert-" + x.Merged
	owner, _, _ := strings.Cut(t.Repository, "/")
	var existing []pull
	if err = a.request(ctx, "GET", prefix+"/pulls?state=all&head="+url.QueryEscape(owner+":"+branch), nil, &existing); err != nil {
		return err
	}
	if len(existing) > 1 {
		return r.freeze("ambiguous recovery pull requests")
	}
	if len(existing) == 0 {
		// A previous create may have stopped between the ref and PR requests.
		var refs []struct {
			Ref    string
			Object struct{ SHA string }
		}
		if err = a.request(ctx, "GET", prefix+"/git/matching-refs/heads/"+branch, nil, &refs); err != nil {
			return err
		}
		title := "revert(deps): restore " + x.Diff.Name + " container image"
		if len(refs) == 0 {
			var c commit
			body := map[string]any{"tree": original.Tree.SHA, "parents": []string{x.Merged}, "message": title}
			if err = a.request(ctx, "POST", prefix+"/git/commits", body, &c); err != nil {
				return err
			}
			if !commitID.MatchString(c.SHA) {
				return r.freeze("invalid recovery commit")
			}
			if err = a.request(ctx, "POST", prefix+"/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": c.SHA}, nil); err != nil {
				return err
			}
		} else {
			if len(refs) != 1 || refs[0].Ref != "refs/heads/"+branch || !commitID.MatchString(refs[0].Object.SHA) {
				return r.freeze("unexpected recovery branch")
			}
			c, err := a.commit(ctx, t.Repository, refs[0].Object.SHA)
			if err != nil {
				return err
			}
			if len(c.Parents) != 1 || c.Parents[0].SHA != x.Merged || c.Tree.SHA != original.Tree.SHA {
				return r.freeze("unexpected recovery branch contents")
			}
		}
		body := map[string]string{"title": title, "base": t.Branch, "head": branch, "body": fmt.Sprintf("Restore the previous image after deployment verification failed for #%d.", x.Number)}
		return a.request(ctx, "POST", prefix+"/pulls", body, nil)
	}
	p, err := a.pull(ctx, t.Repository, existing[0].Number)
	if err != nil {
		return err
	}
	if !p.trusted(t.Repository, t.Branch, r.app.slug+"[bot]") || p.Base.SHA != x.Merged || p.Head.Ref != branch {
		return r.freeze("untrusted recovery pull request")
	}
	head, err := a.commit(ctx, t.Repository, p.Head.SHA)
	if err != nil {
		return err
	}
	if len(head.Parents) != 1 || head.Parents[0].SHA != x.Merged || head.Tree.SHA != original.Tree.SHA {
		return r.freeze("recovery diff changed")
	}
	d := x.Diff
	d.Before, d.After = d.After, d.Before
	return r.promote(ctx, a, &promotion{Target: t, Diff: d, Number: p.Number, Head: p.Head.SHA, Base: x.Merged, Tree: head.Tree.SHA, Recovery: true, Started: r.now})
}
