package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncryptedSecret(t *testing.T) {
	for _, tool := range []string{"sops", "age-keygen"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("SOPS integration requires " + tool)
		}
	}
	dir := t.TempDir()
	t.Chdir(dir)
	key := filepath.Join(dir, "identity")
	if err := exec.Command("age-keygen", "-o", key).Run(); err != nil {
		t.Fatal(err)
	}
	pub, err := exec.Command("age-keygen", "-y", key).Output()
	if err != nil {
		t.Fatal(err)
	}
	config := "creation_rules:\n  - path_regex: '\\.sops\\.ya?ml$'\n    encrypted_regex: '^(data|stringData)$'\n    age: " + strings.TrimSpace(string(pub)) + "\n"
	if err = os.WriteFile(".sops.yaml", []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	const path = "app.sops.yaml"
	sample := app{ID: 5, Slug: "test-bot", Key: "-----BEGIN PRIVATE KEY-----\nfixture\n-----END PRIVATE KEY-----\n"}
	if _, err = encryptedSecret(context.Background(), path, "demo", sample); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("preflight wrote a file")
	}
	if err = encrypt(context.Background(), path, "demo", sample); err != nil {
		t.Fatal(err)
	}
	if err = encrypt(context.Background(), path, "demo", sample); err == nil {
		t.Fatal("overwrote a secret")
	}
	t.Setenv("SOPS_AGE_KEY_FILE", key)
	plain, err := exec.Command("sops", "decrypt", path).Output()
	if err != nil || !strings.Contains(string(plain), "fixture") || !strings.Contains(string(plain), "namespace: demo") {
		t.Fatal("encrypted Secret failed round trip")
	}
}
