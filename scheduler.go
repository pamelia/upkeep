package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/pamelia/upkeep/internal/automation"
)

const settings = "/settings/config.json"

// Run each command in its own process group. Renovate starts package managers
// and git, so killing just the direct child on a deadline would leak processes.
func bounded(parent context.Context, limit time.Duration, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func logCompletion(logger *slog.Logger, message string, start time.Time, err error) {
	ms := time.Since(start).Milliseconds()
	if err != nil {
		logger.Error(message, "status", "failed", "durationMs", ms, "error", err)
		return
	}
	logger.Info(message, "status", "success", "durationMs", ms)
}

func service(mode string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if mode == "ready" {
		data, err := os.ReadFile("/tmp/reconciled")
		when, e := strconv.ParseInt(string(data), 10, 64)
		if err != nil || e != nil || time.Since(time.Unix(when, 0)) > 5*time.Minute {
			return errors.New("no recent successful reconcile")
		}
		return nil
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if mode == "worker" {
		return worker(ctx, logger.With("component", "worker", "repository", os.Getenv("UPKEEP_REPOSITORY")))
	}
	data, err := os.ReadFile(settings)
	if err != nil {
		return err
	}
	var cfg struct{ Targets []automation.Target }
	if json.Unmarshal(data, &cfg) != nil || len(cfg.Targets) == 0 {
		return errors.New("invalid scheduler settings")
	}
	minute, err := strconv.Atoi(os.Getenv("UPKEEP_SCAN_MINUTE"))
	if err != nil || minute < 0 || minute > 59 {
		return errors.New("invalid UTC scan minute")
	}
	if _, err = automation.LoadApp("/run/app"); err != nil {
		return err
	}
	lock, err := os.OpenFile("/state/scheduler.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("scheduler already active")
	}
	logger = logger.With("component", "coordinator")
	logger.Info("started", "targets", len(cfg.Targets), "scanMinuteUTC", minute)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var last int64 = -1
		every(ctx, 2*time.Second, func(now time.Time) {
			slot := now.Unix() / 120
			if slot == last {
				return
			}
			last = slot
			name, args := "/usr/local/bin/upkeep", []string{"reconcile", settings, "/state"}
			if hook := os.Getenv("UPKEEP_RECONCILE_HOOK"); hook != "" {
				name, args = "/bin/bash", append([]string{hook}, args...)
			}
			start := time.Now()
			err := bounded(ctx, 110*time.Second, name, args...)
			if err == nil {
				err = publish("/tmp/reconciled", strconv.FormatInt(time.Now().Unix(), 10))
			}
			logCompletion(logger, "reconcile completed", start, err)
		})
	}()
	last := make([]int64, len(cfg.Targets))
	renewed := make([]time.Time, len(cfg.Targets))
	queue := os.Getenv("UPKEEP_QUEUE")
	every(ctx, 5*time.Second, func(now time.Time) {
		slot, due := scanSlot(now, minute)
		for i, t := range cfg.Targets {
			scan := due && last[i] != slot
			if !scan && (queue == "" || queue == "off" || now.Sub(renewed[i]) < 40*time.Minute) {
				continue
			}
			dir := fmt.Sprintf("/dispatch/%d", i)
			if err := dispatch(ctx, dir, t.Repository, slot, scan); err != nil {
				logger.Error("dispatch failed", "repository", t.Repository, "error", err)
				continue
			}
			renewed[i] = now
			if scan {
				last[i] = slot
				logger.Info("scan dispatched", "repository", t.Repository, "slot", time.Unix(slot, 0).UTC())
			}
		}
	})
	<-done
	return nil
}

func every(ctx context.Context, interval time.Duration, fn func(time.Time)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		fn(time.Now().UTC())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Preserve the CronJob's five-minute starting deadline, including across UTC hours.
func scanSlot(now time.Time, minute int) (int64, bool) {
	start := now.UTC().Add(-time.Duration(minute) * time.Minute).Truncate(time.Hour).Add(time.Duration(minute) * time.Minute)
	return start.Unix(), now.Sub(start) < 5*time.Minute
}

func publish(path string, value string) error {
	if err := os.WriteFile(path+".new", []byte(value), 0600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// The scheduler is the sole writer to each repository's memory volume.
// A worker only sees its own installation token. Publish the slot last.
func dispatch(parent context.Context, dir, repo string, slot int64, scan bool) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	app, err := automation.LoadApp("/run/app")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "next")
	if err = os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err = app.Prepare(ctx, repo, tmp, os.Getenv("UPKEEP_PROPOSE") == "true"); err != nil {
		return err
	}
	if err = os.Rename(tmp, filepath.Join(dir, "token")); err != nil {
		return err
	}
	if !scan {
		return nil
	}
	return publish(filepath.Join(dir, "slot"), strconv.FormatInt(slot, 10))
}

// claim returns a skip reason, or an empty string on successful reservation.
func claim(dir string, slot int64, now time.Time) (string, error) {
	age := now.Sub(time.Unix(slot, 0))
	if age < 0 || age >= 5*time.Minute {
		return "outside_window", nil
	}
	path := filepath.Join(dir, "last-scan")
	prev, err := os.ReadFile(path)
	if err == nil {
		n, e := strconv.ParseInt(string(prev), 10, 64)
		if e != nil {
			return "", e
		}
		if n >= slot {
			return "already_claimed", nil
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return "", publish(path, strconv.FormatInt(slot, 10))
}

func worker(ctx context.Context, logger *slog.Logger) error {
	var seen string
	var lastQueue int64
	queue := os.Getenv("UPKEEP_QUEUE")
	logger.Info("started", "queue", queue, "propose", os.Getenv("UPKEEP_PROPOSE") == "true")
	every(ctx, 3*time.Second, func(now time.Time) {
		data, err := os.ReadFile("/run/upkeep/slot")
		if os.IsNotExist(err) || (err == nil && string(data) == seen) {
			// Serialize maintenance and hourly discovery in the repository worker.
			// A token refresh alone never starts a new discovery run.
			slot := now.Unix() / 120
			if (queue == "apply" || queue == "preview") && lastQueue != slot {
				if _, err := os.Stat("/run/upkeep/token"); err != nil {
					return
				}
				lastQueue = slot
				name, args := "node", []string{"/opt/upkeep/queue.js"}
				if hook := os.Getenv("UPKEEP_QUEUE_HOOK"); hook != "" {
					name, args = "/bin/bash", []string{hook}
				}
				if err := bounded(ctx, 4*time.Minute, name, args...); err != nil {
					logger.Error("queue maintenance failed", "error", err)
				}
			}
			return
		}
		slot, e := strconv.ParseInt(string(data), 10, 64)
		if err != nil || e != nil {
			logger.Error("invalid scan trigger")
			return
		}
		scan := logger.With("slot", time.Unix(slot, 0).UTC())
		reason, err := claim("/decisions", slot, now)
		if err != nil {
			scan.Error("scan reservation failed", "error", err)
			return
		}
		seen = string(data)
		if reason != "" {
			scan.Info("scan skipped", "reason", reason)
			return
		}
		scan.Info("scan started")
		start := time.Now()
		err = scanWorker(ctx)
		logCompletion(scan, "scan completed", start, err)
	})
	return nil
}

func scanWorker(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	// /tmp is a private emptyDir in each worker. Never reuse a previous
	// Renovate checkout or transition list.
	err := os.RemoveAll("/tmp/renovate")
	if err != nil {
		return err
	}
	if err = os.Remove("/tmp/decisions.jsonl"); err != nil && !os.IsNotExist(err) {
		return err
	}
	if hook := os.Getenv("UPKEEP_PROPOSAL_HOOK"); hook != "" {
		return bounded(ctx, 19*time.Minute, "/bin/bash", hook)
	}
	if os.Getenv("UPKEEP_PROPOSE") != "true" {
		return bounded(ctx, 19*time.Minute, "/usr/local/bin/upkeep", "preview")
	}
	return bounded(ctx, 19*time.Minute, "/usr/local/bin/upkeep", "propose")
}
