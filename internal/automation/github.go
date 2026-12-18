// Package automation coordinates one production promotion at a time.
package automation

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var repositoryName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

type api struct {
	client *http.Client
	base   string
	token  string
}

func (a api) request(ctx context.Context, method, path string, body, output any) error {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.token)
	res, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: request failed", method, path)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d", method, path, res.StatusCode)
	}
	if output == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(output)
}

func jwt(id int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	enc := base64.RawURLEncoding.EncodeToString
	claims, err := json.Marshal(map[string]int64{"iss": id, "iat": now.Unix() - 60, "exp": now.Unix() + 480})
	if err != nil {
		return "", err
	}
	data := enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(claims)
	digest := sha256.Sum256([]byte(data))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return data + "." + enc(sig), nil
}

type App struct {
	api
	slug string
}

// LoadApp reads the three files created by the registration helper. Tokens
// are restricted to one repository and expire independently of the key.
func LoadApp(dir string) (App, error) {
	var app App
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(b))
	}
	id, err := strconv.ParseInt(read("app-id"), 10, 64)
	slug := read("slug")
	if err != nil || id <= 0 || !regexp.MustCompile(`^[a-zA-Z0-9-]+$`).MatchString(slug) {
		return app, errors.New("invalid or missing App identity")
	}
	block, _ := pem.Decode([]byte(read("private-key.pem")))
	if block == nil {
		return app, errors.New("missing App signing key")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return app, errors.New("expected a GitHub App RSA signing key")
	}
	token, err := jwt(id, key, time.Now())
	if err != nil {
		return app, err
	}
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return App{api{client, "https://api.github.com", token}, slug}, nil
}

func (a App) installation(ctx context.Context, repo string, write bool) (api, error) {
	return a.scoped(ctx, repo, write, false, false)
}

func (a App) scoped(ctx context.Context, repo string, write, proposer, workflows bool) (api, error) {
	level := "read"
	if write {
		level = "write"
	}
	permissions := map[string]string{
		"contents": level, "pull_requests": level, "checks": "read", "statuses": "read", "actions": "read",
	}
	// Renovate queries repository.issues during initialization even when
	// the dependency dashboard is disabled. The coordinator never needs it.
	if proposer {
		permissions["issues"] = "read"
	}
	if write && workflows {
		permissions["workflows"] = "write"
	}
	return a.authorize(ctx, repo, permissions)
}

func (a App) authorize(ctx context.Context, repo string, permissions map[string]string) (api, error) {
	_, name, _ := strings.Cut(repo, "/")
	if !repositoryName.MatchString(repo) {
		return api{}, errors.New("invalid repository name")
	}
	var inst struct{ ID int64 }
	if err := a.request(ctx, "GET", "/repos/"+repo+"/installation", nil, &inst); err != nil {
		return api{}, err
	}
	if inst.ID == 0 {
		return api{}, errors.New("missing installation")
	}
	payload := map[string]any{"repositories": []string{name}, "permissions": permissions}
	var auth struct{ Token string }
	if err := a.request(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", inst.ID), payload, &auth); err != nil {
		return api{}, err
	}
	if auth.Token == "" {
		return api{}, errors.New("missing installation token")
	}
	return api{a.client, a.base, auth.Token}, nil
}

// Prepare writes a short-lived token only to a new file in the memory-backed
// volume shared with the proposal job. The signing key stays in the init container.
func (a App) Prepare(ctx context.Context, repo, path string, write bool) error {
	client, err := a.scoped(ctx, repo, write, true, false)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(client.token)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if os.Getenv("UPKEEP_REPAIR") != "" {
		return os.WriteFile(filepath.Join(filepath.Dir(path), "bot"), []byte(a.slug+"[bot]"), 0600)
	}
	return nil
}
