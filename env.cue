package cuenv

type: "project"
name: "upkeep"

let t = tasks

// Use the checked-out tree, native Go cache and local Docker daemon.
tasks: {
	[string]: hermetic: false
	vet: {
		command: "go"
		args:    ["vet", "./..."]
	}
	test: {
		command: "go"
		args:    ["test", "-race", "./..."]
	}
	lint: {
		command: "shellcheck"
		args:    ["discover.sh", "check.sh", "scripts/cuenv", "scripts/check-discovery.sh"]
	}
	fast: {
		command:   "true"
		dependsOn: [t.vet, t.test, t.lint]
	}
	discover: command: "./scripts/check-discovery.sh"
	build: {
		command: "bash"
		args:    ["-ec", "CGO_ENABLED=0 GOOS=linux go build -trimpath -o upkeep . && docker build --tag upkeep:check ."]
	}
	integration: {
		command:   "./check.sh"
		dependsOn: [t.build]
	}
	security: {
		command: "trivy"
		args: ["image", "--image-src", "docker", "--config", "", "--ignorefile", "", "--scanners", "vuln",
			"--severity", "HIGH,CRITICAL", "--ignore-unfixed", "--no-progress", "--exit-code", "1", "upkeep:check"]
		dependsOn: [t.build]
	}
	check: {
		command:   "true"
		dependsOn: [t.fast, t.discover, t.integration, t.security]
	}
}
ci: pipelines: default: tasks: [t.check]
