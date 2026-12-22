//go:build windows

package sandbox

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type folderIdentity struct {
	Volume uint32 `json:"volume"`
	Index  uint64 `json:"index"`
}

func folderID(h windows.Handle) (folderIdentity, error) {
	var i windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &i); err != nil {
		return folderIdentity{}, err
	}
	return folderIdentity{Volume: i.VolumeSerialNumber, Index: uint64(i.FileIndexHigh)<<32 | uint64(i.FileIndexLow)}, nil
}

type grantRecord struct {
	Profile  string         `json:"profile"`
	SID      string         `json:"sid"`
	Path     string         `json:"path"`
	Rights   string         `json:"rights"`
	Identity folderIdentity `json:"identity"`
	State    string         `json:"state"`
	Time     time.Time      `json:"time"`
}

type grantKey struct {
	sid, path, rights string
	identity          folderIdentity
}

func (r grantRecord) key() grantKey {
	return grantKey{r.SID, strings.ToLower(r.Path), r.Rights, r.Identity}
}

// Use the same no-follow handle for validation, DACL repair and I/O.
// Reads never create the journal or its directory.
func openGrantJournal(path string, write bool) (*os.File, error) {
	access := uint32(windows.GENERIC_READ | windows.WRITE_DAC)
	disposition := uint32(windows.OPEN_EXISTING)
	if write {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		access |= windows.GENERIC_WRITE
		disposition = windows.OPEN_ALWAYS
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return nil, err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, access, windows.FILE_SHARE_READ, &sa, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 || info.NumberOfLinks != 1 {
		windows.CloseHandle(h)
		return nil, errors.New("grant journal must be a regular file without links")
	}
	// Creation attributes are ignored for an existing file.
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("protecting grant journal: %w", err)
	}
	return os.NewFile(uintptr(h), path), nil
}

// Journal records are written by json.Encoder, one per line. Only an
// incomplete JSON value without its closing newline is a recoverable tail.
func parseGrant(line []byte) (grantRecord, error) {
	var r grantRecord
	if err := json.Unmarshal(line, &r); err != nil {
		if !bytes.HasSuffix(line, []byte{'\n'}) && errors.Is(json.NewDecoder(bytes.NewReader(line)).Decode(&r), io.ErrUnexpectedEOF) {
			return r, io.ErrUnexpectedEOF
		}
		return r, err
	}
	if !filepath.IsAbs(r.Path) || r.Profile == "" || r.SID == "" || (r.Rights != "M" && r.Rights != "RX") {
		return r, errors.New("invalid grant journal record")
	}
	switch r.State {
	case "pending", "applied", "removed", "orphaned":
		return r, nil
	default:
		return r, errors.New("unknown grant state")
	}
}

// Leave a torn tail untouched on startup. At the next append, recheck the
// actual bytes under the exclusive writer handle before trimming only that
// fragment. A valid record without a newline must survive.
func (s *appContainerSandbox) positionJournal(f *os.File) error {
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil || end == 0 {
		return err
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], end-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	// One grant, even a fully escaped Windows path, fits in this bound.
	buf := make([]byte, min(end, 1<<20))
	if _, err := f.ReadAt(buf, end-int64(len(buf))); err != nil {
		return err
	}
	start := bytes.LastIndexByte(buf, '\n') + 1
	if start == 0 && int64(len(buf)) != end {
		return errors.New("grant journal tail too long")
	}
	tail := buf[start:]
	_, err = parseGrant(tail)
	if err == nil {
		_, err = f.WriteString("\n")
		return err
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) || s.cfg.Mode != ModeAuto {
		return err
	}
	slog.Warn("sandbox: discarding torn grant journal tail", "bytes", len(tail))
	offset := end - int64(len(tail))
	if err := f.Truncate(offset); err != nil {
		return err
	}
	_, err = f.Seek(offset, io.SeekStart)
	return err
}

// Serialize just the durable transition and the corresponding cache update.
func (s *appContainerSandbox) record(r grantRecord, state string) error {
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	r.State, r.Time = state, time.Now().UTC()
	f, err := openGrantJournal(s.journal, true)
	if err != nil {
		return fmt.Errorf("sandbox: opening grant journal: %w", err)
	}
	if err = s.positionJournal(f); err == nil {
		err = json.NewEncoder(f).Encode(r)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("sandbox: writing grant journal: %w", err)
	}
	if state == "removed" {
		delete(s.grants, r.key())
	} else {
		s.grants[r.key()] = r
	}
	return nil
}

func (s *appContainerSandbox) readGrants() error {
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	current := make(map[grantKey]grantRecord)
	f, err := openGrantJournal(s.journal, false)
	if errors.Is(err, os.ErrNotExist) {
		s.grants = current
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := br.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return err
		}
		if len(line) == 0 {
			break
		}
		r, err := parseGrant(line)
		if errors.Is(err, io.ErrUnexpectedEOF) && s.cfg.Mode == ModeAuto {
			slog.Warn("sandbox: ignoring torn final grant journal record", "line", n)
			break
		}
		if err != nil {
			return fmt.Errorf("reading grant journal line %d: %w", n, err)
		}
		if r.State == "removed" {
			delete(current, r.key())
		} else {
			current[r.key()] = r
		}
	}
	s.grants = current
	return nil
}

func (s *appContainerSandbox) grantState(k grantKey) string {
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	return s.grants[k].State
}

// A snapshot keeps filesystem and ACL work outside the journal lock.
func (s *appContainerSandbox) records(name string) []grantRecord {
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	var records []grantRecord
	for _, r := range s.grants {
		if name == "" || r.Profile == name {
			records = append(records, r)
		}
	}
	return records
}

var (
	errReplaced = errors.New("folder identity changed, skipped")
	deleteACE   = windows.NewLazySystemDLL("advapi32.dll").NewProc("DeleteAce")
)

// Use the same handle to check identity and to read or update the ACL. A
// path lookup after the check could refer to a different folder.
func (r grantRecord) checkGrant(remove bool) (bool, error) {
	p, err := windows.UTF16PtrFromString(r.Path)
	if err != nil {
		return false, err
	}
	access := uint32(windows.FILE_READ_ATTRIBUTES | windows.READ_CONTROL | windows.FILE_LIST_DIRECTORY)
	if remove {
		access |= windows.WRITE_DAC
	}
	h, err := windows.CreateFile(p, access, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(h)
	id, err := folderID(h)
	if err != nil {
		return false, err
	}
	if id != r.Identity {
		return false, errReplaced
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false, err
	}
	sid, err := windows.StringToSid(r.SID)
	if err != nil {
		return false, err
	}
	found := false
	// Delete in reverse so the remaining indexes and ACE order stay intact.
	for i := int(acl.AceCount) - 1; i >= 0; i-- {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(i), &ace); err != nil {
			return false, err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERITED_ACE != 0 ||
			!sid.Equals((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			continue
		}
		if !remove {
			return true, nil
		}
		found = true
		if ok, _, err := deleteACE.Call(uintptr(unsafe.Pointer(acl)), uintptr(i)); ok == 0 {
			return false, err
		}
	}
	if found {
		err = windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
	}
	return found, err
}

// Reconcile resolves interrupted grants independently. A failure on one
// folder must not disable isolation or prevent recovery of other grants.
func (s *appContainerSandbox) Reconcile() error {
	if err := s.readGrants(); err != nil {
		return err
	}
	for _, r := range s.records("") {
		switch r.State {
		case "orphaned":
			slog.Warn("sandbox: orphaned grant needs review", "profile", r.Profile, "sid", r.SID, "original_path", r.Path)
		case "pending":
			if err := s.reconcileGrant(r); err != nil {
				slog.Warn("sandbox: grant still pending", "profile", r.Profile, "path", r.Path, "error", err)
			}
		}
	}
	return nil
}

func (s *appContainerSandbox) reconcileGrant(r grantRecord) error {
	release := s.profiles.lock(r.Profile)
	defer release()
	if s.grantState(r.key()) != "pending" {
		return nil
	}
	present, err := r.checkGrant(false)
	if err != nil {
		return err
	}
	if present {
		return s.record(r, "applied")
	}
	return s.record(r, "removed")
}

func profileSID(name string) (*windows.SID, error) {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var sid *windows.SID
	hr, _, _ := acDeriveSID.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&sid)))
	if hr != 0 || sid == nil {
		return nil, fmt.Errorf("deriving SID for %s: HRESULT 0x%x", name, hr)
	}
	defer windows.FreeSid(sid)
	return sid.Copy()
}

func (s *appContainerSandbox) RevokeWorkspace(ws string) error {
	path, err := filepath.Abs(ws)
	if err != nil {
		return err
	}
	name := s.profileName(path)
	release := s.profiles.lock(name)
	defer release()
	sid, err := profileSID(name)
	if err != nil {
		return err
	}
	var done []grantRecord
	var failures, skipped error
	for _, r := range s.records(name) {
		if r.State == "orphaned" {
			continue
		}
		if r.SID != sid.String() {
			return errors.New("grant SID does not match the workspace profile")
		}
		unlock := s.folders.lock(r.Identity)
		_, err := r.checkGrant(true)
		unlock()
		switch {
		case errors.Is(err, errReplaced):
			r.State = "orphaned"
			skipped = errors.Join(skipped, fmt.Errorf("orphaned grant for %s at original path %s: %w", r.SID, r.Path, err))
		case err != nil:
			failures = errors.Join(failures, fmt.Errorf("revoking %s: %w", r.Path, err))
			continue
		}
		done = append(done, r)
	}
	// Keep the profile and journal available for retry on an I/O failure.
	if failures != nil {
		return errors.Join(failures, skipped)
	}
	if _, cached := s.sids.Load(name); len(done) == 0 && !cached {
		return nil
	}
	n, _ := windows.UTF16PtrFromString(name)
	hr, _, _ := acDeleteProfile.Call(uintptr(unsafe.Pointer(n)))
	if hr != 0 && hr != 0x80070002 && hr != 0x80070003 && hr != 0x80070490 {
		return errors.Join(skipped, fmt.Errorf("deleting profile %s: HRESULT 0x%x", name, hr))
	}
	s.sids.Delete(name)
	for _, r := range done {
		state := "removed"
		if r.State == "orphaned" {
			state = "orphaned"
		}
		if err := s.record(r, state); err != nil {
			return errors.Join(skipped, err)
		}
	}
	return skipped
}
