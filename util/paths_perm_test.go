package util

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsurePrivateDir(t *testing.T) {
	base := t.TempDir()

	fresh := filepath.Join(base, "fresh", "nested")
	if err := EnsurePrivateDir(fresh); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(fresh); info.Mode().Perm() != 0700 {
		t.Errorf("new dir mode = %v, want 0700", info.Mode().Perm())
	}

	legacy := filepath.Join(base, "legacy")
	if err := os.Mkdir(legacy, 0755); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(legacy); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(legacy); info.Mode().Perm() != 0700 {
		t.Errorf("existing 0755 dir not tightened: %v", info.Mode().Perm())
	}
}

func TestGetConfigDirIsPrivate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".config", "stegodon"), 0755); err != nil {
		t.Fatal(err)
	}
	dir, err := GetConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0700 {
		t.Errorf("config dir mode = %v, want 0700", info.Mode().Perm())
	}
}

func TestRestrictFilePermissions(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "database.db")
	if err := os.WriteFile(db, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	RestrictFilePermissions(db, filepath.Join(dir, "missing-wal"))
	if info, _ := os.Stat(db); info.Mode().Perm() != 0600 {
		t.Errorf("file mode = %v, want 0600", info.Mode().Perm())
	}
}
