package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const account = "/var/run/secrets/kubernetes.io/serviceaccount/"
const maxArchive = 32 << 20

type artifact struct {
	Revision string
	Digest   string
	URL      string
}

type repository struct {
	Metadata struct{ Generation int64 }
	Status   struct {
		Conditions []struct {
			Type, Status       string
			ObservedGeneration int64
		}
		Artifact artifact
	}
}

func (repo repository) ready() bool {
	for _, c := range repo.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True" && c.ObservedGeneration == repo.Metadata.Generation
		}
	}
	return false
}

func get(client *http.Client, url, token string, limit int64) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected response: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("response exceeds size limit")
	}
	return data, err
}

// Fetch uses a projected token only for the Kubernetes API. The artifact URL
// is constrained to the source controller and the selected repository.
func fetch(namespace, name, dir string) error {
	valid := regexp.MustCompile("^[a-z0-9][-a-z0-9]*$")
	if !valid.MatchString(namespace) || !valid.MatchString(name) {
		return errors.New("invalid Flux namespace or source name")
	}
	ca, err := os.ReadFile(account + "ca.crt")
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return errors.New("invalid API certificate")
	}
	token, err := os.ReadFile(account + "token")
	if err != nil {
		return err
	}
	client := &http.Client{
		Timeout:       45 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
	}
	url := "https://kubernetes.default.svc/apis/source.toolkit.fluxcd.io/v1/namespaces/" + namespace + "/gitrepositories/" + name
	body, err := get(client, url, string(token), 2<<20)
	if err != nil {
		return err
	}
	var repo repository
	if err = json.Unmarshal(body, &repo); err != nil {
		return err
	}
	if !repo.ready() {
		return errors.New("Flux source is not ready at its current generation")
	}
	a := repo.Status.Artifact
	_, sha, ok := strings.Cut(a.Revision, "@sha1:")
	expected := "http://source-controller." + namespace + ".svc.cluster.local./gitrepository/" + namespace + "/" + name + "/" + sha + ".tar.gz"
	if !ok || !regexp.MustCompile("^[a-f0-9]{40}$").MatchString(sha) || a.URL != expected {
		return errors.New("unexpected Flux artifact URL or revision")
	}
	data, err := get(client, expected, "", maxArchive)
	if err != nil {
		return err
	}
	if err = unpack(data, a.Digest, filepath.Join(dir, "source")); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "revision"), []byte(sha), 0600)
}

func unpack(data []byte, digest, dir string) error {
	if fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != digest {
		return errors.New("Flux artifact digest mismatch")
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	reader := tar.NewReader(gz)
	remaining := int64(128 << 20)
	for n := 0; n < 20000; n++ {
		h, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(h.Name) {
			return errors.New("non-local path in artifact")
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size > remaining {
			return errors.New("unsupported archive entry or expanded size limit exceeded")
		}
		remaining -= h.Size
		if err = root.MkdirAll(filepath.Dir(h.Name), 0700); err != nil {
			return err
		}
		f, err := root.OpenFile(h.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, reader, h.Size)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return errors.Join(err, closeErr)
		}
	}
	return errors.New("too many archive entries")
}
