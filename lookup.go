package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/pamelia/upkeep/internal/automation"
)

// Renovate logs can contain credentials and snippets of source. Project only
// the fields needed to identify candidates, even when a lookup fails.
type update struct {
	Value    string `json:"newValue,omitempty"`
	Version  string `json:"newVersion,omitempty"`
	Digest   string `json:"newDigest,omitempty"`
	Type     string `json:"updateType,omitempty"`
	Breaking bool   `json:"isBreaking,omitempty"`
	Released string `json:"releaseTimestamp,omitempty"`
}

type lookupDependency struct {
	dependency
	Updates  []update   `json:"updates,omitempty"`
	Warnings []struct{} `json:"warnings,omitempty"`
}

type result struct {
	Revision string `json:"revision"`
	Manager  string `json:"manager"`
	Path     string `json:"file"`
	dependency
	Updates    []update `json:"updates,omitempty"`
	Incomplete bool     `json:"incomplete,omitempty"`
}

type summary struct {
	Revision   string `json:"revision"`
	Checked    int    `json:"checked"`
	Available  int    `json:"available"`
	Skipped    int    `json:"skipped"`
	Incomplete int    `json:"incomplete"`
}

func report(r io.Reader, out io.Writer, revision string) error {
	dec := json.NewDecoder(r)
	var packages map[string][]struct {
		Path string             `json:"packageFile"`
		Deps []lookupDependency `json:"deps"`
	}
	for {
		var event struct {
			Message string          `json:"msg"`
			Level   int             `json:"level"`
			Config  json.RawMessage `json:"config"`
		}
		err := dec.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("invalid Renovate event stream")
		}
		if event.Level >= 50 {
			return errors.New("Renovate reported a lookup error")
		}
		if event.Message != "packageFiles with updates" {
			continue
		}
		if packages != nil || json.Unmarshal(event.Config, &packages) != nil {
			return errors.New("ambiguous or malformed lookup result")
		}
	}
	enc := json.NewEncoder(out)
	s := summary{Revision: revision}
	for manager, files := range packages {
		for _, file := range files {
			for _, dep := range file.Deps {
				// Kubernetes API kinds are schema metadata, not packages.
				if dep.Source == "kubernetes-api" && dep.Skipped == "disabled" {
					continue
				}
				entry := result{
					Revision: revision, Manager: manager, Path: file.Path,
					dependency: dep.dependency, Updates: dep.Updates,
					Incomplete: len(dep.Warnings) > 0 || dep.Skipped == "github-token-required",
				}
				switch {
				case entry.Incomplete:
					s.Incomplete++
				case dep.Skipped != "":
					s.Skipped++
				default:
					s.Checked++
				}
				if len(dep.Updates) > 0 {
					s.Available++
				}
				if entry.Incomplete || dep.Skipped != "" || len(dep.Updates) > 0 {
					if err := enc.Encode(entry); err != nil {
						return err
					}
				}
			}
		}
	}
	if err := enc.Encode(s); err != nil {
		return err
	}
	if s.Checked == 0 {
		return errors.New("no dependencies checked successfully")
	}
	return nil
}

// Run only in the credential-free scanner container. The source mount is read-only.
func lookup(dir, revision string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "renovate")
	cmd.Dir = filepath.Clean(dir)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "LOG_LEVEL=debug", "LOG_FORMAT=json",
		"RENOVATE_CONFIG_FILE=/opt/upkeep/lookup.js", "GOPROXY=https://proxy.golang.org"}
	return runReport(cmd, cancel, os.Stdout, revision)
}

// Use one Renovate run for proposals and repair evidence. Only a filtered,
// successful inventory can reach the repair command.
func propose() error {
	if os.Getenv("UPKEEP_PROPOSE") != "true" {
		return errors.New("proposals disabled")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "renovate")
	cmd.Env = append(os.Environ(), "LOG_FORMAT=json", "LOG_LEVEL=debug", "RENOVATE_AUTOMERGE=false", "RENOVATE_CONFIG_FILE=/opt/upkeep/propose.js")
	var inventory bytes.Buffer
	if err := runReport(cmd, cancel, &inventory, ""); err != nil {
		return err
	}
	if _, err := os.Stdout.Write(inventory.Bytes()); err != nil {
		return err
	}
	if os.Getenv("UPKEEP_REPAIR") == "off" {
		return nil
	}
	return automation.Repair(ctx, &inventory, os.Stdout)
}

func runReport(cmd *exec.Cmd, cancel context.CancelFunc, out io.Writer, revision string) error {
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	err = report(pipe, out, revision)
	if err != nil {
		cancel()
	}
	if waitErr := cmd.Wait(); err == nil && waitErr != nil {
		return fmt.Errorf("registry lookup failed: %w", waitErr)
	}
	return err
}
