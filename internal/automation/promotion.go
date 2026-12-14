package automation

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

var errBuilding = errors.New("image build pending")

// Keep the queue occupied until the build and its one permitted follow-up
// commit are identified. The health window starts only after this step.
func (r *runner) advance(ctx context.Context, a api, x *promotion, d Delivery, tip string) error {
	t := x.Target
	if r.now.Sub(x.Started) > time.Hour {
		return r.freeze("image promotion timed out")
	}
	if d.Automation == "" && tip != x.Merged && !x.PinIntent {
		return r.freeze("unexpected change before digest promotion")
	}
	if x.Digest == "" {
		digest, err := a.published(ctx, t, d, x.Merged)
		if errors.Is(err, errBuilding) {
			return nil
		}
		if err != nil {
			return r.freeze("image publication could not be verified")
		}
		x.Digest = digest
		if err = r.save(); err != nil {
			return err
		}
	}
	if d.Automation != "" {
		if tip == x.Merged {
			return nil
		}
		image, err := r.writer(ctx, t, d, tip, x.Merged)
		if err != nil {
			// A Git push may be visible just before the controller updates status.
			c, err := a.commit(ctx, t.Repository, tip)
			if err != nil {
				return err
			}
			if len(c.Parents) != 1 || c.Parents[0].SHA != x.Merged {
				return r.freeze("unexpected branch movement")
			}
			return nil
		}
		if err = a.writeback(ctx, t, d, x.Merged, tip, x.PreviousImage, image); err != nil {
			return r.freeze("unexpected Flux image update")
		}
		x.Image = image
	} else {
		x.Image = d.Image + "@" + x.Digest
		if x.Image == x.PreviousImage {
			return r.freeze("publisher reused the previous digest")
		}
		if !x.PinIntent {
			if !r.EnableMerges || t.ObserveOnly {
				return nil
			}
			return r.pin(ctx, a, x, d)
		}
		p, err := a.pull(ctx, t.Repository, x.PinPR)
		if err != nil {
			return err
		}
		if !p.Merged || p.Head.SHA != x.PinHead || p.MergeSHA != tip {
			return r.freeze("digest merge outcome uncertain")
		}
		c, err := a.commit(ctx, t.Repository, tip)
		if err != nil {
			return err
		}
		if len(c.Parents) != 1 || c.Parents[0].SHA != x.Merged || c.Tree.SHA != x.PinTree {
			return r.freeze("unexpected digest squash")
		}
	}
	x.Deployed = tip
	r.notice(ctx, t.Repository, x.Number, x.Head, "image promoted")
	return r.save()
}

// The deterministic branch and expected parent make retries after a lost
// create response safe. Never overwrite an existing ref.
func (r *runner) pin(ctx context.Context, a api, x *promotion, d Delivery) error {
	t := x.Target
	prefix := "/repos/" + t.Repository
	branch := "mp/upkeep-deploy/" + x.Merged
	title := "chore(deploy): promote verified application image"
	body := fmt.Sprintf("Pin the image published for #%d at %s.", x.Number, x.Merged)
	bot := r.app.slug + "[bot]"
	write, err := r.app.installation(ctx, t.Repository, true)
	if err != nil {
		return err
	}
	if x.PinPR == 0 {
		owner, _, _ := strings.Cut(t.Repository, "/")
		var prs []pull
		if err = a.request(ctx, "GET", prefix+"/pulls?state=all&head="+url.QueryEscape(owner+":"+branch), nil, &prs); err != nil {
			return err
		}
		if len(prs) > 1 {
			return r.freeze("ambiguous digest PR")
		}
		if len(prs) == 0 {
			var refs []struct {
				Ref    string
				Object struct{ SHA string }
			}
			if err = a.request(ctx, "GET", prefix+"/git/matching-refs/heads/"+branch, nil, &refs); err != nil {
				return err
			}
			rev := x.Merged
			if len(refs) == 0 {
				if err = write.request(ctx, "POST", prefix+"/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": rev}, nil); err != nil {
					return err
				}
			} else if len(refs) == 1 && refs[0].Ref == "refs/heads/"+branch && commitID.MatchString(refs[0].Object.SHA) {
				rev = refs[0].Object.SHA
			} else {
				return r.freeze("unexpected promotion branch")
			}
			if rev == x.Merged {
				file := d.Manifests[0]
				data, err := a.file(ctx, t.Repository, file, x.Merged)
				if err != nil {
					return err
				}
				ref, err := d.reference(data)
				if err != nil || ref != x.PreviousImage {
					return r.freeze("digest baseline changed")
				}
				files := map[string][]byte{file: []byte(strings.Replace(string(data), ref, x.Image, 1))}
				rev, err = write.createCommit(ctx, t.Repository, branch, rev, files, title, body)
				if err != nil {
					return err
				}
			}
			if err = a.writeback(ctx, t, d, x.Merged, rev, x.PreviousImage, x.Image); err != nil {
				return r.freeze("untrusted promotion branch")
			}
			var created pull
			if err = write.request(ctx, "POST", prefix+"/pulls", map[string]string{"title": title, "body": body, "head": branch, "base": t.Branch}, &created); err != nil {
				return err
			}
			x.PinPR = created.Number
			r.notice(ctx, t.Repository, x.Number, x.Head, fmt.Sprintf("awaiting digest PR #%d", x.PinPR))
			return r.save()
		}
		x.PinPR = prs[0].Number
	}
	p, err := a.pull(ctx, t.Repository, x.PinPR)
	if err != nil {
		return err
	}
	if !p.owned(t.Repository, t.Branch, bot) || p.Head.Ref != branch || p.Base.SHA != x.Merged || p.Changed != 1 || p.Title != title {
		return r.freeze("untrusted digest PR")
	}
	head, err := a.signed(ctx, t.Repository, p.Head.SHA)
	if err != nil {
		return err
	}
	if !head.trusted(p) || a.writeback(ctx, t, d, x.Merged, p.Head.SHA, x.PreviousImage, x.Image) != nil {
		return r.freeze("untrusted digest commit")
	}
	status, err := a.gate(ctx, t.Repository, p)
	if err != nil {
		return err
	}
	if strings.HasPrefix(status, "gate: ") || status == "untrusted gate" {
		return r.freeze("digest CI rejected")
	}
	if status != "passed" {
		return nil
	}
	c, err := a.commit(ctx, t.Repository, p.Head.SHA)
	if err != nil {
		return err
	}
	tip, err := a.tip(ctx, t)
	if err != nil {
		return err
	}
	if tip != x.Merged {
		return r.freeze("branch advanced before digest merge")
	}
	x.PinIntent, x.PinHead, x.PinTree = true, p.Head.SHA, c.Tree.SHA
	if err = r.save(); err != nil {
		return err
	}
	_, err = write.merge(ctx, t.Repository, p)
	return err
}
