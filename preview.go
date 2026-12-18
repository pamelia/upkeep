package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// Renovate logs complete source and credentials at debug level. Only project
// branch, path and dependency metadata, never errors, command output or blobs.
type proposal struct {
	Repository string          `json:"repository"`
	Branch     string          `json:"branch"`
	Changes    []plannedUpdate `json:"updates"`
	Files      []string        `json:"files,omitempty"`
	Status     string          `json:"status"`
	CI         string          `json:"ci"`
	Reason     string          `json:"reason,omitempty"`
}
type plannedUpdate struct {
	Package string `json:"package"`
	File    string `json:"file"`
	From    string `json:"from"`
	To      string `json:"to"`
}
type previewSummary struct {
	Repository string `json:"repository"`
	Proposed   int    `json:"wouldPropose"`
	Blocked    int    `json:"blocked"`
	Held       int    `json:"held"`
	Warnings   int    `json:"warnings"`
}

type candidate struct {
	BranchName, NewValue, NewVersion, NewDigest, UpdateType string
}
type plannedDependency struct {
	DepName, Datasource, CurrentValue, CurrentVersion, LockedVersion, CurrentDigest string
	Updates                                                                         []candidate
}
type packageFile struct {
	PackageFile string
	Deps        []plannedDependency
}

func (dep plannedDependency) change(file string, u candidate) plannedUpdate {
	from, to := dep.LockedVersion, u.NewVersion
	if from == "" {
		from = dep.CurrentVersion
	}
	if from == "" || dep.Datasource == "docker" || dep.Datasource == "terraform-provider" {
		from = dep.CurrentValue
	}
	if to == "" || dep.Datasource == "docker" || dep.Datasource == "terraform-provider" {
		to = u.NewValue
	}
	if u.UpdateType == "digest" && u.NewDigest != "" {
		from, to = dep.CurrentDigest, u.NewDigest
	}
	return plannedUpdate{dep.DepName, file, from, to}
}

func (f packageFile) addTo(branches map[string]*proposal, repo string) bool {
	for _, dep := range f.Deps {
		for _, u := range dep.Updates {
			if !strings.HasPrefix(u.BranchName, "mp/upkeep/") || dep.DepName == "" || f.PackageFile == "" {
				return false
			}
			p := branches[u.BranchName]
			if p == nil {
				p = &proposal{Repository: repo, Branch: u.BranchName, Status: "held", CI: "not-run"}
				branches[u.BranchName] = p
			}
			p.Changes = append(p.Changes, dep.change(f.PackageFile, u))
		}
	}
	return true
}

func plans(input io.Reader, repo string) ([]*proposal, previewSummary, error) {
	dec := json.NewDecoder(input)
	summary := previewSummary{Repository: repo}
	var result []*proposal
	branches := map[string]*proposal{}
	inventory, done := false, false
	invalid := errors.New("incomplete or inconsistent Renovate preview")
	for {
		var event struct {
			Msg, Branch, BranchName, Result, Cuenv string
			Level                                  int
			Config                                 json.RawMessage
			Files                                  []struct{ Path string }
		}
		err := dec.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || event.Level >= 50 {
			return nil, summary, invalid
		}
		if event.Level >= 40 {
			summary.Warnings++
		}
		if event.Msg == "Repository finished" {
			if done || event.Result != "done" {
				return nil, summary, invalid
			}
			done = true
		}
		if event.Msg == "packageFiles with updates" {
			var packages map[string][]packageFile
			if inventory || json.Unmarshal(event.Config, &packages) != nil || len(packages) == 0 {
				return nil, summary, invalid
			}
			inventory = true
			for _, files := range packages {
				for _, file := range files {
					if !file.addTo(branches, repo) {
						return nil, summary, invalid
					}
				}
			}
		}
		switch {
		case event.Msg == "Upkeep cuenv preflight":
			p := branches[event.BranchName]
			if p == nil {
				return nil, summary, invalid
			}
			switch event.Cuenv {
			case "failed", "retry":
				p.Status, p.Reason = "blocked", "cuenv-"+event.Cuenv
			case "ready":
			default:
				return nil, summary, invalid
			}
		case strings.HasPrefix(event.Msg, "DRY-RUN: Would commit files to branch ") && len(event.Files) > 0:
			p := branches[event.BranchName]
			if p == nil || len(p.Files) != 0 {
				return nil, summary, invalid
			}
			for _, f := range event.Files {
				if f.Path == "" {
					return nil, summary, invalid
				}
				p.Files = append(p.Files, f.Path)
			}
			if p.Status != "blocked" {
				p.Status = "would-propose"
			}
		case event.Msg == "lock file error", event.Msg == "Failed to update go.sum", strings.Contains(event.Msg, "raise PR with lock file errors"), strings.HasPrefix(event.Msg, "lock file failed"):
			p := branches[event.Branch]
			if p == nil {
				return nil, summary, invalid
			}
			p.Status = "blocked"
			p.Reason = "artifact-update-failed"
		}
	}
	if !inventory || !done {
		return nil, summary, invalid
	}
	for _, p := range branches {
		result = append(result, p)
	}
	slices.SortFunc(result, func(a, b *proposal) int { return strings.Compare(a.Branch, b.Branch) })
	for _, p := range result {
		// Renovate can emit go.mod twice, once from the edit and again
		// from go mod tidy. The resulting commit has one blob per path.
		slices.Sort(p.Files)
		p.Files = slices.Compact(p.Files)
		slices.SortFunc(p.Changes, func(a, b plannedUpdate) int {
			if a.File != b.File {
				return strings.Compare(a.File, b.File)
			}
			return strings.Compare(a.Package, b.Package)
		})
		switch p.Status {
		case "would-propose":
			summary.Proposed++
		case "blocked":
			summary.Blocked++
		case "held":
			summary.Held++
			p.Reason = "no-commit-prepared"
		}
	}
	return result, summary, nil
}

func preview() error {
	repo := os.Getenv("UPKEEP_REPOSITORY")
	if repo == "" || os.Getenv("UPKEEP_PROPOSE") == "true" {
		return errors.New("preview requires a repository and read-only mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 19*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "renovate")
	// No inherited Renovate options or debug output on stderr. The optional
	// config override is used by the network-isolated integration fixture.
	config := os.Getenv("RENOVATE_CONFIG_FILE")
	if config == "" {
		config = "/opt/upkeep/propose.js"
	}
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "LOG_LEVEL=debug", "LOG_FORMAT=json",
		"GOPROXY=https://proxy.golang.org", "UPKEEP_REPOSITORY=" + repo,
		"UPKEEP_GITHUB_POLICY=" + os.Getenv("UPKEEP_GITHUB_POLICY"),
		"UPKEEP_BATCH_MODE=" + os.Getenv("UPKEEP_BATCH_MODE"),
		"UPKEEP_CUENV_PREFLIGHT=" + os.Getenv("UPKEEP_CUENV_PREFLIGHT"),
		"UPKEEP_CONTINUOUS=" + os.Getenv("UPKEEP_CONTINUOUS"), "UPKEEP_PROPOSE=false", "RENOVATE_DRY_RUN=full", "RENOVATE_CONFIG_FILE=" + config,
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	rows, summary, err := plans(pipe, repo)
	if err != nil {
		cancel()
	}
	if waitErr := cmd.Wait(); err != nil {
		return err
	} else if waitErr != nil {
		return fmt.Errorf("preview failed: %w", waitErr)
	}
	enc := json.NewEncoder(os.Stdout)
	for _, p := range rows {
		if err := enc.Encode(p); err != nil {
			return err
		}
	}
	return enc.Encode(summary)
}
