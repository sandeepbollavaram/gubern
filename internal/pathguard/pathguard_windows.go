//go:build windows

package pathguard

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CheckSpelling refuses the Windows path forms pathguard can't reason
// about: a NUL byte; the device namespaces (\\?\, \\.\, \??\ and their
// forward-slash spellings), which skip Win32 normalisation and reach
// devices and volumes directly; an alternate data stream (any ':' after the
// drive letter, so "f::$DATA" and "f:stream" both); and a UNC path to this
// computer (\\localhost\c$\...), another name for a local file that no
// final-path lookup turns back into its drive form.
func CheckSpelling(p string) error {
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("%w: %q contains a NUL byte", ErrSpelling, p)
	}
	s := strings.ReplaceAll(p, "/", `\`)
	for _, pre := range []string{`\\?\`, `\\.\`, `\??\`} {
		if strings.HasPrefix(s, pre) {
			return fmt.Errorf("%w: %q uses the Windows device namespace", ErrSpelling, p)
		}
	}
	rest := s
	if len(s) >= 2 && s[1] == ':' && isLetter(s[0]) {
		rest = s[2:]
	}
	if strings.ContainsRune(rest, ':') {
		return fmt.Errorf("%w: %q names an alternate data stream", ErrSpelling, p)
	}
	if strings.HasPrefix(s, `\\`) {
		host, _, _ := strings.Cut(s[2:], `\`)
		if isThisComputer(host) {
			return fmt.Errorf("%w: %q is a network path back to this computer", ErrSpelling, p)
		}
	}
	return nil
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// isThisComputer reports whether a UNC host names this machine.
func isThisComputer(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	h = strings.TrimRight(h, ".") // "localhost." is localhost
	if h == "" || h == "localhost" || h == "?" {
		return true
	}
	// IPv6 literals in UNC form: 0--1.ipv6-literal.net is ::1, and an "s"
	// stands for the "%" of a zone index: fe80--1s8.ipv6-literal.net is
	// fe80::1%8. net.ParseIP rejects the zone, so a link-local address of
	// this machine used to pass as a foreign host (second E3 review, R2-1);
	// netip parses it, and the zone is dropped before comparing.
	literal := false
	if strings.HasSuffix(h, ".ipv6-literal.net") {
		literal = true
		h = strings.ReplaceAll(strings.TrimSuffix(h, ".ipv6-literal.net"), "-", ":")
		if i := strings.IndexByte(h, 's'); i >= 0 {
			h = h[:i] + "%" + h[i+1:]
		}
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.WithZone("").Unmap()
		if addr.IsLoopback() || addr.IsUnspecified() {
			return true
		}
		if addrs, err := net.InterfaceAddrs(); err == nil {
			for _, a := range addrs {
				n, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				if ia, ok := netip.AddrFromSlice(n.IP); ok && ia.Unmap() == addr {
					return true
				}
			}
		} else {
			return true // can't tell: fail closed
		}
		return false
	}
	if literal {
		return true // an IPv6 literal that doesn't parse: refuse it
	}
	if name, err := os.Hostname(); err == nil {
		name = strings.ToLower(name)
		if h == name || strings.HasPrefix(h, name+".") {
			return true
		}
	}
	return false
}

// trimElements drops the trailing dots and spaces of each path element, as
// Win32 path normalisation does ("gubern.cue. " opens gubern.cue). "." and
// ".." are left alone.
func trimElements(p string) string {
	s := strings.ReplaceAll(p, "/", `\`)
	parts := strings.Split(s, `\`)
	for i, part := range parts {
		if part == "." || part == ".." || part == "" {
			continue
		}
		if i == 0 && len(part) == 2 && part[1] == ':' {
			continue
		}
		t := strings.TrimRight(part, ". ")
		if t == "" {
			// An element of only dots and spaces: leave it for Abs/Clean.
			continue
		}
		parts[i] = t
	}
	return strings.Join(parts, `\`)
}

// finalPath opens p (following links and junctions) and returns the path
// Windows reports for the open handle: long names, real case, the target of
// every junction, symlink and substituted drive.
func finalPath(p string) (string, error) {
	u, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(u, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h) //nolint:errcheck // read-only handle
	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), volumeNameDOS)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buf)) {
			return stripDevicePrefix(windows.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, n+1)
	}
}

// stripDevicePrefix turns \\?\C:\x and \??\C:\x into C:\x, and
// \\?\UNC\server\share into \\server\share. Other device paths (a volume
// GUID with no drive letter) are kept as they are.
func stripDevicePrefix(p string) string {
	for _, pre := range []string{`\\?\`, `\??\`} {
		if !strings.HasPrefix(p, pre) {
			continue
		}
		r := p[len(pre):]
		if len(r) >= 4 && strings.EqualFold(r[:4], `UNC\`) {
			return `\\` + r[4:]
		}
		if len(r) >= 2 && r[1] == ':' && isLetter(r[0]) {
			return r
		}
	}
	return p
}

// volumeNameDOS asks GetFinalPathNameByHandle for a drive-letter path
// (VOLUME_NAME_DOS, FILE_NAME_NORMALIZED); x/sys does not name it.
const volumeNameDOS = 0x0

// linkCount returns how many names (hard links) the file p has.
func linkCount(p string) (uint32, bool) {
	u, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, false
	}
	h, err := windows.CreateFile(u, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(h) //nolint:errcheck // read-only handle
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return 0, false
	}
	return info.NumberOfLinks, true
}

// PlainAbs reports whether p is an ordinary drive path (X:\...) in an
// accepted spelling: never a UNC path, a device path or a stream.
func PlainAbs(p string) bool {
	return len(p) >= 3 && isLetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') && CheckSpelling(p) == nil
}

// localFromUNC turns a UNC path back to this computer's administrative
// share (\host\D$\x, with host this machine) into its drive form (D:\x),
// so a final path that kept the UNC form still compares with the protected
// set (second E3 review, R2-1). Any other share on this computer is an
// alias pathguard can't map: it is refused. Paths to other machines, and
// drive paths, are returned as they are.
func localFromUNC(p string) (string, error) {
	if !strings.HasPrefix(p, `\`) {
		return p, nil
	}
	host, rest, _ := strings.Cut(p[2:], `\`)
	if !isThisComputer(host) {
		return p, nil
	}
	share, tail, _ := strings.Cut(rest, `\`)
	if len(share) == 2 && isLetter(share[0]) && share[1] == '$' {
		return share[:1] + `:\` + tail, nil
	}
	return "", fmt.Errorf("%w: %q is a share on this computer", ErrSpelling, p)
}

// openNoTruncate opens name for writing without truncating it, creating it
// when it doesn't exist. created reports which happened. The open follows
// links and junctions as a write would, so the handle is the file a write
// would change.
func openNoTruncate(name string) (f *os.File, created bool, err error) {
	u, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	// DELETE access, so a file this call created in a protected place can
	// be removed again through the same handle.
	h, err := windows.CreateFile(u, windows.GENERIC_WRITE|windows.DELETE, share, nil,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err == nil {
		return os.NewFile(uintptr(h), name), true, nil
	}
	if err != windows.ERROR_FILE_EXISTS && err != windows.ERROR_ALREADY_EXISTS {
		return nil, false, &os.PathError{Op: "open", Path: name, Err: err}
	}
	h, err = windows.CreateFile(u, windows.GENERIC_WRITE, share, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, false, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(h), name), false, nil
}

// handlePath is the final path of an open file, in drive form where it is
// on this computer.
func handlePath(f *os.File) (string, error) {
	h := windows.Handle(f.Fd())
	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), volumeNameDOS)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buf)) {
			return localFromUNC(stripDevicePrefix(windows.UTF16ToString(buf[:n])))
		}
		buf = make([]uint16, n+1)
	}
}

// handleLinkCount is the number of names of the open file.
func handleLinkCount(f *os.File) (uint32, bool) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return 0, false
	}
	return info.NumberOfLinks, true
}

// fileDispositionInfo is FILE_DISPOSITION_INFO (a BOOLEAN).
type fileDispositionInfo struct{ DeleteFile uint8 }

// removeCreated deletes the file behind f, which this package just created,
// through its handle: the name may already point somewhere else.
func removeCreated(f *os.File, _ string) {
	info := fileDispositionInfo{DeleteFile: 1}
	_ = windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileDispositionInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
}
