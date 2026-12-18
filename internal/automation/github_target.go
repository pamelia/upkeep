package automation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// GitHubTarget deliberately has no Flux identity, probes or recovery options.
// GitOps targets continue to use Target and the persistent journal.
type GitHubTarget struct {
	Security            *SecurityPolicy `yaml:"security" json:",omitempty"`
	Repository          string          `yaml:"repository"`
	Branch              string          `yaml:"branch"`
	Mode                string          `yaml:"mode"`
	Schedule            string          `yaml:"schedule"`
	SplitFailedBatches  bool            `yaml:"splitFailedBatches" json:",omitempty"`
	CompatibilityGroups [][]string      `yaml:"compatibilityGroups" json:",omitempty"`
	BatchMode           string          `yaml:"batchMode"`
	Ecosystems          []string        `yaml:"ecosystems"`
	BunNix              bool            `yaml:"bunNix"`
	RepairMode          string          `yaml:"repairMode"`
	Propose             bool            `yaml:"propose"`
	Merge               struct {
		VerificationChecks []string `yaml:"verificationChecks" json:",omitempty"`
		Enabled            bool     `yaml:"enabled"`
		RequireAllChecks   *bool    `yaml:"requireAllChecks"`
		RequiredChecks     []string `yaml:"requiredChecks"`
		AllowMajor         bool     `yaml:"allowMajor"`
	} `yaml:"merge"`
}

var githubSchedule = regexp.MustCompile(`^([0-9]|[1-5][0-9]) (\*|[0-9]|1[0-9]|2[0-3]) \* \* \*$`)

func (t *GitHubTarget) Validate() error {
	if !repositoryName.MatchString(t.Repository) || !objectName.MatchString(t.Branch) ||
		strings.Contains(t.Branch, "..") || strings.HasSuffix(t.Branch, ".") || strings.HasSuffix(t.Branch, ".lock") {
		return errors.New("expected owner/repository and a simple default branch")
	}
	if t.Mode != "ci" && t.Mode != "propose" {
		return errors.New("expected propose or ci mode (use the automation chart for gitops)")
	}
	if t.Schedule == "" {
		t.Schedule = "17 * * * *"
	}
	if !githubSchedule.MatchString(t.Schedule) {
		return errors.New("expected an hourly or daily UTC schedule")
	}
	if t.BatchMode == "" {
		t.BatchMode = "individual"
	}
	if !slices.Contains([]string{"individual", "per-manifest", "all"}, t.BatchMode) {
		return errors.New("invalid batchMode")
	}
	if t.SplitFailedBatches && (t.BatchMode == "individual" || !t.Merge.Enabled) {
		return errors.New("batch splitting requires grouped updates and CI merges")
	}
	for _, group := range t.CompatibilityGroups {
		if !t.SplitFailedBatches || len(group) < 2 {
			return errors.New("compatibility groups require splitting and at least two package names")
		}
		for i, name := range group {
			if strings.TrimSpace(name) == "" || slices.Contains(group[:i], name) {
				return errors.New("invalid or duplicate compatibility group member")
			}
		}
	}
	if len(t.Ecosystems) == 0 {
		return errors.New("specify at least one ecosystem")
	}
	for i, m := range t.Ecosystems {
		if !slices.Contains([]string{"cargo", "bun", "npm", "gomod", "dockerfile", "github-actions", "python", "terraform", "opentofu", "compose", "helm", "pnpm", "yarn", "nix", "cue", "cuenv"}, m) || slices.Contains(t.Ecosystems[:i], m) {
			return fmt.Errorf("unknown or duplicate ecosystem %q", m)
		}
	}
	if t.Security != nil {
		if err := t.Security.validate(*t); err != nil {
			return err
		}
	}
	if t.BunNix && !slices.Contains(t.Ecosystems, "bun") {
		return errors.New("bunNix requires bun")
	}
	if t.RepairMode == "" {
		t.RepairMode = "off"
	}
	if t.RepairMode != "off" && (!t.Propose || !slices.Contains(t.Ecosystems, "gomod") || !slices.Contains([]string{"preview", "propose"}, t.RepairMode)) {
		return errors.New("repairs require gomod and proposal permission")
	}
	if t.Merge.Enabled && (t.Mode != "ci" || !t.Propose) {
		return errors.New("merges require ci mode and propose: true")
	}
	if len(t.Merge.RequiredChecks) == 0 {
		t.Merge.RequiredChecks = []string{"upgrade-gate"}
	}
	for i, n := range t.Merge.VerificationChecks {
		if !t.Merge.Enabled || strings.TrimSpace(n) == "" || slices.Contains(t.Merge.VerificationChecks[:i], n) {
			return errors.New("verification checks require enabled merges and unique names")
		}
	}
	for i, n := range t.Merge.RequiredChecks {
		if strings.TrimSpace(n) == "" || slices.Contains(t.Merge.RequiredChecks[:i], n) {
			return errors.New("empty or duplicate required check")
		}
	}
	return nil
}

// Decode the whole document before making any request, even for one selected target.
func ReadGitHubTargets(in io.Reader) ([]GitHubTarget, error) {
	var cfg struct {
		Targets []GitHubTarget `yaml:"targets"`
	}
	d := yaml.NewDecoder(in)
	d.KnownFields(true)
	if err := d.Decode(&cfg); err != nil {
		return nil, err
	}
	if len(cfg.Targets) == 0 || d.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected one document with targets")
	}
	seen := map[string]bool{}
	for i := range cfg.Targets {
		t := &cfg.Targets[i]
		if err := t.Validate(); err != nil {
			return nil, fmt.Errorf("target %d: %w", i, err)
		}
		key := strings.ToLower(t.Repository)
		if seen[key] {
			return nil, errors.New("duplicate target")
		}
		seen[key] = true
	}
	return cfg.Targets, nil
}

// The signed commit records the policy under which Renovate classified the
// entire batch. A changed policy cannot retroactively approve an existing PR.
func (t GitHubTarget) PolicyID() string {
	data, _ := json.Marshal(t)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (a App) PrepareGitHub(ctx context.Context, t GitHubTarget, dir string) error {
	if err := t.Validate(); err != nil {
		return err
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		return errors.New("expected an empty private worker directory")
	}
	workflows := slices.Contains(t.Ecosystems, "github-actions")
	read, err := a.installation(ctx, t.Repository, false)
	if err != nil {
		return err
	}
	var repo struct {
		Default string `json:"default_branch"`
	}
	if err = read.request(ctx, "GET", "/repos/"+t.Repository, nil, &repo); err != nil {
		return err
	}
	if repo.Default != t.Branch {
		return errors.New("target branch must match the GitHub default branch")
	}
	files := map[string]string{}
	if t.Security != nil && t.Security.ExpediteAlerts {
		fixes, err := a.fixes(ctx, t.Repository)
		if err != nil {
			return err
		}
		data, err := json.Marshal(fixes)
		if err != nil {
			return err
		}
		files["fixes.json"] = string(data)
	}
	if t.Merge.Enabled {
		if err = a.mergeOne(ctx, read, t); err != nil {
			return err
		}
	}
	auth, err := a.scoped(ctx, t.Repository, t.Propose, true, workflows)
	if err != nil {
		return err
	}
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	files["token"], files["bot"], files["target.json"] = auth.token, a.slug+"[bot]", string(data)
	if t.SplitFailedBatches {
		failed, err := read.failedBatches(ctx, t, files["bot"])
		if err != nil {
			return err
		}
		evidence, err := json.Marshal(failed)
		if err != nil {
			return err
		}
		files["failed.json"] = string(evidence)
	}
	for name, contents := range files {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(contents)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}
