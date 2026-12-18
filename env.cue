package cuenv

import "github.com/cuenv/cuenv/schema"

schema.#Project
name: "upkeep"

let t = tasks

// Go and Docker use the host toolchain, module cache and daemon.
#Host: schema.#Task & {hermetic: false}

tasks: {
	fast: schema.#TaskGroup & {
		type: "group"
		vet:  #Host & {command: "go", args: ["vet", "./..."]}
		test: #Host & {command: "go", args: ["test", "-race", "./..."]}
		lint: schema.#Task & {
			let files = ["discover.sh", "check.sh", "test/cuenv.sh", "test/github.sh", "test/ecosystems.sh", "examples/github/run.sh", "scripts/build-runner.sh", "scripts/scan-runner.sh", "scripts/package-automation.sh", "scripts/cuenv", "scripts/check-discovery.sh"]
			command: "shellcheck"
			args:    files
			inputs:  files
			hermetic: passthrough: ["PATH"]
			cache: mode:           "read-write"
		}
	}
	binary: #Host & {
		command: "go"
		env:     {CGO_ENABLED: "0", GOOS: "linux"}
		args:    ["build", "-trimpath", "-o", "upkeep", "."]
	}
	build: #Host & {
		command:   "docker"
		args:      ["build", "--tag", "upkeep:check", "."]
		dependsOn: [t.binary]
	}
	image: schema.#TaskGroup & {
		type:        "group"
		dependsOn:   [t.build]
		integration: #Host & {command: "./check.sh"}
		security: #Host & {
			command: "trivy"
			args: ["image", "--image-src", "docker", "--config", "", "--ignorefile", "", "--scanners", "vuln",
				"--severity", "HIGH,CRITICAL", "--ignore-unfixed", "--no-progress", "--exit-code", "1", "upkeep:check"]
		}
	}
	check: #Host & {
		command:   "./scripts/check-discovery.sh"
		dependsOn: [t.fast, t.image]
	}
}
ci: pipelines: default: tasks: [t.check]
