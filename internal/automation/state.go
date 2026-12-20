package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// All installations share one journal. Persist intent before side effects so
// a lost response never frees the queue or replays a merge on a new head.
type journal struct {
	Repositories map[string]queueState `json:",omitempty"`
	LastVerified string
	Version      int
	Active       *promotion
	Frozen       string
	Quarantine   []string
	LastStatus   map[string]notice
}
type promotion struct {
	// The dependency squash and the resulting deployment commit are distinct.
	Deployed, Digest, PreviousImage, PinHead, PinTree string
	PinPR                                             int
	PinIntent, Repaired                               bool
	Image                                             string
	Target                                            Target
	Diff                                              change
	Number                                            int
	Base, Head, Tree, Merged                          string
	Recovery                                          bool
	Started, HealthySince, LastHealthy, Recovering    time.Time
	FailingSince, LastFailure                         time.Time
	MissingSignal                                     bool
}
type config struct {
	Targets                      []Target
	EnableMerges, EnableRecovery bool
	IndependentQueues            bool
}
type runner struct {
	config
	journal
	app App
	verifier
	dir       string
	now       time.Time
	notifyURL string
	current   string
}

func (r *runner) save() error {
	data, err := json.MarshalIndent(r.snapshot(), "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(r.dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), filepath.Join(r.dir, "state.json")); err != nil {
		return err
	}
	dir, err := os.Open(r.dir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (r *runner) lock() (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(r.dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("another coordinator holds the journal")
	}
	return lock, nil
}

func (r *runner) load() error {
	data, err := os.ReadFile(filepath.Join(r.dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) && !r.EnableMerges {
		r.Version = 1
		return nil
	}
	if err != nil {
		return err
	}
	if json.Unmarshal(data, &r.journal) != nil || (r.Version != 1 && !(r.IndependentQueues && r.Version == 2)) || (r.Version == 1 && r.Repositories != nil) {
		return errors.New("invalid promotion journal")
	}
	return nil
}

func (r *runner) freeze(reason string) error {
	if x := r.Active; x != nil && r.Frozen == "" {
		r.notice(context.Background(), x.Target.Repository, x.Number, x.Head, "frozen: "+reason)
	}
	r.Frozen = reason
	return errors.Join(errors.New(reason), r.save())
}

// Reconcile runs a single bounded tick. A read-only tick initializes storage.
// Enabling writes on an empty or replaced volume fails closed.
func (a App) Reconcile(ctx context.Context, path, dir string) error {
	r := runner{app: a, dir: dir, now: time.Now().UTC(), notifyURL: os.Getenv("UPKEEP_NOTIFY_URL")}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&r.config); err != nil {
		return err
	}
	if len(r.Targets) == 0 || r.EnableRecovery && !r.EnableMerges {
		return errors.New("invalid coordinator configuration")
	}
	seen := map[string]bool{}
	for _, t := range r.Targets {
		key := strings.ToLower(t.Repository)
		if !repositoryName.MatchString(t.Repository) || !objectName.MatchString(t.Branch) || !objectName.MatchString(t.Namespace) || !objectName.MatchString(t.Source) || seen[key] {
			return fmt.Errorf("invalid or duplicate target %q", t.Repository)
		}
		if t.ProposalsOnly && !r.IndependentQueues {
			return errors.New("proposal-only targets require independent queues")
		}
		if err := t.validateDelivery(r.EnableRecovery); err != nil {
			return err
		}
		seen[key] = true
	}
	if r.verifier, err = newVerifier(); err != nil {
		return err
	}
	lock, err := r.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = r.load(); err != nil {
		return err
	}
	if r.IndependentQueues {
		return r.reconcileQueues(ctx)
	}
	if err = r.tick(ctx); err != nil {
		return err
	}
	return r.save()
}
