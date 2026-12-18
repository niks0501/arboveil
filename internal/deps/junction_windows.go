//go:build windows

package deps

import (
	"encoding/binary"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

const (
	fsctlSetReparsePoint    = 0x000900A4
	fsctlGetReparsePoint    = 0x000900A8
	ioReparseTagMountPoint  = 0xA0000003
	maxReparseDataBufferLen = 16 * 1024
)

// CreateJunction creates an NTFS Directory Junction (IO_REPARSE_TAG_MOUNT_POINT) natively via Win32
// without requiring Administrator privileges or spawning cmd.exe.
func CreateJunction(linkPath, targetPath string) error {
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return err
	}
	absLink, err := filepath.Abs(linkPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absLink), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(absLink, 0o755); err != nil {
		return fmt.Errorf("failed to create junction directory %s: %w", absLink, err)
	}

	linkUTF16, err := windows.UTF16PtrFromString(absLink)
	if err != nil {
		_ = windows.RemoveDirectory(linkUTF16)
		return err
	}

	handle, err := windows.CreateFile(
		linkUTF16,
		windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		_ = windows.RemoveDirectory(linkUTF16)
		return fmt.Errorf("CreateFileW for junction failed: %w", err)
	}
	defer func() {
		if handle != 0 {
			_ = windows.CloseHandle(handle)
		}
	}()

	// NTFS mount points require the NT namespace prefix "\??\" in SubstituteName.
	substName := `\??\` + filepath.Clean(absTarget)
	printName := filepath.Clean(absTarget)

	substUTF16 := utf16.Encode([]rune(substName))
	printUTF16 := utf16.Encode([]rune(printName))

	substBytes := uint16(len(substUTF16) * 2)
	printBytes := uint16(len(printUTF16) * 2)

	// Header: ReparseTag(4) + ReparseDataLength(2) + Reserved(2) = 8 bytes
	// MountPointBuffer: SubstituteNameOffset(2) + SubstituteNameLength(2) + PrintNameOffset(2) + PrintNameLength(2) = 8 bytes
	// PathBuffer: substUTF16 + NUL(2) + printUTF16 + NUL(2)
	pathBufBytes := int(substBytes) + 2 + int(printBytes) + 2
	reparseDataLen := uint16(8 + pathBufBytes)
	buf := make([]byte, 8+int(reparseDataLen))

	binary.LittleEndian.PutUint32(buf[0:4], ioReparseTagMountPoint)
	binary.LittleEndian.PutUint16(buf[4:6], reparseDataLen)
	binary.LittleEndian.PutUint16(buf[6:8], 0)

	binary.LittleEndian.PutUint16(buf[8:10], 0)
	binary.LittleEndian.PutUint16(buf[10:12], substBytes)
	binary.LittleEndian.PutUint16(buf[12:14], substBytes+2)
	binary.LittleEndian.PutUint16(buf[14:16], printBytes)

	off := 16
	for _, u := range substUTF16 {
		binary.LittleEndian.PutUint16(buf[off:off+2], u)
		off += 2
	}
	off += 2 // NUL terminator
	for _, u := range printUTF16 {
		binary.LittleEndian.PutUint16(buf[off:off+2], u)
		off += 2
	}
	// trailing 2 zero bytes already NUL

	var returned uint32
	err = windows.DeviceIoControl(
		handle,
		fsctlSetReparsePoint,
		&buf[0],
		uint32(len(buf)),
		nil,
		0,
		&returned,
		nil,
	)
	if err != nil {
		_ = windows.CloseHandle(handle)
		handle = 0
		_ = windows.RemoveDirectory(linkUTF16)
		return fmt.Errorf("FSCTL_SET_REPARSE_POINT failed: %w", err)
	}
	return nil
}

// IsJunction reports whether path is a Windows NTFS reparse point (junction or directory symlink).
func IsJunction(path string) (bool, error) {
	pUTF16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	attrs, err := windows.GetFileAttributes(pUTF16)
	if err != nil {
		if os.IsNotExist(err) || err == windows.ERROR_FILE_NOT_FOUND || err == windows.ERROR_PATH_NOT_FOUND {
			return false, nil
		}
		return false, err
	}
	return attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0, nil
}

// ReadJunctionTarget returns the resolved target path of an NTFS junction or symlink.
func ReadJunctionTarget(path string) (string, error) {
	pUTF16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(
		pUTF16,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return "", err
	}
	defer func() {
		if handle != 0 {
			_ = windows.CloseHandle(handle)
		}
	}()

	buf := make([]byte, maxReparseDataBufferLen)
	var returned uint32
	if err := windows.DeviceIoControl(
		handle,
		fsctlGetReparsePoint,
		nil,
		0,
		&buf[0],
		uint32(len(buf)),
		&returned,
		nil,
	); err != nil {
		return "", err
	}
	if returned < 16 {
		return "", fmt.Errorf("short reparse buffer (%d bytes)", returned)
	}
	tag := binary.LittleEndian.Uint32(buf[0:4])
	if tag != ioReparseTagMountPoint {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		return strings.TrimPrefix(target, `\??\`), nil
	}
	substOff := int(binary.LittleEndian.Uint16(buf[8:10]))
	substLen := int(binary.LittleEndian.Uint16(buf[10:12]))
	start := 16 + substOff
	end := start + substLen
	if end > int(returned) || substLen%2 != 0 {
		return "", fmt.Errorf("malformed mount point reparse buffer")
	}
	u16 := make([]uint16, substLen/2)
	for i := 0; i < len(u16); i++ {
		u16[i] = binary.LittleEndian.Uint16(buf[start+i*2 : start+i*2+2])
	}
	target := string(utf16.Decode(u16))
	target = strings.TrimPrefix(target, `\??\`)
	return filepath.Clean(target), nil
}

// UnlinkJunctionSafe removes an NTFS junction using Win32 RemoveDirectoryW without ever traversing into its target.
func UnlinkJunctionSafe(path string) error {
	isJ, err := IsJunction(path)
	if err != nil {
		return err
	}
	if !isJ {
		return fmt.Errorf("refusing to unlink %s: not an NTFS reparse point", path)
	}
	pUTF16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	// Clear READONLY attribute on the junction entry itself (not its target) if present so RemoveDirectoryW succeeds.
	if attrs, gerr := windows.GetFileAttributes(pUTF16); gerr == nil && attrs&windows.FILE_ATTRIBUTE_READONLY != 0 {
		_ = windows.SetFileAttributes(pUTF16, attrs&^windows.FILE_ATTRIBUTE_READONLY)
	}
	if err := windows.RemoveDirectory(pUTF16); err != nil {
		return fmt.Errorf("RemoveDirectoryW(%s) failed: %w", path, err)
	}
	return nil
}

// SetReadOnlyTree applies a Windows deny-write ACL (denying file creation, subdirectory creation,
// writes, and child deletion across directories and files while keeping WRITE_DAC for owner cleanup)
// and sets FILE_ATTRIBUTE_READONLY on files inside root.
func SetReadOnlyTree(root string) error {
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		pUTF16, uerr := windows.UTF16PtrFromString(p)
		if uerr != nil {
			return uerr
		}
		attrs, gerr := windows.GetFileAttributes(pUTF16)
		if gerr != nil {
			return gerr
		}
		return windows.SetFileAttributes(pUTF16, attrs|windows.FILE_ATTRIBUTE_READONLY)
	}); err != nil {
		return err
	}

	everyoneSID, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		return fmt.Errorf("CreateWellKnownSid(World) failed: %w", err)
	}

	// Win32 access bits (winnt.h): FILE_WRITE_DATA (0x2) doubles as FILE_ADD_FILE on directories,
	// FILE_APPEND_DATA (0x4) doubles as FILE_ADD_SUBDIRECTORY, and FILE_DELETE_CHILD is 0x40.
	// READ_CONTROL, SYNCHRONIZE, and owner WRITE_DAC remain intact so ClearReadOnlyTree can restore
	// inherited permissions when purging the cache.
	const fileDeleteChild = 0x00000040
	const denyWriteMask = windows.FILE_WRITE_DATA |
		windows.FILE_APPEND_DATA |
		windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES |
		fileDeleteChild

	entries := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: denyWriteMask,
			AccessMode:        windows.DENY_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(everyoneSID),
			},
		},
		{
			AccessPermissions: windows.GENERIC_READ | windows.GENERIC_EXECUTE,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(everyoneSID),
			},
		},
	}

	// Merge our deny-write + read-execute ACEs with the directory's current DACL so owner/SYSTEM
	// permissions (including WRITE_DAC) stay preserved.
	sd, err := windows.GetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("GetNamedSecurityInfo(%s) failed: %w", root, err)
	}
	existingDACL, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("extracting DACL for %s failed: %w", root, err)
	}
	newDACL, err := windows.ACLFromEntries(entries, existingDACL)
	if err != nil {
		return fmt.Errorf("ACLFromEntries(%s) failed: %w", root, err)
	}

	if err := windows.SetNamedSecurityInfo(
		root,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
		nil,
		nil,
		newDACL,
		nil,
	); err != nil {
		return fmt.Errorf("SetNamedSecurityInfo(deny-write %s) failed: %w", root, err)
	}
	return nil
}

// ClearReadOnlyTree removes the pool's deny-write DACL entries and FILE_ATTRIBUTE_READONLY attributes
// so cached pools can be purged cleanly.
func ClearReadOnlyTree(root string) error {
	if _, err := os.Stat(root); err != nil {
		return nil
	}
	// Restore clean inherited DACL on the root and propagate to children by granting full control to current owner
	// with UNPROTECTED_DACL_SECURITY_INFORMATION + empty explicit DACL.
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			resetDirDACL(p)
		}
		return nil
	})
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		pUTF16, uerr := windows.UTF16PtrFromString(p)
		if uerr != nil {
			return nil
		}
		if attrs, gerr := windows.GetFileAttributes(pUTF16); gerr == nil && attrs&windows.FILE_ATTRIBUTE_READONLY != 0 {
			_ = windows.SetFileAttributes(pUTF16, attrs&^windows.FILE_ATTRIBUTE_READONLY)
		}
		return nil
	})
}

func resetDirDACL(dir string) {
	tok := windows.GetCurrentProcessToken()
	tu, err := tok.GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		return
	}
	entries := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.SET_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(tu.User.Sid),
			},
		},
	}
	cleanACL, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return
	}
	_ = windows.SetNamedSecurityInfo(
		dir,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		cleanACL,
		nil,
	)
}

// DetectFilesystem returns the Windows volume filesystem name (e.g. "NTFS" or "ReFS").
func DetectFilesystem(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "unknown"
	}
	pUTF16, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return "unknown"
	}
	volBuf := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(pUTF16, &volBuf[0], uint32(len(volBuf))); err != nil {
		return "unknown"
	}
	fsName := make([]uint16, windows.MAX_PATH+1)
	var serial, maxComp, flags uint32
	if err := windows.GetVolumeInformation(&volBuf[0], nil, 0, &serial, &maxComp, &flags, &fsName[0], uint32(len(fsName))); err != nil {
		return "unknown"
	}
	return windows.UTF16ToString(fsName)
}

// TryCoWClone returns (false, nil) on Windows so the engine falls back to the immutable Tier 3 hash pool.
// ReFS block cloning (FSCTL_DUPLICATE_EXTENTS_TO_FILE) is not yet implemented.
func TryCoWClone(srcDir, dstDir string) (bool, error) {
	return false, nil
}
