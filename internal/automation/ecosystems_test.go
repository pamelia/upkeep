package automation

import "testing"

func TestEcosystemScope(t *testing.T) {
	for ecosystem, paths := range map[string][]string{
		"python":    {"app/pyproject.toml", "requirements.txt", "dev-requirements.txt", "uv.lock", "poetry.lock"},
		"opentofu":  {"infra/main.tofu", "infra/.terraform.lock.hcl"},
		"terraform": {"main.tf", ".terraform.lock.hcl"},
		"compose":   {"docker-compose.yml", "deploy/compose.prod.yaml"},
		"helm":      {"Chart.yaml", "Chart.lock", "app/values.yaml"},
		"yarn":      {"web/package.json", "web/yarn.lock"},
		"pnpm":      {"pnpm-lock.yaml", "pnpm-workspace.yaml"},
		"nix":       {"flake.lock", "flake.nix"},
		"cue":       {"foo/cue.mod/module.cue"},
		"cuenv":     {"cue.mod/module.cue"},
	} {
		target := GitHubTarget{Repository: repo, Branch: "main", Mode: "ci", Ecosystems: []string{ecosystem}}
		if err := target.Validate(); err != nil {
			t.Fatal(err)
		}
		for _, p := range paths {
			if !target.supports(p) {
				t.Errorf("%s refused %s", ecosystem, p)
			}
		}
		for _, p := range []string{"scripts/run.sh", "app/.secrets/values.yaml", "../.terraform.lock.hcl", "infra/.git/.terraform.lock.hcl", "app/main.tf.sops.tf", "main.tfvars", "evil/compose.yml.sh", "module.cue", "cuenv.lock", "/flake.lock", "package-lock.json"} {
			if target.supports(p) {
				t.Errorf("%s accepted %s", ecosystem, p)
			}
		}
	}
}
