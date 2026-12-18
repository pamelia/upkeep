package verification

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

type kubeDeployment struct {
	Metadata struct {
		Generation        int64
		ResourceVersion   string
		DeletionTimestamp *string
	}
	Spec struct {
		Replicas int
		Template struct {
			Metadata struct{ Annotations map[string]string }
			Spec     struct {
				Containers []struct{ Name, Image string }
			}
		}
	}
	Status struct {
		ObservedGeneration                                                               int64
		Replicas, ReadyReplicas, AvailableReplicas, UpdatedReplicas, UnavailableReplicas int
	}
}

func (r runner) currentDeployment(ctx context.Context, d deployment) (kubeDeployment, error) {
	var dep kubeDeployment
	b, err := r.run(ctx, "kubectl", "-n", d.Namespace, "get", "deployment", d.Name, "-o", "json")
	if err != nil {
		return dep, err
	}
	if err = json.Unmarshal(b, &dep); err != nil {
		return dep, err
	}
	if dep.Metadata.DeletionTimestamp != nil || dep.Metadata.ResourceVersion == "" {
		return dep, errors.New("missing version or terminating deployment")
	}
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name == d.Container {
			return dep, nil
		}
	}
	return dep, errors.New("container missing from deployment")
}

func (r runner) check(ctx context.Context, d deployment, sha string) error {
	switch d.Backend {
	case "argocd":
		var app struct {
			Status struct {
				Sync           struct{ Revision, Status string }
				Health         struct{ Status string }
				OperationState *struct{ Phase string }
			}
		}
		b, err := r.run(ctx, "kubectl", "-n", d.Namespace, "get", "applications.argoproj.io", d.Name, "-o", "json")
		if err != nil {
			return err
		}
		if err = json.Unmarshal(b, &app); err != nil {
			return err
		}
		s := app.Status
		if s.Sync.Status == "Synced" && s.Sync.Revision == sha && s.Health.Status == "Healthy" &&
			(s.OperationState == nil || s.OperationState.Phase == "Succeeded") {
			return nil
		}
	case "kubernetes":
		dep, err := r.currentDeployment(ctx, d)
		if err != nil {
			return err
		}
		n, s := dep.Spec.Replicas, dep.Status
		if dep.Metadata.Generation == 0 || s.ObservedGeneration != dep.Metadata.Generation || n < 1 ||
			s.Replicas != n || s.ReadyReplicas != n || s.AvailableReplicas != n || s.UpdatedReplicas != n || s.UnavailableReplicas != 0 ||
			dep.Spec.Template.Metadata.Annotations["upkeep.revision"] != sha {
			return pending
		}
		for _, c := range dep.Spec.Template.Spec.Containers {
			if c.Name == d.Container && c.Image == d.Image {
				return nil
			}
		}
	case "compose":
		b, err := r.run(ctx, "docker", "compose", "-p", d.Project, "-f", d.File, "ps", "--all", "--quiet", d.Name)
		if err != nil {
			return err
		}
		ids := strings.Fields(string(b))
		if len(ids) == 0 {
			return pending
		}
		for _, id := range ids {
			if !name.MatchString(id) {
				return pending
			}
			b, err = r.run(ctx, "docker", "inspect", "--type", "container", "--format", `{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}} {{.Config.Image}} {{index .Config.Labels "upkeep.revision"}}`, id)
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(b)) != "running healthy "+d.Image+" "+sha {
				return pending
			}
		}
		return nil
	case "systemd":
		if _, err := r.run(ctx, "systemctl", "is-active", "--quiet", d.Name); err != nil {
			return pending
		}
		req, err := http.NewRequestWithContext(ctx, "GET", d.HealthURL, nil)
		if err != nil {
			return err
		}
		res, err := r.http.Do(req)
		if err != nil {
			return pending
		}
		defer res.Body.Close()
		if res.StatusCode == 200 && res.Header.Get("X-Upkeep-Revision") == sha {
			return nil
		}
	}
	return pending
}
