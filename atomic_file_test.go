package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAtomicManifestReplacementPreservesCompletedContent(t *testing.T) {
	dir := t.TempDir()
	destination := filepath.Join(dir, "manifest.json")
	source := filepath.Join(dir, "staged.json")
	if err := os.WriteFile(destination, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := replaceAtomicFile(source, destination); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(destination)
	if err != nil || string(data) != "new" {
		t.Fatalf("content=%q err=%v", data, err)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatal("staged file was not consumed")
	}
}
