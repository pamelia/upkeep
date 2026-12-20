package automation

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// Targets identify repositories, Flux sources and independent health probes.
// Individual workload names come from the diff and Flux's resource inventory.
type Target struct {
	ProposalsOnly bool            `json:"proposalsOnly,omitempty"`
	CronJobs      []CronJobTarget `json:"cronJobs,omitempty"`
	Deliveries    []Delivery      `json:"deliveries,omitempty"`
	OnlyPR        int             `json:"onlyPR,omitempty"`
	ObserveOnly   bool            `json:"observeOnly,omitempty"`
	Repository    string          `json:"repository"`
	Branch        string          `json:"branch"`
	Namespace     string          `json:"namespace"`
	Source        string          `json:"source"`
	Probes        []Probe         `json:"probes"`
	CIDriven      bool            `json:"ciDriven,omitempty"`
}

type Probe struct {
	URL    string `json:"url"`
	Status int    `json:"status"`
}

type release struct {
	Metadata struct {
		Generation int64
		Name       string
	}
	Spec struct {
		SourceRef struct{ Kind, Name, Namespace string }
		Suspend   bool
	}
	Status struct {
		LastAppliedRevision string
		Conditions          []struct {
			Type, Status       string
			ObservedGeneration int64
		}
		Inventory struct{ Entries []struct{ ID string } }
	}
}

type deployment struct {
	Metadata struct{ Generation int64 }
	Spec     struct {
		Replicas int
		Template struct {
			Spec struct {
				Containers []struct {
					Name, Image    string
					ReadinessProbe *struct{}
				}
			}
		}
	}
	Status struct {
		ObservedGeneration                                          int64
		UpdatedReplicas, AvailableReplicas, ReadyReplicas, Replicas int
	}
}

func (d deployment) healthy(container, image string) bool {
	n := d.Spec.Replicas
	if n < 1 || d.Metadata.Generation == 0 || d.Status.ObservedGeneration != d.Metadata.Generation || d.Status.UpdatedReplicas != n || d.Status.AvailableReplicas != n || d.Status.ReadyReplicas != n || d.Status.Replicas != n {
		return false
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Name == container {
			return c.Image == image
		}
	}
	return false
}

func (t Target) owner(items []release, revision string, d change) (string, error) {
	suffix := "_" + d.Name + "_apps_Deployment"
	if d.CronJob {
		suffix = "_" + d.Name + "_batch_CronJob"
	}
	var owner string
	matched := false
	for _, item := range items {
		src := item.Spec.SourceRef
		if src.Kind != "GitRepository" || src.Name != t.Source || (src.Namespace != "" && src.Namespace != t.Namespace) {
			continue
		}
		matched = true
		ready := false
		for _, c := range item.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" && c.ObservedGeneration == item.Metadata.Generation {
				ready = true
			}
		}
		if !ready || item.Spec.Suspend || item.Status.LastAppliedRevision != t.Branch+"@sha1:"+revision {
			return "", fmt.Errorf("Flux reconciliation pending for %s", item.Metadata.Name)
		}
		if d.Files > 0 {
			continue
		}
		for _, entry := range item.Status.Inventory.Entries {
			ns, ok := strings.CutSuffix(entry.ID, suffix)
			if !ok || ns == "" || d.Namespace != "" && ns != d.Namespace {
				continue
			}
			if owner != "" {
				return "", errors.New("ambiguous workload owner")
			}
			owner = ns
		}
	}
	if d.Files > 0 && matched && t.CIDriven {
		return "", nil
	}
	if owner == "" {
		return "", errors.New("workload is absent from the source inventory")
	}
	return owner, nil
}

var errUnhealthy = errors.New("unhealthy deployment")

type verifier struct {
	cluster api
	probes  *http.Client
}

func newVerifier() (verifier, error) {
	const dir = "/var/run/secrets/kubernetes.io/serviceaccount/"
	roots := x509.NewCertPool()
	ca, err := os.ReadFile(dir + "ca.crt")
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return verifier{}, errors.New("missing Kubernetes CA")
	}
	token, err := os.ReadFile(dir + "token")
	if err != nil {
		return verifier{}, err
	}
	redirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	kube := &http.Client{Timeout: 15 * time.Second, CheckRedirect: redirect, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	return verifier{api{kube, "https://kubernetes.default.svc", string(token)}, &http.Client{Timeout: 10 * time.Second, CheckRedirect: redirect}}, nil
}

var objectName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)

func (v verifier) verify(ctx context.Context, t Target, revision string, d change, image string) error {
	if !objectName.MatchString(t.Namespace) || (d.Files == 0 && !objectName.MatchString(d.Name)) || (d.Files > 0 && !t.CIDriven) || len(t.Probes) == 0 {
		return errors.New("missing trusted probe or target identity")
	}
	var list struct{ Items []release }
	err := v.cluster.request(ctx, "GET", "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/"+t.Namespace+"/kustomizations", nil, &list)
	if err != nil {
		return err
	}
	namespace, err := t.owner(list.Items, revision, d)
	if err != nil {
		return err
	}
	if d.Files == 0 {
		if !objectName.MatchString(namespace) {
			return errors.New("invalid deployment namespace")
		}
		var live deployment
		err = v.cluster.request(ctx, "GET", "/apis/apps/v1/namespaces/"+namespace+"/deployments/"+d.Name, nil, &live)
		if err != nil {
			return err
		}
		if !live.healthy(d.Container, image) {
			return fmt.Errorf("%w: version or readiness pending", errUnhealthy)
		}
	}
	for _, p := range t.Probes {
		u, err := url.Parse(p.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || p.Status < 200 || p.Status >= 500 {
			return errors.New("invalid HTTPS probe")
		}
		req, err := http.NewRequestWithContext(ctx, "GET", p.URL, nil)
		if err != nil {
			return errors.New("invalid probe")
		}
		res, err := v.probes.Do(req)
		if err != nil {
			return errors.New("probe unavailable")
		}
		res.Body.Close()
		// Source changes can be reconciled by Flux long before a build is
		// actually serving. Require explicit proof from the project.
		if d.Files > 0 && res.Header.Get("X-Upkeep-Revision") != revision {
			return errors.New("deployed revision unconfirmed")
		}
		if res.StatusCode != p.Status {
			return fmt.Errorf("%w: probe returned HTTP %d", errUnhealthy, res.StatusCode)
		}
	}
	return nil
}
