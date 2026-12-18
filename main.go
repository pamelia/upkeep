// Command upkeep turns Renovate extraction events into a deterministic inventory.
// Only emit dependency metadata. Logs may include source text or other private data.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/pamelia/upkeep/internal/automation"
	"github.com/pamelia/upkeep/internal/verification"
)

type dependency struct {
	Name    string `json:"depName"`
	Type    string `json:"depType,omitempty"`
	Source  string `json:"datasource,omitempty"`
	Version string `json:"currentValue,omitempty"`
	Digest  string `json:"currentDigest,omitempty"`
	Skipped string `json:"skipReason,omitempty"`
}

type file struct {
	Path         string       `json:"packageFile"`
	Dependencies []dependency `json:"deps"`
}

type inventory struct {
	Revision string            `json:"revision"`
	Files    map[string][]file `json:"managers"`
}

func extract(r io.Reader, revision string) (inventory, error) {
	result := inventory{Revision: revision}
	decoder := json.NewDecoder(r)
	for {
		var event struct {
			Message  string            `json:"msg"`
			Level    int               `json:"level"`
			Packages map[string][]file `json:"packageFiles"`
		}
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return inventory{}, fmt.Errorf("decode extraction event: %w", err)
		}
		if event.Level >= 50 {
			return inventory{}, errors.New("Renovate reported an error")
		}
		if event.Message != "Extracted dependencies" {
			continue
		}
		if result.Files != nil {
			return inventory{}, errors.New("expected a single repository")
		}
		result.Files = event.Packages
	}
	if len(result.Files) == 0 {
		return inventory{}, errors.New("no dependency inventory found")
	}
	return result, nil
}

func run(args []string) error {
	if len(args) == 1 {
		switch args[0] {
		case "scan":
			args = []string{"scan", "/work"}
		case "reconcile":
			args = []string{"reconcile", settings, "/state"}
		case "--help", "-h", "help":
			fmt.Println(`upkeep run         continuous scheduler with isolated workers
upkeep scan [DIR]  discover dependencies in a prepared source (default /work)
upkeep repair      inspect failed proposals using inventory on stdin
upkeep reconcile [CONFIG STATE_DIR]  check one promotion tick (defaults /settings/config.json /state)
upkeep github validate|prepare CONFIG [OWNER/REPO]  validate or prepare a GitHub-only job
upkeep github worker  run the prepared job without a signing key
upkeep verify CONFIG SHA  verify a release or deployment without writing
upkeep deploy CONFIG SHA  apply explicitly authorized deployments and verify
Other commands include preview, propose, prepare, fetch, lookup`)
			return nil
		}
	}
	switch {
	case len(args) == 3 && (args[0] == "verify" || args[0] == "deploy"):
		file, err := os.Open(args[1])
		if err != nil {
			return err
		}
		defer file.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		return verification.Execute(ctx, file, args[2], args[0] == "deploy")
	case len(args) > 0 && args[0] == "github":
		return github(args[1:])
	case len(args) == 1 && (args[0] == "run" || args[0] == "worker" || args[0] == "ready"):
		return service(args[0])
	case len(args) == 1 && args[0] == "propose":
		return propose()
	case len(args) == 1 && args[0] == "repair":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		return automation.Repair(ctx, os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "preview":
		return preview()
	case len(args) == 3 && (args[0] == "prepare" || args[0] == "reconcile"):
		app, err := automation.LoadApp("/run/app")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if args[0] == "prepare" {
			return app.Prepare(ctx, args[1], args[2], os.Getenv("UPKEEP_PROPOSE") == "true")
		}
		return app.Reconcile(ctx, args[1], args[2])
	case len(args) == 4 && args[0] == "fetch":
		return fetch(args[1], args[2], args[3])
	case len(args) == 2 && args[0] == "scan":
		revision, err := os.ReadFile(filepath.Join(args[1], "revision"))
		if err != nil {
			return err
		}
		return lookup(filepath.Join(args[1], "source"), string(revision))
	case len(args) == 3 && args[0] == "lookup":
		return lookup(args[1], args[2])
	case len(args) == 1:
		result, err := extract(os.Stdin, args[0])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	default:
		return errors.New("usage: upkeep run | propose | repair | preview | REVISION | lookup DIR REVISION | fetch NAMESPACE NAME DIR | scan DIR | prepare REPO TOKEN_FILE | reconcile CONFIG STATE_DIR")
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
