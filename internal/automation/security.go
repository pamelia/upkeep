package automation

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// These are operator inputs. An untrusted manifest cannot rotate trusted keys,
// add a fast-track exception, or grant the worker access to security alerts.
type SecurityPolicy struct {
	MinimumAgeHours int      `yaml:"minimumAgeHours"`
	ExpediteAlerts  bool     `yaml:"expediteAlerts"`
	DenyPackages    []string `yaml:"denyPackages"`
	PinDigests      bool     `yaml:"pinDigests"`
	NPMKeys         []string `yaml:"npmKeys"`
}

func (s SecurityPolicy) validate(t GitHubTarget) error {
	if s.MinimumAgeHours < 0 || s.MinimumAgeHours > 8760 {
		return errors.New("minimumAgeHours must be between 0 and 8760")
	}
	for i, name := range s.DenyPackages {
		if strings.TrimSpace(name) == "" || slices.Contains(s.DenyPackages[:i], name) {
			return errors.New("invalid or duplicate denied package")
		}
	}
	for _, raw := range s.NPMKeys {
		if !slices.Contains(t.Ecosystems, "npm") {
			return errors.New("npmKeys requires npm")
		}
		der, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return errors.New("expected a base64 npm public key")
		}
		key, err := x509.ParsePKIXPublicKey(der)
		pub, ok := key.(*ecdsa.PublicKey)
		if err != nil || !ok || pub.Curve != elliptic.P256() {
			return errors.New("expected a P-256 npm public key")
		}
	}
	return nil
}

type advisoryFix struct{ Ecosystem, Name, Manifest, Version string }
type advisoryPackage struct{ Ecosystem, Name string }
type alert struct {
	State      string
	Dependency struct {
		Package      advisoryPackage
		Manifest     string `json:"manifest_path"`
		Relationship string
	}
	Vulnerability struct {
		Package      advisoryPackage
		Severity     string
		FirstPatched struct{ Identifier string } `json:"first_patched_version"`
	} `json:"security_vulnerability"`
}

func (a App) fixes(ctx context.Context, repo string) ([]advisoryFix, error) {
	client, err := a.authorize(ctx, repo, map[string]string{"vulnerability_alerts": "read"})
	if err != nil {
		return nil, err
	}
	fixes := []advisoryFix{}
	for page := 1; page <= 10; page++ {
		var rows []alert
		path := fmt.Sprintf("/repos/%s/dependabot/alerts?state=open&severity=high,critical&per_page=100&page=%d", repo, page)
		if err := client.request(ctx, "GET", path, nil, &rows); err != nil {
			return nil, err
		}
		for _, row := range rows {
			d, v := row.Dependency, row.Vulnerability
			if row.State != "open" || d.Relationship != "direct" || d.Package != v.Package ||
				(v.Severity != "high" && v.Severity != "critical") || d.Manifest == "" || d.Package.Name == "" || v.FirstPatched.Identifier == "" {
				continue
			}
			fixes = append(fixes, advisoryFix{d.Package.Ecosystem, d.Package.Name, d.Manifest, v.FirstPatched.Identifier})
		}
		if len(rows) < 100 {
			break
		}
	}
	return fixes, nil
}
