package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSourceReadiness(t *testing.T) {
	var repo repository
	if err := json.Unmarshal([]byte(`{"metadata":{"generation":2},"status":{"conditions":[{"type":"Ready","status":"True","observedGeneration":2}]}}`), &repo); err != nil {
		t.Fatal(err)
	}
	if !repo.ready() {
		t.Fatal("expected current source")
	}
	repo.Metadata.Generation++
	if repo.ready() {
		t.Fatal("accepted stale source")
	}
}

func TestArtifact(t *testing.T) {
	for _, name := range []string{"src/manifest.yaml", "../outside", "/absolute", "symlink"} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			tw := tar.NewWriter(gz)
			header := tar.Header{Name: name, Mode: 0644, Typeflag: tar.TypeReg, Size: 2}
			if name == "symlink" {
				header.Typeflag = tar.TypeSymlink
				header.Linkname = "../outside"
				header.Size = 0
			}
			if err := tw.WriteHeader(&header); err != nil {
				t.Fatal(err)
			}
			if header.Size > 0 {
				if _, err := tw.Write([]byte("ok")); err != nil {
					t.Fatal(err)
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "source")
			if unpack(buf.Bytes(), "invalid", dir) == nil {
				t.Fatal("accepted wrong digest")
			}
			err := unpack(buf.Bytes(), fmt.Sprintf("sha256:%x", sha256.Sum256(buf.Bytes())), dir)
			if name != "src/manifest.yaml" {
				if err == nil {
					t.Fatal("accepted unsafe archive entry")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || string(data) != "ok" {
				t.Fatalf("unexpected contents: %q, %v", data, err)
			}
		})
	}
}
