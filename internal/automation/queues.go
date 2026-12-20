package automation

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// A single lock still serializes journal updates. Each repository can have
// one deployment under observation while a different repository advances.
type queueState struct {
	Active *promotion
	Frozen string
}

func (r *runner) snapshot() journal {
	j := r.journal
	if r.current != "" {
		j.Repositories[r.current] = queueState{r.Active, r.Frozen}
		j.Active = nil
		j.Frozen = ""
	}
	return j
}

func (r *runner) split() error {
	if r.EnableRecovery {
		return errors.New("independent queues require recovery disabled")
	}
	promotable := map[string]bool{}
	owners := map[string]string{}
	for _, t := range r.Targets {
		// Keep the journal slot, but refuse to strand an active or frozen rollout.
		promotable[t.Repository] = !t.ProposalsOnly
		if t.ProposalsOnly {
			continue
		}
		if !t.mapped() {
			return errors.New("independent queues require mapped deliveries")
		}
		keys := []string{"source/" + t.Namespace + "/" + t.Source}
		for _, j := range t.CronJobs {
			keys = append(keys, "cronjob/"+j.Namespace+"/"+j.Name)
		}
		for _, d := range t.Deliveries {
			keys = append(keys, "image/"+d.Image)
			for name := range d.Deployments {
				keys = append(keys, "workload/"+d.Namespace+"/"+name)
			}
			if d.APIService != "" {
				keys = append(keys, "api/"+d.APIService)
			}
		}
		for _, k := range keys {
			if other, ok := owners[k]; ok && other != t.Repository {
				return fmt.Errorf("shared promotion target %s", k)
			}
			owners[k] = t.Repository
		}
	}
	if r.Version == 1 {
		if r.Frozen != "" || r.Repositories != nil {
			return errors.New("resolve the shared freeze before migration")
		}
		queues := make(map[string]queueState)
		if x := r.Active; x != nil {
			if !promotable[x.Target.Repository] {
				return errors.New("missing active target")
			}
			for _, t := range r.Targets {
				if t.Repository == x.Target.Repository && !reflect.DeepEqual(t, x.Target) {
					return errors.New("active target changed during migration")
				}
			}
			queues[x.Target.Repository] = queueState{Active: x}
		}
		for repo := range promotable {
			if _, ok := queues[repo]; !ok {
				queues[repo] = queueState{}
			}
		}
		r.Repositories = queues
		r.Active = nil
		r.Version = 2 // Older binaries refuse this journal instead of ignoring pending merges.
		return r.save()
	}
	if r.Version != 2 || r.Repositories == nil || r.Active != nil || r.Frozen != "" {
		return errors.New("invalid queue journal")
	}
	for repo, q := range r.Repositories {
		if q.Active != nil && q.Active.Target.Repository != repo || !promotable[repo] && (q.Active != nil || q.Frozen != "") {
			return errors.New("missing or mismatched active repository")
		}
	}
	return nil
}

func (r *runner) reconcileQueues(ctx context.Context) error {
	if err := r.split(); err != nil {
		return err
	}
	targets := r.Targets
	defer func() { r.Targets = targets }()
	// Proposal workers still need every target in scheduler order. Only
	// repositories eligible for promotion share the reconciliation budget.
	var promotions []Target
	for _, t := range targets {
		if !t.ProposalsOnly {
			promotions = append(promotions, t)
		}
	}
	var result error
	for i, t := range promotions {
		if ctx.Err() != nil {
			return errors.Join(result, ctx.Err())
		}
		q := r.Repositories[t.Repository]
		// A persisted freeze is operator state. Keep the controller ready
		// for the other repositories after reporting the initial error.
		if q.Frozen != "" {
			continue
		}
		r.Targets = []Target{t}
		r.current = t.Repository
		r.Active, r.Frozen = q.Active, q.Frozen
		// tick also saves intent before each irreversible request.
		// Reserve time for later targets even during a provider outage.
		budget := ctx
		if deadline, ok := ctx.Deadline(); ok {
			var cancel context.CancelFunc
			budget, cancel = context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(promotions)-i))
			defer cancel()
		}
		err := r.tick(budget)
		if saveErr := r.save(); saveErr != nil {
			return errors.Join(result, err, saveErr)
		}
		r.current, r.Active, r.Frozen = "", nil, ""
		if err != nil {
			result = errors.Join(result, fmt.Errorf("%s: %w", t.Repository, err))
		}
	}
	return result
}
