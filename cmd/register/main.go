// Command register registers a private GitHub App on a personal account.
// Its local callback encrypts the signing key without saving plaintext.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"time"
)

var page = template.Must(template.New("start").Parse(`<!doctype html>
<title>Register Upkeep</title>
<h1>Register a private GitHub App</h1>
<p>Upkeep requests repository contents and pull request write access, and read access to checks, actions, issues and commit statuses.</p>
<p>Select only the repositories you want to manage on the installation screen. No webhooks are enabled.</p>
<form method="post" action="https://github.com/settings/apps/new?state={{.State}}">
<input type="hidden" name="manifest" value="{{.Manifest}}">
<button type="submit">Review on GitHub</button></form>`))

type app struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
	Key  string `json:"pem"`
}

func manifest(origin string) string {
	data, _ := json.Marshal(map[string]any{
		"url":          "https://github.com/pamelia/upkeep",
		"redirect_url": origin + "/callback",
		// Providing hook_attributes requires a webhook URL even for an
		// inactive hook. Upkeep polls GitHub and needs no webhook.
		"public": false,
		"default_permissions": map[string]string{
			"contents": "write", "pull_requests": "write", "checks": "read", "statuses": "read", "actions": "read", "issues": "read",
		},
	})
	return string(data)
}

func convert(ctx context.Context, code string) (app, error) {
	var a app
	if !regexp.MustCompile("^[a-zA-Z0-9_-]{1,256}$").MatchString(code) {
		return a, errors.New("invalid code")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.github.com/app-manifests/"+code+"/conversions", nil)
	if err != nil {
		return a, errors.New("cannot construct registration request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return a, errors.New("registration request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 201 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&a) != nil || a.ID <= 0 || a.Key == "" || !regexp.MustCompile("^[a-zA-Z0-9-]+$").MatchString(a.Slug) {
		return a, errors.New("GitHub did not return valid registration details")
	}
	return a, nil
}

func encryptedSecret(ctx context.Context, path, namespace string, a app) ([]byte, error) {
	data, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata":   map[string]string{"name": "upkeep-app", "namespace": namespace},
		"stringData": map[string]string{"app-id": fmt.Sprint(a.ID), "private-key.pem": a.Key, "slug": a.Slug},
	})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "sops", "encrypt", "--filename-override", path, "--input-type", "json", "--output-type", "yaml", "/dev/stdin")
	cmd.Stdin = bytes.NewReader(data)
	ciphertext, err := cmd.Output()
	if err != nil || !bytes.Contains(ciphertext, []byte("ENC[")) || bytes.Contains(ciphertext, []byte("PRIVATE KEY")) || bytes.Contains(ciphertext, []byte(a.Key)) {
		return nil, errors.New("SOPS did not encrypt the private key")
	}
	return ciphertext, nil
}

func encrypt(ctx context.Context, path, namespace string, a app) error {
	ciphertext, err := encryptedSecret(ctx, path, namespace, a)
	if err != nil {
		return err
	}
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = dst.Write(ciphertext)
	return errors.Join(err, dst.Close())
}

type registration struct {
	host, state string
	mu          sync.Mutex
	pending     app
	completed   bool
	exchange    func(context.Context, string) (app, error)
	save        func(context.Context, app) error
	done        chan struct{}
}

func (h *registration) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action https://github.com; frame-ancestors 'none'")
	if r.Host != h.host || r.Method != "GET" || subtle.ConstantTimeCompare([]byte(h.state), []byte(r.URL.Query().Get("state"))) != 1 {
		http.Error(w, "Invalid registration session", 403)
		return
	}
	if r.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = page.Execute(w, map[string]string{"State": h.state, "Manifest": manifest("http://" + h.host)})
		return
	}
	if r.URL.Path != "/callback" {
		http.NotFound(w, r)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.completed {
		http.Error(w, "Registration already complete", 410)
		return
	}
	if h.pending.ID == 0 {
		a, err := h.exchange(r.Context(), r.URL.Query().Get("code"))
		if err != nil {
			http.Error(w, "Could not exchange registration code. Check the app in GitHub settings.", 502)
			return
		}
		h.pending = a
	}
	if err := h.save(r.Context(), h.pending); err != nil {
		http.Error(w, "Failed to encrypt credentials. Fix the output path or SOPS rules, then refresh this page while the command is still running.", 500)
		return
	}
	h.completed = true
	h.pending.Key = ""
	http.Redirect(w, r, "https://github.com/apps/"+h.pending.Slug+"/installations/new", http.StatusSeeOther)
	close(h.done)
}

func main() {
	path := flag.String("out", "upkeep-app.sops.yaml", "new encrypted Secret path, outside any reconciled folder")
	namespace := flag.String("namespace", "upkeep", "future coordinator namespace")
	flag.Parse()
	if _, err := os.Lstat(*path); !os.IsNotExist(err) {
		log.Fatal("choose a new output file")
	}
	if _, err := exec.LookPath("sops"); err != nil {
		log.Fatal("install sops first")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	// Verify the exact SOPS rule before starting a one-time registration.
	if _, err := encryptedSecret(ctx, *path, *namespace, app{ID: 1, Slug: "probe", Key: "preflight-value"}); err != nil {
		log.Fatal("SOPS preflight failed. Check the encryption rules before registering.")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	handler := &registration{host: ln.Addr().String(), state: rand.Text(), done: make(chan struct{}), exchange: convert,
		save: func(c context.Context, a app) error { return encrypt(c, *path, *namespace, a) }}
	server := http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: time.Minute}
	fmt.Printf("Open http://%s/?state=%s in a local browser. Choose a unique app name.\n", handler.host, handler.state)
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(ln) }()
	select {
	case <-handler.done:
		fmt.Printf("Encrypted credentials saved to %s. Complete installation in GitHub.\n", *path)
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr, "Local registration expired.")
	case err := <-finished:
		log.Print(err)
	}
	shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	_ = server.Shutdown(shutdown)
}
