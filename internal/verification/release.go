package verification

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type release struct {
	Repository      string            `yaml:"repository"`
	Tag             string            `yaml:"tag"`
	Assets          map[string]string `yaml:"assets"`
	ImagePlatform   string            `yaml:"imagePlatform"`
	AnonymousImages bool              `yaml:"anonymousImages"`
	Images          []string          `yaml:"images"`
}

func (v release) valid() bool {
	owner, repo, ok := strings.Cut(v.Repository, "/")
	if !ok || !name.MatchString(owner) || !name.MatchString(repo) || !name.MatchString(v.Tag) ||
		len(v.Assets)+len(v.Images) == 0 {
		return false
	}
	if v.ImagePlatform != "" {
		os, arch, ok := strings.Cut(v.ImagePlatform, "/")
		if !ok || !name.MatchString(os) || !name.MatchString(arch) {
			return false
		}
	}
	if len(v.Images) == 0 && (v.AnonymousImages || v.ImagePlatform != "") {
		return false
	}
	for n, d := range v.Assets {
		if !name.MatchString(n) || !digest.MatchString(d) {
			return false
		}
	}
	for _, ref := range v.Images {
		if !image.MatchString(ref) {
			return false
		}
	}
	return true
}

func (r runner) github(ctx context.Context, path string, asset bool) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/repos/"+path, nil)
	if err != nil {
		return nil, err
	}
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	if asset {
		req.Header.Set("Accept", "application/octet-stream")
	}
	res, err := r.http.Do(req)
	if err != nil {
		return nil, errors.New("GitHub request failed")
	}
	if asset && res.StatusCode == http.StatusFound {
		res.Body.Close()
		loc, err := res.Location()
		if err != nil || loc.Scheme != "https" || loc.User != nil || !strings.HasSuffix(loc.Hostname(), ".githubusercontent.com") {
			return nil, errors.New("untrusted release asset redirect")
		}
		// Signed asset links must not receive the API credential.
		download, err := http.NewRequestWithContext(ctx, "GET", loc.String(), nil)
		if err != nil {
			return nil, errors.New("invalid asset URL")
		}
		res, err = r.http.Do(download)
		if err != nil {
			return nil, errors.New("asset download failed")
		}
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("GitHub HTTP %d", res.StatusCode)
	}
	return res.Body, nil
}

func (r runner) verifyRelease(ctx context.Context, v release, sha string) error {
	get := func(path string, dst any) error {
		body, err := r.github(ctx, v.Repository+path, false)
		if err != nil {
			return err
		}
		defer body.Close()
		return json.NewDecoder(io.LimitReader(body, 8<<20)).Decode(dst)
	}
	var tag struct{ Object struct{ SHA, Type string } }
	if err := get("/git/ref/tags/"+v.Tag, &tag); err != nil {
		return err
	}
	if tag.Object.Type == "tag" && revision.MatchString(tag.Object.SHA) {
		id := tag.Object.SHA
		tag.Object.Type = ""
		tag.Object.SHA = ""
		if err := get("/git/tags/"+id, &tag); err != nil {
			return err
		}
	}
	if tag.Object.Type != "commit" || tag.Object.SHA != sha {
		return errors.New("release tag does not match revision")
	}
	var published struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
		Published         string `json:"published_at"`
		Assets            []struct {
			ID, Size            int64
			Name, State, Digest string
		}
	}
	if err := get("/releases/tags/"+v.Tag, &published); err != nil {
		return err
	}
	if published.Tag != v.Tag || published.Draft || published.Prerelease || published.Published == "" {
		return errors.New("expected a published stable release")
	}
	seen := map[string]bool{}
	for _, a := range published.Assets {
		want, ok := v.Assets[a.Name]
		if !ok {
			continue
		}
		if seen[a.Name] || a.State != "uploaded" || a.ID <= 0 || a.Size <= 0 || a.Size > 2<<30 || (a.Digest != "" && a.Digest != want) {
			return fmt.Errorf("invalid release asset %s", a.Name)
		}
		body, err := r.github(ctx, fmt.Sprintf("%s/releases/assets/%d", v.Repository, a.ID), true)
		if err != nil {
			return err
		}
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(body, a.Size+1))
		body.Close()
		if err != nil || n != a.Size || fmt.Sprintf("sha256:%x", hash.Sum(nil)) != want {
			return fmt.Errorf("release checksum failed for %s", a.Name)
		}
		seen[a.Name] = true
	}
	if len(seen) != len(v.Assets) {
		return errors.New("missing release assets")
	}
	for _, ref := range v.Images {
		args := []string{"inspect", "--no-tags"}
		if v.AnonymousImages {
			args = append(args, "--no-creds")
		}
		if v.ImagePlatform != "" {
			os, arch, _ := strings.Cut(v.ImagePlatform, "/")
			args = append(args, "--override-os", os, "--override-arch", arch)
		}
		b, err := r.run(ctx, "skopeo", append(args, "docker://"+ref)...)
		if err != nil {
			return err
		}
		var info struct {
			Digest, Os, Architecture string
			Labels                   map[string]string
		}
		_, want, _ := strings.Cut(ref, "@")
		if json.Unmarshal(b, &info) != nil || info.Digest != want || info.Labels["org.opencontainers.image.revision"] != sha {
			return errors.New("release image digest or source revision mismatch")
		}
		if v.ImagePlatform != "" && info.Os+"/"+info.Architecture != v.ImagePlatform {
			return errors.New("release image platform mismatch")
		}
	}
	return nil
}
