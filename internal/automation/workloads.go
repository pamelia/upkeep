package automation

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

type imageWriter struct {
	Metadata struct{ Generation int64 }
	Spec     struct {
		Suspend   bool
		SourceRef struct{ Kind, Name string }
	}
	Status struct {
		ObservedGeneration int64
		LastPushCommit     string
		ObservedPolicies   map[string]struct{ Name, Tag string }
		Conditions         []struct{ Type, Status string }
	}
}

func (v verifier) writer(ctx context.Context, t Target, d Delivery, tip, source string) (string, error) {
	var w imageWriter
	path := "/apis/image.toolkit.fluxcd.io/v1/namespaces/" + t.Namespace + "/imageupdateautomations/" + d.Automation
	if err := v.cluster.request(ctx, "GET", path, nil, &w); err != nil {
		return "", err
	}
	ready := false
	for _, c := range w.Status.Conditions {
		if c.Type == "Ready" && c.Status == "True" {
			ready = true
		}
	}
	image := w.Status.ObservedPolicies[d.Policy]
	if !ready || w.Spec.Suspend || w.Metadata.Generation == 0 || w.Status.ObservedGeneration != w.Metadata.Generation ||
		w.Spec.SourceRef.Kind != "GitRepository" || w.Spec.SourceRef.Name != t.Source || image.Name != d.Image || !tagSuffix.MatchString(image.Tag) {
		return "", errors.New("image automation pending")
	}
	if source != "" && (!commitID.MatchString(source) || tip != w.Status.LastPushCommit || !strings.HasSuffix(image.Tag, "-"+source[:7])) {
		return "", errors.New("unconfirmed image writeback")
	}
	return d.Image + ":" + image.Tag, nil
}

type livePod struct {
	Metadata struct{ DeletionTimestamp *string }
	Spec     struct {
		Containers []struct{ Name, Image string }
	}
	Status struct {
		Phase             string
		Conditions        []struct{ Type, Status string }
		ContainerStatuses []struct {
			Name, ImageID string
			Ready         bool
		}
	}
}

func (p livePod) running(container, image, id string) bool {
	if p.Status.Phase != "Running" || p.Metadata.DeletionTimestamp != nil {
		return false
	}
	ready, matched := false, false
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" && c.Status == "True" {
			ready = true
		}
	}
	for _, c := range p.Spec.Containers {
		if c.Name == container && c.Image == image {
			matched = true
		}
	}
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == container && c.Ready && c.ImageID != "" && (id == "" || c.ImageID == id) {
			return ready && matched
		}
	}
	return false
}

// A source revision can reconcile while its image is still building. Match
// both the declared reference and the runtime digest across all replicas.
func (v verifier) workloads(ctx context.Context, t Target, d Delivery, revision, image, digest string) error {
	var flux struct{ Items []release }
	if err := v.cluster.request(ctx, "GET", "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/"+t.Namespace+"/kustomizations", nil, &flux); err != nil {
		return err
	}
	probed := false
	for name, container := range d.Deployments {
		if _, err := t.owner(flux.Items, revision, change{Name: name, Namespace: d.Namespace}); err != nil {
			return err
		}
		var dep deployment
		if err := v.cluster.request(ctx, "GET", "/apis/apps/v1/namespaces/"+d.Namespace+"/deployments/"+name, nil, &dep); err != nil {
			return err
		}
		if !dep.healthy(container, image) {
			return errUnhealthy
		}
		for _, c := range dep.Spec.Template.Spec.Containers {
			if c.Name == container && c.ReadinessProbe != nil {
				probed = true
			}
		}
		var pods struct{ Items []livePod }
		if err := v.cluster.request(ctx, "GET", "/api/v1/namespaces/"+d.Namespace+"/pods?labelSelector="+url.QueryEscape("app="+name), nil, &pods); err != nil {
			return err
		}
		if len(pods.Items) != dep.Spec.Replicas {
			return errUnhealthy
		}
		id := ""
		if digest != "" {
			id = d.Image + "@" + digest
		} else if d.Automation == "" {
			id = image
		}
		for _, pod := range pods.Items {
			if !pod.running(container, image, id) {
				return errUnhealthy
			}
		}
	}
	if !probed {
		return errors.New("missing readiness probe")
	}
	if d.APIService != "" {
		var svc struct {
			Status struct {
				Conditions []struct{ Type, Status string }
			}
		}
		if err := v.cluster.request(ctx, "GET", "/apis/apiregistration.k8s.io/v1/apiservices/"+d.APIService, nil, &svc); err != nil {
			return err
		}
		for _, c := range svc.Status.Conditions {
			if c.Type == "Available" && c.Status == "True" {
				return nil
			}
		}
		return errUnhealthy
	}
	return nil
}

func (r *runner) preflight(ctx context.Context, a api, t Target, base string, c change) (string, error) {
	if c.CronJob {
		return c.Before, r.verifyCronJob(ctx, t, base, c, c.Before)
	}
	if !t.mapped() {
		return "", r.verify(ctx, t, base, c, c.Before)
	}
	d, ok := t.delivery(c)
	if !ok {
		return "", errors.New("unmapped dependency")
	}
	image, err := a.baseline(ctx, t, d, base)
	if err != nil {
		return "", err
	}
	if d.Automation != "" {
		current, err := r.writer(ctx, t, d, base, "")
		if err != nil || current != image {
			return "", errors.New("image policy drift")
		}
	}
	return image, r.workloads(ctx, t, d, base, image, "")
}
