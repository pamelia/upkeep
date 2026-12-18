package verification

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

var (
	sha = strings.Repeat("a", 40)
	img = "ghcr.io/example/service@sha256:" + strings.Repeat("b", 64)
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestValidation(t *testing.T) {
	valid := "deployments:\n  - backend: systemd\n    name: api.service\n    healthURL: http://127.0.0.1:8080/health\n"
	for _, bad := range []string{"", "{}", "deployments: []", valid + "---\n{}", valid + "    unknown: true", strings.Replace(valid, "127.0.0.1", "remote", 1),
		strings.Replace(valid, "api.service", "--flag.service", 1), "release: {repository: a/b, tag: v1, assets: {x: nope}}"} {
		if _, err := parse(strings.NewReader(bad), sha, false); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := parse(strings.NewReader(valid), sha, false); err != nil {
		t.Fatal(err)
	}
	if _, err := parse(strings.NewReader(valid), "main", false); err == nil {
		t.Fatal("accepted branch")
	}
	if _, err := parse(strings.NewReader(valid), sha, true); err == nil {
		t.Fatal("deploy without permission")
	}
	if _, err := parse(strings.NewReader(valid+"    allowDeploy: true\n"), sha, true); err != nil {
		t.Fatal(err)
	}
}

func TestBackends(t *testing.T) {
	for _, d := range []deployment{
		{Backend: "argocd", Namespace: "argo", Name: "app"},
		{Backend: "kubernetes", Name: "app", Namespace: "prod", Container: "api", Image: img},
		{Backend: "compose", Name: "api", Image: img, Project: "prod", File: "/srv/compose.yaml"},
		{Backend: "systemd", Name: "api.service", HealthURL: "https://example.com/health"},
	} {
		t.Run(d.Backend, func(t *testing.T) {
			if !d.valid() {
				t.Fatal("invalid fixture")
			}
			d.AllowDeploy = true
			observed := sha
			healthy := true
			writes := 0
			r := runner{http: &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
				code := 200
				if !healthy {
					code = 503
				}
				h := http.Header{}
				h.Set("X-Upkeep-Revision", observed)
				return &http.Response{StatusCode: code, Header: h, Body: http.NoBody}, nil
			})}}
			r.run = func(_ context.Context, bin string, args ...string) ([]byte, error) {
				cmd := bin + " " + strings.Join(args, " ")
				switch {
				case strings.HasPrefix(cmd, "argocd app sync "), strings.Contains(cmd, " patch deployment "), strings.Contains(cmd, " up -d "), cmd == "systemctl restart api.service":
					if bin == "kubectl" && !strings.Contains(cmd, `"resourceVersion":"123"`) {
						t.Fatal("missing write precondition")
					}
					writes++
					if (bin == "kubectl" || bin == "argocd") && !strings.Contains(cmd, sha) {
						t.Fatal("missing revision")
					}
					return nil, nil
				case strings.Contains(cmd, " get applications."):
					health := "Healthy"
					if !healthy {
						health = "Progressing"
					}
					return fmt.Appendf(nil, `{"status":{"sync":{"status":"Synced","revision":%q},"health":{"status":%q}}}`, observed, health), nil
				case strings.Contains(cmd, " get deployment "):
					ready := 1
					if !healthy {
						ready = 0
					}
					return fmt.Appendf(nil, `{"metadata":{"generation":2,"resourceVersion":"123"},"spec":{"replicas":1,"template":{"metadata":{"annotations":{"upkeep.revision":%q}},"spec":{"containers":[{"name":"api","image":%q}]}}},"status":{"observedGeneration":2,"replicas":1,"readyReplicas":%d,"updatedReplicas":1,"availableReplicas":1}}`, observed, img, ready), nil
				case strings.Contains(cmd, " config --format json"):
					return fmt.Appendf(nil, `{"services":{"api":{"image":%q,"labels":{"upkeep.revision":%q}}}}`, img, observed), nil
				case strings.Contains(cmd, " ps --all "):
					return []byte("first\nsecond\n"), nil
				case strings.HasPrefix(cmd, "docker inspect "):
					if !healthy && strings.HasSuffix(cmd, "second") {
						return []byte("running unhealthy"), nil
					}
					return []byte("running healthy " + img + " " + observed), nil
				case cmd == "systemctl is-active --quiet api.service":
					return nil, nil
				}
				t.Fatalf("unexpected %s", cmd)
				return nil, nil
			}
			c := config{Deployments: []deployment{d}}
			ctx := context.Background()
			if err := r.execute(ctx, c, sha, false); err != nil || writes != 0 {
				t.Fatalf("verify: %v writes %d", err, writes)
			}
			if err := r.execute(ctx, c, sha, true); err != nil || writes != 1 {
				t.Fatalf("deploy: %v writes %d", err, writes)
			}
			observed = strings.Repeat("c", 40)
			if err := r.execute(ctx, c, sha, false); err == nil {
				t.Fatal("accepted stale deployment")
			}
			if d.Backend == "compose" && r.deploy(ctx, d, sha) == nil {
				t.Fatal("applied stale compose service")
			}
			observed = sha
			healthy = false
			if err := r.execute(ctx, c, sha, false); err == nil {
				t.Fatal("accepted unhealthy deployment")
			}
		})
	}
}

func TestRelease(t *testing.T) {
	const content = "published asset"
	sum := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content)))
	v := release{Repository: "example/service", Tag: "v1", Assets: map[string]string{"app": sum}, Images: []string{img}}
	if !v.valid() {
		t.Fatal("invalid fixture")
	}
	for _, scenario := range []string{"valid", "annotated", "wrong tag", "draft", "missing", "wrong hash", "host", "image digest", "image revision", "platform", "wrong platform"} {
		t.Run(scenario, func(t *testing.T) {
			v := v
			if scenario == "platform" || scenario == "wrong platform" {
				v.ImagePlatform = "linux/amd64"
				v.AnonymousImages = true
			}
			r := runner{token: "private", http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: transport(func(req *http.Request) (*http.Response, error) {
				code := 200
				h := http.Header{}
				body := ""
				if req.URL.Hostname() == "api.github.com" && req.Header.Get("Authorization") != "Bearer private" {
					t.Fatal("no token")
				}
				switch req.URL.Path {
				case "/repos/example/service/git/ref/tags/v1", "/repos/example/service/git/tags/" + sha:
					kind, id := "commit", sha
					if scenario == "wrong tag" {
						id = "wrong"
					}
					if scenario == "annotated" && strings.HasSuffix(req.URL.Path, "/v1") {
						kind = "tag"
					}
					body = fmt.Sprintf(`{"object":{"type":%q,"sha":%q}}`, kind, id)
				case "/repos/example/service/releases/tags/v1":
					body = fmt.Sprintf(`{"tag_name":"v1","published_at":"now","draft":%t,"assets":[{"id":7,"state":"uploaded","size":%d,"name":"app"}]}`, scenario == "draft", len(content))
					if scenario == "missing" {
						body = strings.ReplaceAll(body, "app", "other")
					}
				case "/repos/example/service/releases/assets/7":
					code = 302
					h.Set("Location", "https://release-assets.githubusercontent.com/binary")
					if scenario == "host" {
						h.Set("Location", "https://untrusted.example/binary")
					}
				case "/binary":
					if req.Header.Get("Authorization") != "" {
						t.Fatal("leaked credential")
					}
					body = content
					if scenario == "wrong hash" {
						body = strings.ToUpper(body)
					}
				default:
					t.Fatal(req.URL.Path)
				}
				return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}}
			r.run = func(_ context.Context, bin string, args ...string) ([]byte, error) {
				if bin != "skopeo" || args[len(args)-1] != "docker://"+img {
					t.Fatal("wrong image")
				}
				want := "inspect --no-tags"
				if v.AnonymousImages {
					want += " --no-creds --override-os linux --override-arch amd64"
				}
				if strings.Join(args[:len(args)-1], " ") != want {
					t.Fatalf("incorrect image options %v", args)
				}
				_, d, _ := strings.Cut(img, "@")
				rev := sha
				if scenario == "image digest" {
					d = "wrong"
				}
				if scenario == "image revision" {
					rev = "wrong"
				}
				arch := "amd64"
				if scenario == "wrong platform" {
					arch = "arm64"
				}
				return fmt.Appendf(nil, `{"Digest":%q,"Labels":{"org.opencontainers.image.revision":%q},"Os":"linux","Architecture":%q}`, d, rev, arch), nil
			}
			if err := r.verifyRelease(context.Background(), v, sha); (err == nil) != (scenario == "valid" || scenario == "annotated" || scenario == "platform") {
				t.Fatalf("verification: %v", err)
			}
		})
	}
}

func TestKubernetesPreconditions(t *testing.T) {
	d := deployment{Backend: "kubernetes", Name: "app", Namespace: "prod", Container: "api", Image: img}
	for _, data := range []string{
		`{"metadata":{"resourceVersion":"123"},"spec":{"template":{"spec":{"containers":[{"name":"other"}]}}}}`,
		`{"metadata":{},"spec":{"template":{"spec":{"containers":[{"name":"api"}]}}}}`,
		`{"metadata":{"resourceVersion":"123","deletionTimestamp":"now"},"spec":{"template":{"spec":{"containers":[{"name":"api"}]}}}}`,
	} {
		r := runner{run: func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			if bin != "kubectl" || len(args) < 3 || args[2] != "get" {
				t.Fatal("unexpected write")
			}
			return []byte(data), nil
		}}
		if err := r.deploy(context.Background(), d, sha); err == nil {
			t.Fatal("accepted unsafe deployment")
		}
	}
}

func TestReleasePlatform(t *testing.T) {
	for _, platform := range []string{"amd64", "--flag/arm64", "linux/arm64/v8", "linux/"} {
		v := release{Repository: "example/app", Tag: "v1", Images: []string{img}, ImagePlatform: platform}
		if v.valid() {
			t.Errorf("accepted %q", platform)
		}
	}
}
