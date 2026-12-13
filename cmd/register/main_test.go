package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegistrationForm(t *testing.T) {
	h := registration{state: "nonce", host: "127.0.0.1:8123"}
	req := httptest.NewRequest(http.MethodGet, "http://"+h.host+"/?state=nonce", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	_, rest, found := strings.Cut(w.Body.String(), `name="manifest" value="`)
	value, _, closed := strings.Cut(rest, `"`)
	if !found || !closed || w.Code != 200 {
		t.Fatal("missing registration manifest")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(html.UnescapeString(value)), &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["url"]) != `"https://github.com/pamelia/upkeep"` || string(fields["public"]) != "false" || fields["hook_attributes"] != nil || fields["default_events"] != nil {
		t.Fatal("expected a private App with a homepage and no webhook configuration")
	}
}

func TestRegistration(t *testing.T) {
	var m struct {
		Public      bool
		Redirect    string            `json:"redirect_url"`
		Permissions map[string]string `json:"default_permissions"`
	}
	if err := json.Unmarshal([]byte(manifest("http://127.0.0.1:8080")), &m); err != nil {
		t.Fatal(err)
	}
	if m.Public || m.Redirect != "http://127.0.0.1:8080/callback" || len(m.Permissions) != 6 || m.Permissions["issues"] != "read" || m.Permissions["workflows"] != "" || m.Permissions["contents"] != "write" {
		t.Fatal(m)
	}
	exchanges, saves := 0, 0
	h := registration{state: "nonce", host: "127.0.0.1:8123", done: make(chan struct{}),
		exchange: func(_ context.Context, code string) (app, error) {
			exchanges++
			if code != "ok" {
				t.Fatalf("unexpected code %q", code)
			}
			return app{ID: 1, Slug: "demo", Key: "synthetic"}, nil
		},
		save: func(_ context.Context, a app) error {
			saves++
			if saves == 1 {
				return errors.New("SOPS unavailable")
			}
			if a.Key != "synthetic" {
				t.Fatal("missing key on retry")
			}
			return nil
		}}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/?state=nonce", 200}, {"/callback?state=other", 403},
		{"/callback?state=nonce&code=ok", 500}, {"/callback?state=nonce&code=ok", 303},
		{"/callback?state=nonce&code=ok", 410},
	} {
		r := httptest.NewRequest(http.MethodGet, "http://"+h.host+tc.path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want || strings.Contains(w.Body.String(), "synthetic") {
			t.Fatalf("response: %v", w.Code)
		}
		if tc.want == 303 && w.Header().Get("Location") != "https://github.com/apps/demo/installations/new" {
			t.Fatal("incorrect redirect")
		}
	}
	if exchanges != 1 || saves != 2 || h.pending.Key != "" {
		t.Fatal("unexpected credential lifecycle")
	}
}
