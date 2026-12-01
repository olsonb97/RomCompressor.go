package engine

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/olsonb97/romcompressor.go/internal/fileops"
	"golang.org/x/sys/windows"
)

// The stock Windows NSZ executable extracts its bundled Python runtime to TMP.
// Its DLL loader needs room below MAX_PATH for _MEI* and nested module names.
const maxSwitchTempPath = 128

func usableSwitchTemp(path string) bool {
	return filepath.IsAbs(path) && !strings.HasPrefix(path, `\\?\`) &&
		!strings.HasPrefix(path, `\\.\`) && len(utf16.Encode([]rune(path))) <= maxSwitchTempPath
}

func switchTempDir(stage fileops.Stage) (string, func(), error) {
	path, err := filepath.Abs(stage.Path())
	if err != nil {
		return "", nil, err
	}
	if usableSwitchTemp(path) {
		return path, func() {}, nil
	}
	target, err := fileops.Resolve(path)
	if err != nil {
		return "", nil, err
	}
	if usableSwitchTemp(target) {
		return target, func() {}, nil
	}
	// Some volumes provide 8.3 names. Others return the original long spelling.
	extended := `\\?\` + target
	if tail, ok := strings.CutPrefix(target, `\\`); ok {
		extended = `\\?\UNC\` + tail
	}
	wide, err := windows.UTF16PtrFromString(extended)
	if err != nil {
		return "", nil, err
	}
	// Include room for the extended UNC prefix and the NUL terminator.
	var short [maxSwitchTempPath + 8]uint16
	if n, err := windows.GetShortPathName(wide, &short[0], uint32(len(short))); err == nil && n > 0 && int(n) < len(short) {
		alias := strings.TrimPrefix(windows.UTF16ToString(short[:n]), `\\?\`)
		if tail, unc := strings.CutPrefix(alias, `UNC\`); unc {
			alias = `\\` + tail
		}
		if usableSwitchTemp(alias) && stage.CheckAlias(alias) == nil {
			return alias, func() {}, nil
		}
	}
	// Only the link lives outside the selected stage. If the user's temporary
	// directory is itself deeply nested, try its nearest short writable parent.
	parent := filepath.Clean(os.TempDir())
	volumeRoot := filepath.VolumeName(target) + string(filepath.Separator)
	for {
		if usableSwitchTemp(filepath.Join(parent, "rc-0000000000000", "t")) {
			alias, cleanup, aliasErr := makeSwitchTempAlias(parent, target, stage)
			if aliasErr == nil {
				return alias, cleanup, nil
			}
			err = aliasErr
		}
		next := filepath.Dir(parent)
		if next == parent {
			// For example, the TEMP volume may not support reparse points.
			if strings.EqualFold(parent, volumeRoot) || strings.HasPrefix(volumeRoot, `\\`) {
				break
			}
			next = volumeRoot
		}
		parent = next
	}
	if err == nil {
		err = fmt.Errorf("no suitably short temporary directory")
	}
	return "", nil, fmt.Errorf("cannot create a short Windows NSZ scratch path; choose a shorter destination or verification scratch folder, or set TMP to a short writable local NTFS directory: %w", err)
}

func makeSwitchTempAlias(parent, target string, stage fileops.Stage) (string, func(), error) {
	// An ancestor of TMP may be shared. Restrict the new directory and its
	// children to the current user and SYSTEM at the moment of creation.
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)")
	if err != nil {
		return "", nil, err
	}
	dir := filepath.Join(parent, "rc-"+rand.Text()[:13])
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err = windows.CreateDirectory(name, &sa); err != nil {
		return "", nil, err
	}
	info, err := fileops.SnapshotStat(dir, os.Lstat)
	if err != nil {
		return "", nil, err
	}
	link := filepath.Join(dir, "t")
	var owned os.FileInfo
	cleanup := func() {
		if fileops.CheckDirectory(dir, info) != nil {
			return
		}
		if current, err := os.Lstat(link); err == nil && owned != nil && os.SameFile(owned, current) {
			_ = os.Remove(link)
		}
		_ = os.Remove(dir)
	}
	// NTFS junctions work without the Windows symlink privilege. A directory
	// symlink can also reach a network share when the host permits it.
	if !strings.HasPrefix(target, `\\`) {
		err = createSwitchJunction(link, target)
	} else {
		err = os.Symlink(target, link)
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	owned, err = fileops.SnapshotStat(link, os.Lstat)
	if err == nil {
		err = stage.CheckAlias(link)
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return link, cleanup, nil
}

// createSwitchJunction installs an NTFS mount-point reparse record in a new
// directory. The substitute name is absolute, and the optional print name is empty.
func createSwitchJunction(link, target string) error {
	name, err := windows.UTF16FromString(`\??\` + target)
	if err != nil {
		return err
	}
	// 8-byte reparse header, 8-byte mount point header, and two UTF-16 strings.
	size := 16 + 2*len(name) + 2
	if size > windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE {
		return fmt.Errorf("NSZ junction target exceeds the Windows reparse data limit")
	}
	data := make([]byte, size)
	binary.LittleEndian.PutUint32(data, windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(data[4:], uint16(size-8))
	binary.LittleEndian.PutUint16(data[10:], uint16(2*(len(name)-1)))
	binary.LittleEndian.PutUint16(data[12:], uint16(2*len(name)))
	for i, unit := range name {
		binary.LittleEndian.PutUint16(data[16+2*i:], unit)
	}
	if err := os.Mkdir(link, 0700); err != nil {
		return err
	}
	wideLink, err := windows.UTF16PtrFromString(link)
	if err == nil {
		var handle windows.Handle
		handle, err = windows.CreateFile(wideLink, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err == nil {
			var written uint32
			err = windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT, &data[0], uint32(len(data)), nil, 0, &written, nil)
			windows.CloseHandle(handle)
		}
	}
	if err != nil {
		_ = os.Remove(link)
	}
	return err
}
