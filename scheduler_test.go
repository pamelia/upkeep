package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSlotAndRestart(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	slot, ok := scanSlot(now, 58)
	if !ok || slot != now.Add(-3*time.Minute).Unix() {
		t.Fatal(slot, ok)
	}
	if _, ok = scanSlot(now.Add(2*time.Minute), 58); ok {
		t.Fatal("late scan")
	}
	dir := t.TempDir()
	for _, want := range []string{"", "already_claimed"} {
		if got, err := claim(dir, slot, now); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if got, _ := claim(dir, slot+3600, now); got != "outside_window" {
		t.Fatal("future trigger")
	}
	if got, err := claim(dir, slot+3600, now.Add(time.Hour)); got != "" || err != nil {
		t.Fatal(got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "last-scan"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(dir, slot, now); err == nil {
		t.Fatal("corrupt claim")
	}
}
func TestDeadline(t *testing.T) {
	if err := bounded(context.Background(), 100*time.Millisecond, "sh", "-c", "sleep 10 & wait"); err == nil {
		t.Fatal("missing deadline")
	}
}
