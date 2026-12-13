package automation

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCredentialScope(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadApp(dir); err == nil {
		t.Fatal("accepted missing identity")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	private := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	for name, value := range map[string]string{"app-id": "123", "slug": "demo", "private-key.pem": string(private)} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := LoadApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(a.token, ".")
	if len(parts) != 3 {
		t.Fatal("malformed JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig) != nil {
		t.Fatal("invalid JWT signature")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct{ Iss, Iat, Exp int64 }
	now := time.Now().Unix()
	if err != nil || json.Unmarshal(payload, &claims) != nil || claims.Iss != 123 || claims.Exp <= now || claims.Exp > now+600 || claims.Iat >= now {
		t.Fatal("wrong JWT claims")
	}
	f := setup(t)
	f.expectProposer = true
	out := filepath.Join(dir, "token")
	if err = f.r.app.Prepare(context.Background(), repo, out, false); err != nil {
		t.Fatal(err)
	}
	if err = f.r.app.Prepare(context.Background(), repo, out, true); err == nil {
		t.Fatal("replaced existing token")
	}
	b, err := os.ReadFile(out)
	st, statErr := os.Stat(out)
	if err != nil || statErr != nil || string(b) != "read" || st.Mode().Perm() != 0600 {
		t.Fatal("wrong credentials or mode")
	}
}
