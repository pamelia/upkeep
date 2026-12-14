package automation

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"
)

func (p pull) repaired() bool {
	for _, l := range p.Labels {
		if l.Name == repairLabel {
			return true
		}
	}
	return false
}

func (a api) signed(ctx context.Context, repo, rev string) (signedCommit, error) {
	var c signedCommit
	err := a.request(ctx, "GET", "/repos/"+repo+"/commits/"+rev, nil, &c)
	return c, err
}

func (c signedCommit) authored(sha, bot string) bool {
	return c.SHA == sha && c.Author.Login == bot && c.Commit.Verification.Verified && len(c.Parents) == 1 && commitID.MatchString(c.Parents[0].SHA)
}

// Accept exactly one signed repair on a signed proposal. GitHub's update-branch
// can add a merge commit. In that case prove both parents and the full PR diff
// independently of the identity or signature of the merge commit.
func (a api) lineage(ctx context.Context, t Target, p pull, stale bool) ([]changedFile, error) {
	head, err := a.signed(ctx, t.Repository, p.Head.SHA)
	if err != nil || head.SHA != p.Head.SHA {
		return nil, err
	}
	if !p.repaired() {
		if !stale && head.trusted(p) {
			return head.Files, nil
		}
		return nil, nil
	}
	if !t.CIDriven || p.Changed != 2 {
		return nil, nil
	}
	repair, rev := head, p.Head.SHA
	refreshed := len(head.Parents) == 2
	if refreshed {
		if stale || head.Parents[1].SHA != p.Base.SHA || !commitID.MatchString(head.Parents[0].SHA) {
			return nil, nil
		}
		rev = head.Parents[0].SHA
		repair, err = a.signed(ctx, t.Repository, rev)
		if err != nil {
			return nil, err
		}
	}
	subject, _, _ := strings.Cut(repair.Commit.Message, "\n")
	if !repair.authored(rev, p.User.Login) || subject != repairSubject {
		return nil, nil
	}
	orig := repair.Parents[0].SHA
	proposal, err := a.signed(ctx, t.Repository, orig)
	if err != nil || !proposal.authored(orig, p.User.Login) {
		return nil, err
	}
	base := proposal.Parents[0].SHA
	if !refreshed && (base != p.Base.SHA) != stale {
		return nil, nil
	}
	var files []changedFile
	if err = a.request(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d/files", t.Repository, p.Number), nil, &files); err != nil {
		return nil, err
	}
	if len(files) != 2 || path.Dir(files[0].Filename) != path.Dir(files[1].Filename) {
		return nil, nil
	}
	allowed := map[string]bool{}
	for _, f := range files {
		name := path.Base(f.Filename)
		if f.Status != "modified" || !safePath(f.Filename) || (name != "go.mod" && name != "go.sum") || allowed[f.Filename] {
			return nil, nil
		}
		allowed[f.Filename] = true
	}
	for _, c := range []signedCommit{proposal, repair} {
		if len(c.Files) == 0 {
			return nil, nil
		}
		for _, f := range c.Files {
			if f.Status != "modified" || !allowed[f.Filename] {
				return nil, nil
			}
		}
	}
	for file := range allowed {
		for _, pair := range [][2]string{{base, p.Base.SHA}, {rev, p.Head.SHA}} {
			if pair[0] == pair[1] {
				continue
			}
			old, err := a.file(ctx, t.Repository, file, pair[0])
			if err != nil {
				return nil, err
			}
			newData, err := a.file(ctx, t.Repository, file, pair[1])
			if err != nil || !bytes.Equal(old, newData) {
				return nil, err
			}
		}
	}
	return files, nil
}

func (r *runner) refresh(ctx context.Context, t Target, p pull) error {
	write, err := r.app.installation(ctx, t.Repository, true)
	if err != nil {
		return err
	}
	tip, err := write.tip(ctx, t)
	if err != nil || tip != p.Base.SHA {
		return err
	}
	err = write.request(ctx, "PUT", fmt.Sprintf("/repos/%s/pulls/%d/update-branch", t.Repository, p.Number), map[string]string{"expected_head_sha": p.Head.SHA}, nil)
	if err == nil {
		r.notice(ctx, t.Repository, p.Number, p.Head.SHA, "refreshing repaired proposal")
	}
	return err
}
