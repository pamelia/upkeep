package automation

import (
	"context"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

type candidateModule struct {
	Manager, Datasource, File, DepName, CurrentValue, SkipReason string
	Incomplete                                                   bool
	Updates                                                      []struct{ NewValue, UpdateType, ReleaseTimestamp string }
}

func requirements(f *modfile.File) map[string]string {
	versions := map[string]string{}
	for _, d := range f.Require {
		versions[d.Mod.Path] = d.Mod.Version
	}
	return versions
}

// Restrict automatic repair to indirect updates. Tidy can also change
// transitive requirements. The compiler evidence selects the failing one.
func indirectUpgrades(base, head []byte) (*modfile.File, []string) {
	f, e := modfile.Parse("go.mod", base, nil)
	h, err := modfile.Parse("go.mod", head, nil)
	if e != nil || err != nil || len(f.Replace) > 0 || !goVersions(blobs{base, head}, true) {
		return nil, nil
	}
	after := requirements(h)
	var targets []string
	for _, d := range f.Require {
		name := d.Mod.Path
		v := after[name]
		if v == d.Mod.Version || (v == "" && d.Indirect) {
			continue
		}
		if !d.Indirect || semver.Compare(v, d.Mod.Version) <= 0 {
			return nil, nil
		}
		targets = append(targets, name)
	}
	return f, targets
}

// Group direct consumers of the failed module with their release siblings.
// The graph determines membership. Version candidates must already have been
// discovered for this specific manifest and be old enough to propose.
func peers(f *modfile.File, graph, file, dep string, rows []candidateModule, now time.Time) map[string]string {
	current := requirements(f)
	family := func(name string) string {
		parts := strings.Split(name, "/")
		if len(parts) > 2 && strings.Contains(parts[0], ".") {
			return strings.Join(parts[:2], "/")
		}
		return parts[0]
	}
	eligible := map[string]string{}
	for _, row := range rows {
		name := row.DepName
		if row.File != file || name == dep || strings.Contains(strings.ToLower(name), "k3s") || current[name] == "" || row.CurrentValue != current[name] {
			continue
		}
		for _, u := range row.Updates {
			v := u.NewValue
			stamp, err := time.Parse(time.RFC3339, u.ReleaseTimestamp)
			if err != nil || stamp.After(now.Add(-48*time.Hour)) || (u.UpdateType != "minor" && u.UpdateType != "patch") || module.Check(name, v) != nil || semver.Prerelease(v) != "" || semver.Major(current[name]) != semver.Major(v) || semver.Compare(current[name], v) >= 0 {
				continue
			}
			if semver.Compare(v, eligible[name]) > 0 {
				eligible[name] = v
			}
		}
	}
	result := map[string]string{}
	for line := range strings.SplitSeq(graph, "\n") {
		left, right, _ := strings.Cut(line, " ")
		name, version, ok := strings.Cut(left, "@")
		if !ok || version != current[name] || eligible[name] == "" || !strings.HasPrefix(right, dep+"@") {
			continue
		}
		for other, next := range eligible {
			if family(name) == family(other) && current[other] == version && next == eligible[name] {
				result[other] = next
			}
		}
	}
	// Prefer the smaller group when upstream publishes its own consumers.
	local := map[string]string{}
	for name, v := range result {
		if family(name) == family(dep) {
			local[name] = v
		}
	}
	if len(local) > 0 {
		return local
	}
	return result
}

func goMod(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", append([]string{"mod"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GOPATH=" + path.Join(dir, ".cache", "go"), "GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0", "GOPROXY=https://proxy.golang.org", "GOSUMDB=sum.golang.org", "GOVCS=*:off", "GOFLAGS=-modcacherw"}
	return cmd.Output()
}

func resolve(ctx context.Context, dir, file string, base []byte, f *modfile.File, rows []candidateModule, result *repairReport) (map[string][]byte, error) {
	graph, err := goMod(ctx, dir, "graph")
	if err != nil {
		return nil, err
	}
	changes := peers(f, string(graph), file, result.Module, rows, time.Now())
	if len(changes) == 0 || len(changes) > 16 {
		return nil, nil
	}
	old := requirements(f)
	for name, v := range changes {
		if err := f.AddRequire(name, v); err != nil {
			return nil, err
		}
	}
	// Start from base, not the failed indirect pin. Let Go select the
	// dependency required by the upgraded consumers via minimal version selection.
	data, err := f.Format()
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(path.Join(dir, "go.mod"), data, 0600); err != nil {
		return nil, err
	}
	if _, err = goMod(ctx, dir, "tidy"); err != nil {
		return nil, err
	}
	next, err := os.ReadFile(path.Join(dir, "go.mod"))
	if err != nil {
		return nil, err
	}
	sum, err := os.ReadFile(path.Join(dir, "go.sum"))
	if err != nil {
		return nil, err
	}
	after, err := modfile.Parse("go.mod", next, nil)
	if err != nil || len(sum) == 0 || len(sum) > 1<<20 || !goVersions(blobs{base, next}, true) || !sameToolchain(f, after) {
		return nil, nil
	}
	versions := requirements(after)
	for name, v := range versions {
		if old[name] != "" && semver.Compare(v, old[name]) < 0 {
			return nil, nil
		}
	}
	for name, v := range changes {
		if versions[name] != v {
			return nil, nil
		}
	}
	if semver.Compare(versions[result.Module], old[result.Module]) <= 0 {
		return nil, nil
	}
	result.Version = versions[result.Module]
	result.Peers = changes
	return map[string][]byte{file: next, strings.TrimSuffix(file, ".mod") + ".sum": sum}, nil
}

func sameToolchain(a, b *modfile.File) bool {
	if a.Go == nil || b.Go == nil || a.Go.Version != b.Go.Version {
		return false
	}
	return a.Toolchain == nil && b.Toolchain == nil || a.Toolchain != nil && b.Toolchain != nil && a.Toolchain.Name == b.Toolchain.Name
}
