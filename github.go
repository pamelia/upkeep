package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"time"

	"github.com/pamelia/upkeep/internal/automation"
)

func github(args []string) error {
	if len(args) == 1 && args[0] == "worker" {
		data, err := os.ReadFile("/run/upkeep/target.json")
		if err != nil {
			return err
		}
		var target automation.GitHubTarget
		if err = json.Unmarshal(data, &target); err != nil {
			return err
		}
		return githubWorker(target)
	}
	if len(args) < 2 || len(args) > 3 || (args[0] != "validate" && args[0] != "prepare") {
		return errors.New("usage: upkeep github validate|prepare CONFIG [OWNER/REPO] or upkeep github worker")
	}
	f, err := os.Open(args[1])
	if err != nil {
		return err
	}
	defer f.Close()
	targets, err := automation.ReadGitHubTargets(f)
	if err != nil {
		return err
	}
	if len(args) == 3 {
		targets = slices.DeleteFunc(targets, func(t automation.GitHubTarget) bool { return t.Repository != args[2] })
		if len(targets) == 0 {
			return errors.New("unknown target")
		}
	}
	if args[0] == "validate" {
		for _, t := range targets {
			fmt.Printf("%s %s UTC %s proposals=%t merges=%t\n", t.Repository, t.Schedule, t.Mode, t.Propose, t.Merge.Enabled)
		}
		return nil
	}
	if len(targets) != 1 {
		return errors.New("select one repository per job")
	}
	keyDir := os.Getenv("CREDENTIALS_DIRECTORY")
	if keyDir == "" {
		keyDir = "/run/app"
	}
	app, err := automation.LoadApp(keyDir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	return app.PrepareGitHub(ctx, targets[0], "/run/upkeep")
}

// The worker has no signing key. Never inherit arbitrary Renovate settings,
// access tokens, hooks or other configuration from the host.
func githubWorker(t automation.GitHubTarget) error {
	if err := t.Validate(); err != nil {
		return err
	}
	tools := map[string][]string{
		"cargo": {"cargo"}, "bun": {"bun"}, "npm": {"npm"}, "gomod": {"go"}, "python": {"python3", "hashin", "poetry", "uv"},
		"helm": {"helm"}, "pnpm": {"pnpm"}, "yarn": {"yarn"}, "nix": {"nix"},
	}
	for _, manager := range t.Ecosystems {
		for _, required := range tools[manager] {
			if _, err := exec.LookPath(required); err != nil {
				return err
			}
		}
	}
	if t.BunNix {
		if _, err := exec.LookPath("bun2nix"); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	mode := "preview"
	if t.Propose {
		mode = "propose"
	}
	cmd := exec.Command(exe, mode)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "GOPROXY=https://proxy.golang.org", "UPKEEP_REPOSITORY=" + t.Repository,
		"UPKEEP_PROPOSE=" + strconv.FormatBool(t.Propose), "UPKEEP_REPAIR=" + t.RepairMode,
		"UPKEEP_BATCH_MODE=" + t.BatchMode, "UPKEEP_GITHUB_POLICY=" + t.PolicyID()}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
