package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/olsonb97/romcompressor.go/internal/fileops"
)

func TestWindowsSwitchTempPathBudget(t *testing.T) {
	// Each supplementary character uses two UTF-16 code units.
	prefix := `C:\` + strings.Repeat("x", maxSwitchTempPath-5)
	if !usableSwitchTemp(prefix+"🎮") || usableSwitchTemp(prefix+"🎮x") ||
		usableSwitchTemp(`\\?\C:\short`) || usableSwitchTemp("relative") {
		t.Fatal("accepted an unsafe Windows runtime path or rejected the length boundary")
	}
}

func TestWindowsSwitchTempAliasOwnership(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, strings.Repeat("long-path", 18))
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	stage, err := fileops.NewStage(target, "nsz-")
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Cleanup()
	if _, _, err := makeSwitchTempAlias(parent, target, stage); err == nil {
		t.Fatal("alias to the stage's parent was accepted")
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 1 {
		t.Fatalf("failed alias left artifacts: %v, %v", entries, err)
	}
	one, cleanup, err := makeSwitchTempAlias(parent, stage.Path(), stage)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	two, cleanTwo, err := makeSwitchTempAlias(parent, stage.Path(), stage)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanTwo()
	if filepath.Dir(one) == filepath.Dir(two) || stage.CheckAlias(one) != nil || stage.CheckAlias(two) != nil {
		t.Fatal("simultaneous aliases did not independently reach the selected stage")
	}
	sentinel := filepath.Join(stage.Path(), "original")
	if err := os.WriteFile(filepath.Join(one, "original"), []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanTwo()
	if _, err := os.Lstat(filepath.Dir(two)); !os.IsNotExist(err) {
		t.Fatalf("second alias directory survived cleanup: %v", err)
	}
	// The outer directory is still ours, but its link may have been replaced.
	three, cleanThree, err := makeSwitchTempAlias(parent, stage.Path(), stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(three, three+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(three, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanThree()
	if data, err := os.ReadFile(three); err != nil || string(data) != "kept" {
		t.Fatalf("removed replacement link entry: %v", err)
	}
	moved := filepath.Dir(one) + "-moved"
	if err := os.Rename(filepath.Dir(one), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Dir(one), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(one, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanup()
	for name, want := range map[string]string{one: "replacement", sentinel: "kept"} {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Fatalf("cleanup changed a replacement or the selected stage: %v", err)
		}
	}
}
