package fileops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsLongPathPublication(t *testing.T) {
	dir := t.TempDir()
	for len(dir) <= 280 {
		dir = filepath.Join(dir, "long directory component")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Windows normally resolves forward slashes and dot components before
	// opening a file. Extended-length paths must do that normalization first.
	parent := filepath.ToSlash(dir) + "/../" + filepath.Base(dir)
	resolved, err := Resolve(parent)
	if err != nil || !strings.EqualFold(resolved, dir) {
		t.Fatalf("resolve long directory: %q, %v", resolved, err)
	}
	staged, published := parent+"/staged", parent+"/published"
	if err := os.WriteFile(filepath.Join(dir, "staged"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "published"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Publish(staged, published); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected existing destination: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "published")); err != nil || string(got) != "existing" {
		t.Fatalf("existing output changed: %q, %v", got, err)
	}
	if err := Publish(staged, parent+"/new"); err != nil {
		t.Fatalf("publish long file: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "new")); err != nil || string(got) != "new" {
		t.Fatalf("published data: %q, %v", got, err)
	}
	folder := filepath.Join(dir, "stage-folder")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Publish(folder, parent+"/output-folder"); err != nil {
		t.Fatalf("publish long directory: %v", err)
	}
}
