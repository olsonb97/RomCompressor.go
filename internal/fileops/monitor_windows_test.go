package fileops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsScanDuringPendingDirectoryDeletion(t *testing.T) {
	stage := t.TempDir()
	child := filepath.Join(stage, "removing")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := windows.UTF16PtrFromString(child)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(path, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	remove := [4]byte{1}
	if err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo, &remove[0], uint32(len(remove))); err != nil {
		t.Fatal(err)
	}
	if !scratchDeletePending(child) || scratchEntryGone(child, windows.ERROR_ACCESS_DENIED, false) {
		t.Fatal("live and final scans failed to distinguish an outstanding deletion")
	}
	if err := scan(t.Context(), stage, 1, 5, true, true); err != nil {
		t.Fatalf("live scan rejected the deleting directory: %v", err)
	}
	if err := scan(t.Context(), child, 1, 5, true, true); err == nil {
		t.Fatal("live scan accepted a deleting staging root")
	}
	if err := os.WriteFile(filepath.Join(stage, "still-present"), []byte{1, 2}, 0600); err != nil {
		t.Fatal(err)
	}
	if err := scan(t.Context(), stage, 1, 5, true, true); err == nil || !strings.Contains(err.Error(), "output limit") {
		t.Fatalf("live scan missed over-budget data next to the deleting directory: %v", err)
	}
}

func TestWindowsScanRejectsPersistentAccessDenial(t *testing.T) {
	stage := t.TempDir()
	child := filepath.Join(stage, "unreadable")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(child, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	previous, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	deny, err := windows.SecurityDescriptorFromString("D:P(D;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := deny.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(child, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.SetNamedSecurityInfo(child, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, previous, nil); err != nil {
			t.Error(err)
		}
	})
	if scratchDeletePending(child) {
		t.Fatal("OS access denial was classified as pending deletion")
	}
	for _, live := range []bool{true, false} {
		if err := scan(t.Context(), stage, 20, 5, live, true); err == nil {
			t.Fatalf("accepted unreadable directory (live = %v)", live)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := scan(ctx, stage, 20, 5, true, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled scan: %v", err)
	}
}
