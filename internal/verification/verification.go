// Package verification checks a revision from a trusted deployment runner.
// No target-supplied shell commands run in the proposal worker.
package verification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

var (
	revision = regexp.MustCompile(`^[a-f0-9]{40}$`)
	name     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	image    = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]*/[a-z0-9][a-z0-9._/-]*@sha256:[a-f0-9]{64}$`)
	digest   = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	pending  = errors.New("deployment is not ready at the requested revision")
)

type deployment struct {
	Backend     string `yaml:"backend"`
	Name        string `yaml:"name"`
	Namespace   string `yaml:"namespace"`
	Container   string `yaml:"container"`
	Image       string `yaml:"image"`
	Project     string `yaml:"project"`
	File        string `yaml:"file"`
	HealthURL   string `yaml:"healthURL"`
	AllowDeploy bool   `yaml:"allowDeploy"`
}

type config struct {
	Deployments []deployment `yaml:"deployments"`
	Release     *release     `yaml:"release"`
}

type runner struct {
	run   func(context.Context, string, ...string) ([]byte, error)
	http  *http.Client
	token string
}

func (d deployment) valid() bool {
	if !name.MatchString(d.Name) {
		return false
	}
	switch d.Backend {
	case "argocd":
		return name.MatchString(d.Namespace)
	case "kubernetes":
		return name.MatchString(d.Namespace) && name.MatchString(d.Container) && image.MatchString(d.Image)
	case "compose":
		return name.MatchString(d.Project) && filepath.IsAbs(d.File) && image.MatchString(d.Image)
	case "systemd":
		u, err := url.Parse(d.HealthURL)
		return strings.HasSuffix(d.Name, ".service") && err == nil && u.Hostname() != "" && u.User == nil &&
			(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
	}
	return false
}

func parse(in io.Reader, sha string, apply bool) (config, error) {
	var c config
	decoder := yaml.NewDecoder(in)
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil {
		return c, err
	}
	if decoder.Decode(new(any)) != io.EOF || !revision.MatchString(sha) || (len(c.Deployments) == 0 && (apply || c.Release == nil)) {
		return c, errors.New("expected one deployment or release document and a full revision")
	}
	for _, d := range c.Deployments {
		if !d.valid() || (apply && !d.AllowDeploy) {
			return c, fmt.Errorf("invalid or unauthorized %s deployment", d.Backend)
		}
	}
	if c.Release != nil && !c.Release.valid() {
		return c, errors.New("expected pinned release inputs")
	}
	return c, nil
}

func Execute(ctx context.Context, in io.Reader, sha string, apply bool) error {
	c, err := parse(in, sha, apply)
	if err != nil {
		return err
	}
	r := runner{
		run: func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Env = []string{}
			for _, v := range os.Environ() {
				if !strings.HasPrefix(v, "UPKEEP_RELEASE_TOKEN=") {
					cmd.Env = append(cmd.Env, v)
				}
			}
			data, err := cmd.Output()
			if err != nil {
				return nil, fmt.Errorf("%s failed: %w", bin, err)
			}
			return data, nil
		},
		http:  &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		token: os.Getenv("UPKEEP_RELEASE_TOKEN"),
	}
	return r.execute(ctx, c, sha, apply)
}

func (r runner) execute(ctx context.Context, c config, sha string, apply bool) error {
	if c.Release != nil {
		if err := r.verifyRelease(ctx, *c.Release, sha); err != nil {
			return err
		}
	}
	for _, d := range c.Deployments {
		if apply {
			if err := r.deploy(ctx, d, sha); err != nil {
				return fmt.Errorf("deploy %s: %w", d.Name, err)
			}
		}
		for {
			err := r.check(ctx, d, sha)
			if err == nil {
				break
			}
			if !apply || !errors.Is(err, pending) {
				return fmt.Errorf("verify %s: %w", d.Name, err)
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("%s: %w", d.Name, ctx.Err())
			case <-time.After(5 * time.Second):
			}
		}
	}
	return nil
}

func (r runner) deploy(ctx context.Context, d deployment, sha string) error {
	var err error
	switch d.Backend {
	case "argocd":
		_, err = r.run(ctx, "argocd", "app", "sync", d.Name, "--app-namespace", d.Namespace, "--revision", sha, "--timeout", "300")
	case "kubernetes":
		// Strategic merging would append a misspelled container. Require the
		// named container to exist and condition the patch on this exact read.
		dep, err := r.currentDeployment(ctx, d)
		if err != nil {
			return err
		}
		patch := fmt.Sprintf(`{"metadata":{"resourceVersion":%q},"spec":{"template":{"metadata":{"annotations":{"upkeep.revision":%q}},"spec":{"containers":[{"name":%q,"image":%q}]}}}}`, dep.Metadata.ResourceVersion, sha, d.Container, d.Image)
		_, err = r.run(ctx, "kubectl", "-n", d.Namespace, "patch", "deployment", d.Name, "--type=strategic", "-p", patch)
		return err
	case "compose":
		// Check the fully resolved service before allowing Compose to start it.
		data, e := r.run(ctx, "docker", "compose", "-p", d.Project, "-f", d.File, "config", "--format", "json")
		var model struct {
			Services map[string]struct {
				Image  string
				Labels map[string]string
			}
		}
		if e != nil || json.Unmarshal(data, &model) != nil || model.Services[d.Name].Image != d.Image || model.Services[d.Name].Labels["upkeep.revision"] != sha {
			return errors.New("compose service does not match expected image and revision")
		}
		_, err = r.run(ctx, "docker", "compose", "-p", d.Project, "-f", d.File, "up", "-d", "--no-build", "--no-deps", "--pull", "always", d.Name)
	case "systemd":
		_, err = r.run(ctx, "systemctl", "restart", d.Name)
	default:
		return errors.New("unknown deployment backend")
	}
	return err
}
