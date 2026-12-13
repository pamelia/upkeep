// Command upkeep turns Renovate extraction events into a deterministic inventory.
// Only emit dependency metadata. Logs may include source text or other private data.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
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

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: upkeep REVISION < renovate.jsonl")
		os.Exit(2)
	}
	result, err := extract(os.Stdin, os.Args[1])
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(result)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
