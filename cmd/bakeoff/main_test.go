package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSettings(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "vendors.json")

	// Default file missing: empty settings, so mock-only runs still work.
	s, err := loadSettings(missing, false)
	if err != nil || s.R2.Bucket != "" {
		t.Fatalf("missing default file: got %+v, %v", s, err)
	}

	// A file named with -settings must exist.
	if _, err := loadSettings(missing, true); err == nil {
		t.Fatal("expected an error for a missing file named with -settings")
	}

	// A file that exists but is broken is an error either way.
	if err := os.WriteFile(missing, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSettings(missing, false); err == nil {
		t.Fatal("expected an error for a broken settings file")
	}

	// A good file loads.
	if err := os.WriteFile(missing, []byte(`{"r2":{"bucket":"b"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, err := loadSettings(missing, false); err != nil || s.R2.Bucket != "b" {
		t.Fatalf("good file: got %+v, %v", s, err)
	}
}
