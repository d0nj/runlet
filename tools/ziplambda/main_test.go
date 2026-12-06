package main

import (
	"archive/zip"
	"bytes"
	"io"
	"path/filepath"
	"testing"
	"os"
)

func TestPackageBootstrap(t *testing.T) {
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "bootstrap")
	dstPath := filepath.Join(tmp, "webhook.zip")
	wantBytes := []byte("elf-binary-payload")

	if err := os.WriteFile(srcPath, wantBytes, 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}

	if err := packageBootstrap(srcPath, dstPath); err != nil {
		t.Fatalf("package bootstrap: %v", err)
	}

	zr, err := zip.OpenReader(dstPath)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()

	if len(zr.File) != 1 {
		t.Fatalf("got %d entries, want 1", len(zr.File))
	}
	entry := zr.File[0]
	if entry.Name != "bootstrap" {
		t.Fatalf("got entry name %q, want bootstrap", entry.Name)
	}
	if entry.Mode().Perm() != 0o755 {
		t.Fatalf("got permissions %o, want 0755", entry.Mode().Perm())
	}

	rc, err := entry.Open()
	if err != nil {
		t.Fatalf("open entry: %v", err)
	}
	defer rc.Close()

	gotBytes, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read entry: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("got payload %q, want %q", gotBytes, wantBytes)
	}
}
