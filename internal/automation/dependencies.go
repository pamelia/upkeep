package automation

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

// The repository owns compatibility tests. Upkeep still verifies that a
// signed proposal only edits dependency inputs, never the tests or workflows.
type blobs struct{ before, after []byte }

func dependencyChange(repo string, files map[string]blobs) (change, bool) {
	var paths []string
	var dir string
	byName := map[string]blobs{}
	for file, b := range files {
		if len(paths) == 0 {
			dir = path.Dir(file)
		}
		if !safePath(file) || path.Dir(file) != dir || bytes.Equal(b.before, b.after) {
			return change{}, false
		}
		paths = append(paths, file)
		byName[path.Base(file)] = b
	}
	slices.Sort(paths)
	var kind string
	switch {
	case len(files) == 1 && (strings.HasSuffix(paths[0], ".yaml") || strings.HasSuffix(paths[0], ".yml")) && helmVersions(files[paths[0]]):
		kind = "Helm"
	case dockerVersions(byName):
		kind = "Dockerfile"
	case only(byName, "go.mod", "go.sum") && goVersions(byName["go.mod"], len(byName) == 2):
		kind = "Go"
	case only(byName, "package-lock.json", "package.json") && npmVersions(byName):
		kind = "npm"
	default:
		return change{}, false
	}
	// Recovery and quarantine identify the exact complete set of blobs.
	before, after := sha256.New(), sha256.New()
	for _, file := range paths {
		fmt.Fprintf(before, "%s\x00%s\x00%x", repo, file, sha256.Sum256(files[file].before))
		fmt.Fprintf(after, "%s\x00%s\x00%x", repo, file, sha256.Sum256(files[file].after))
	}
	return change{Directory: dir, Name: kind, Files: len(paths), Before: fmt.Sprintf("%x", before.Sum(nil)), After: fmt.Sprintf("%x", after.Sum(nil))}, true
}

func safePath(file string) bool {
	if file == "" || path.IsAbs(file) || path.Clean(file) != file || strings.ContainsAny(file, "\\\x00") || strings.Contains(file, ".sops.") || strings.Contains("/"+file, "/.") {
		return false
	}
	switch path.Base(file) {
	case "gotk-components.yaml", "release.yaml":
		return false
	}
	return true
}

func dependencyFile(file string) bool {
	switch path.Base(file) {
	case "Dockerfile", "go.mod", "go.sum", "package.json", "package-lock.json":
		return true
	}
	return false
}

func only(files map[string]blobs, required, optional string) bool {
	_, ok := files[required]
	_, extra := files[optional]
	return ok && (len(files) == 1 || len(files) == 2 && extra)
}

func goVersions(b blobs, hasSum bool) bool {
	// Strip only the parts that go mod tidy and a Go toolchain bump own.
	// Comparing formatted files preserves replace, exclude and other directives.
	stable := func(data []byte) []byte {
		f, err := modfile.Parse("go.mod", data, nil)
		if err != nil || f.Module == nil {
			return nil
		}
		// A module version change without an updated checksum file can
		// be the residue of failed artifact generation. Only toolchain edits
		// can proceed without a matching go.sum change.
		if hasSum {
			for _, dep := range f.Require {
				if strings.Contains(strings.ToLower(dep.Mod.Path), "k3s") {
					return nil
				}
				if f.DropRequire(dep.Mod.Path) != nil {
					return nil
				}
			}
		}
		f.DropGoStmt()
		f.DropToolchainStmt()
		f.Cleanup()
		result, err := f.Format()
		if err != nil {
			return nil
		}
		return result
	}
	a, c := stable(b.before), stable(b.after)
	return len(a) > 0 && bytes.Equal(a, c)
}

var dependencyVersion = regexp.MustCompile(`^[~^]?v?[0-9]+[.][0-9]+[.][0-9]+([-+][0-9A-Za-z.+-]+)?$`)

func npmVersions(files map[string]blobs) bool {
	var oldLock, lock struct{ Packages map[string]json.RawMessage }
	if json.Unmarshal(files["package-lock.json"].before, &oldLock) != nil || json.Unmarshal(files["package-lock.json"].after, &lock) != nil || lock.Packages[""] == nil || oldLock.Packages[""] == nil {
		return false
	}
	manifest, ok := files["package.json"]
	if !ok {
		// Lock-only changes must leave the project's declared ranges intact.
		var a, b map[string]any
		return json.Unmarshal(oldLock.Packages[""], &a) == nil && json.Unmarshal(lock.Packages[""], &b) == nil && a != nil && reflect.DeepEqual(a, b)
	}
	type object = map[string]any
	var a, b, root object
	if json.Unmarshal(manifest.before, &a) != nil || json.Unmarshal(manifest.after, &b) != nil || json.Unmarshal(lock.Packages[""], &root) != nil {
		return false
	}
	changed := false
	for _, section := range []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies"} {
		if !reflect.DeepEqual(root[section], b[section]) {
			return false
		}
		old, _ := a[section].(object)
		next, _ := b[section].(object)
		for dep, v := range next {
			if reflect.DeepEqual(old[dep], v) {
				continue
			}
			from, _ := old[dep].(string)
			to, _ := v.(string)
			if !dependencyVersion.MatchString(from) || !dependencyVersion.MatchString(to) || strings.Contains(strings.ToLower(dep), "k3s") {
				return false
			}
			old[dep] = v
			changed = true
		}
	}
	return changed && reflect.DeepEqual(a, b)
}

func child(n *yaml.Node, key string) *yaml.Node {
	if n != nil && n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				return n.Content[i+1]
			}
		}
	}
	return nil
}

// Normalize only chart.spec.version in Flux HelmRelease documents. Preserve
// all other YAML, including any RBAC or workloads in the same stream.
func helmVersions(b blobs) bool {
	normalize := func(data []byte, versions *[]string) []byte {
		dec := yaml.NewDecoder(bytes.NewReader(data))
		var out bytes.Buffer
		enc := yaml.NewEncoder(&out)
		for {
			var doc yaml.Node
			err := dec.Decode(&doc)
			if err == io.EOF {
				break
			}
			if err != nil || len(doc.Content) != 1 {
				return nil
			}
			root := doc.Content[0]
			api, kind := child(root, "apiVersion"), child(root, "kind")
			if api != nil && strings.HasPrefix(api.Value, "helm.toolkit.fluxcd.io/") && kind != nil && kind.Value == "HelmRelease" {
				spec := child(child(child(root, "spec"), "chart"), "spec")
				chart, version := child(spec, "chart"), child(spec, "version")
				if version != nil && chart != nil && !strings.Contains(strings.ToLower(chart.Value), "k3s") && version.Kind == yaml.ScalarNode && version.Anchor == "" && dependencyVersion.MatchString(version.Value) {
					*versions = append(*versions, version.Value)
					version.Value = "0.0.0"
				}
			}
			if enc.Encode(&doc) != nil {
				return nil
			}
		}
		if enc.Close() != nil {
			return nil
		}
		return out.Bytes()
	}
	var before, after []string
	a, c := normalize(b.before, &before), normalize(b.after, &after)
	return len(a) > 0 && len(before) > 0 && len(before) == len(after) && !slices.Equal(before, after) && bytes.Equal(a, c)
}

// A runtime upgrade may only replace the numeric tag. Keep the repository,
// distribution, stage alias, and every other Dockerfile instruction byte-identical.
var runtimeTag = regexp.MustCompile(`^FROM (node|python|golang):([1-9][0-9]{0,3}(?:[.][0-9]{1,4}){0,2})(-[a-z0-9][a-z0-9.-]*)?( AS [A-Za-z0-9_-]+)?$`)

func dockerVersions(files map[string]blobs) bool {
	b, ok := files["Dockerfile"]
	if !ok || len(files) != 1 && len(files) != 3 {
		return false
	}
	old, next := strings.Split(string(b.before), "\n"), strings.Split(string(b.after), "\n")
	if len(old) != len(next) {
		return false
	}
	image, from, to := "", "", ""
	for i, line := range old {
		if line == next[i] {
			continue
		}
		a, z := runtimeTag.FindStringSubmatch(line), runtimeTag.FindStringSubmatch(next[i])
		if a == nil || z == nil || a[1] != z[1] || a[3] != z[3] || a[4] != z[4] || strings.Count(a[2], ".") != strings.Count(z[2], ".") ||
			!semver.IsValid("v"+a[2]) || !semver.IsValid("v"+z[2]) || semver.Compare("v"+a[2], "v"+z[2]) >= 0 {
			return false
		}
		if image != "" && (image != a[1] || from != a[2] || to != z[2]) {
			return false
		}
		image, from, to = a[1], a[2], z[2]
	}
	if len(files) == 1 {
		return image != ""
	}
	if image != "node" || !npmVersions(files) {
		return false
	}
	var before, after map[string]any
	pkg := files["package.json"]
	if json.Unmarshal(pkg.before, &before) != nil || json.Unmarshal(pkg.after, &after) != nil {
		return false
	}
	deps, _ := before["devDependencies"].(map[string]any)
	newer, _ := after["devDependencies"].(map[string]any)
	prev, _ := deps["@types/node"].(string)
	nextRange, _ := newer["@types/node"].(string)
	if prev == "" || nextRange == "" || semver.Major("v"+strings.TrimLeft(prev, "~^")) != semver.Major("v"+from) || semver.Major("v"+strings.TrimLeft(nextRange, "~^")) != semver.Major("v"+to) {
		return false
	}
	deps["@types/node"] = nextRange
	return reflect.DeepEqual(before, after)
}
