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
	"slices"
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

// stateRevoking marks a permission whose removal failed (a file in the way,
// say). It may still be in force: the next removal and the next start try
// again, and until it is gone the workspace's path gets a new profile, as for
// an orphaned one.
const stateRevoking = "revoking"

type grantRecord struct {
	Profile  string         `json:"profile"`
	SID      string         `json:"sid"`
	Path     string         `json:"path"`
	Rights   string         `json:"rights"`
	Identity folderIdentity `json:"identity"`
	State    string         `json:"state"`
	// Revoking is how stateRevoking is written: as a pending record with this
	// mark. An earlier version, which doesn't know that state, then reads a
	// journal it can use instead of giving up isolation.
	Revoking bool      `json:"revoking,omitempty"`
	Time     time.Time `json:"time"`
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
		_ = windows.CloseHandle(h)
		return nil, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 || info.NumberOfLinks != 1 {
		_ = windows.CloseHandle(h)
		return nil, errors.New("grant journal must be a regular file without links")
	}
	// Creation attributes are ignored for an existing file.
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("protecting grant journal: %w", err)
	}
	return os.NewFile(uintptr(h), path), nil
}

// Journal records are written by json.Encoder, one per line. Only an
// incomplete JSON value without its closing newline is a recoverable tail.
// After a power cut the file can have its new length but not its new bytes,
// which then read as zeros, so a tail that ends in zeros is torn too. Losing
// it is safe: each step is written through to disk before the next one
// starts, so an unfinished record is for a step that never followed.
func parseGrant(line []byte) (grantRecord, error) {
	var r grantRecord
	if written := bytes.TrimRight(line, "\x00"); len(written) < len(line) {
		err := json.Unmarshal(written, &r)
		if len(written) == 0 || err == nil || errors.Is(json.NewDecoder(bytes.NewReader(written)).Decode(&r), io.ErrUnexpectedEOF) {
			return grantRecord{}, io.ErrUnexpectedEOF
		}
		return grantRecord{}, err
	}
	if err := json.Unmarshal(line, &r); err != nil {
		if !bytes.HasSuffix(line, []byte{'\n'}) && errors.Is(json.NewDecoder(bytes.NewReader(line)).Decode(&r), io.ErrUnexpectedEOF) {
			return r, io.ErrUnexpectedEOF
		}
		return r, err
	}
	if !filepath.IsAbs(r.Path) || r.Profile == "" || r.SID == "" || (r.Rights != "M" && r.Rights != "RX") {
		return r, errors.New("invalid grant journal record")
	}
	if r.Revoking {
		if r.State != "pending" {
			return r, errors.New("unknown grant state")
		}
		r.State, r.Revoking = stateRevoking, false
	}
	switch r.State {
	case "pending", "applied", "removed", "orphaned", stateRevoking:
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
	line := r
	if state == stateRevoking {
		line.State, line.Revoking = "pending", true
	}
	if err = s.positionJournal(f); err == nil {
		err = json.NewEncoder(f).Encode(line)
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
	errReplaced  = errors.New("folder identity changed, skipped")
	errGone      = errors.New("no folder at the recorded path")
	deleteACE    = windows.NewLazySystemDLL("advapi32.dll").NewProc("DeleteAce")
	openFileByID = windows.NewLazySystemDLL("kernel32.dll").NewProc("OpenFileById")
)

// Use the same handle to check identity and to read or update the ACL. A
// path lookup after the check could refer to a different folder.
func (r grantRecord) checkGrant(remove bool) (bool, error) {
	p, err := windows.UTF16PtrFromString(r.Path)
	if err != nil {
		return false, err
	}
	access := uint32(grantAccess)
	if remove {
		access |= windows.WRITE_DAC
	}
	// Sharing everything: a command may hold its folder open for writing, and
	// must not be able to keep its permission that way. What the handle is
	// open on is checked by identity, so a rename meanwhile changes nothing.
	h, err := windows.CreateFile(p, access, shareAll, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, errGone
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	return r.checkHandle(h, remove)
}

func (r grantRecord) checkHandle(h windows.Handle, remove bool) (bool, error) {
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

// grantAccess is enough to read a folder's permissions. None of it takes part
// in Windows' sharing rules, so a handle that shares nothing can't keep a
// permission in place.
const grantAccess = windows.FILE_READ_ATTRIBUTES | windows.READ_CONTROL

const shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

// fileIDDescriptor is FILE_ID_DESCRIPTOR for a 64-bit file index. The union
// after the type holds up to 16 bytes.
type fileIDDescriptor struct {
	size uint32
	kind uint32
	id   uint64
	_    uint64
}

// openMoved opens the recorded folder wherever it is now on its volume. A
// folder that was renamed or moved keeps its identity and its permissions;
// only the recorded path is out of date. errGone means it was deleted.
func (r grantRecord) openMoved(remove bool) (windows.Handle, error) {
	// Any open folder on the volume will do to say which volume is meant.
	hint := windows.InvalidHandle
	for dir := r.Path; ; dir = filepath.Dir(dir) {
		if p, err := windows.UTF16PtrFromString(dir); err == nil {
			h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, shareAll,
				nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
			if err == nil {
				if id, err := folderID(h); err == nil && id.Volume == r.Identity.Volume {
					hint = h
					break
				}
				_ = windows.CloseHandle(h)
			}
		}
		if dir == filepath.Dir(dir) {
			return 0, errReplaced // the volume isn't here to look on
		}
	}
	defer func() { _ = windows.CloseHandle(hint) }()
	access := uint32(grantAccess)
	if remove {
		access |= windows.WRITE_DAC
	}
	d := fileIDDescriptor{id: r.Identity.Index}
	d.size = uint32(unsafe.Sizeof(d))
	h, _, err := openFileByID.Call(uintptr(hint), uintptr(unsafe.Pointer(&d)), uintptr(access), shareAll, 0,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if windows.Handle(h) == windows.InvalidHandle {
		// An index no file has is an invalid parameter.
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, os.ErrNotExist) {
			return 0, errGone
		}
		return 0, err
	}
	return windows.Handle(h), nil
}

// settle checks for the grant, and with remove takes it off, on the folder
// it was made on: at its recorded path, or wherever that folder is now. A
// deleted folder has no grant. errReplaced means its volume isn't here to
// look on; any other error is a failure to try again.
func (s *appContainerSandbox) settle(r grantRecord, remove bool) (bool, error) {
	unlock := s.folders.lock(r.Path)
	found, err := r.checkGrant(remove)
	unlock()
	if !errors.Is(err, errGone) && !errors.Is(err, errReplaced) {
		return found, err
	}
	h, err := r.openMoved(remove)
	if errors.Is(err, errGone) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	now, err := finalPath(h)
	if err != nil {
		return false, err
	}
	unlock = s.folders.lock(now)
	defer unlock()
	return r.checkHandle(h, remove)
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
		case "pending", stateRevoking:
			if err := s.reconcileGrant(r); err != nil {
				slog.Warn("sandbox: grant still "+r.State, "profile", r.Profile, "path", r.Path, "error", err)
			}
		}
	}
	return nil
}

func (s *appContainerSandbox) reconcileGrant(r grantRecord) error {
	release := s.profiles.lock(profileBase(r.Profile))
	defer release()
	if s.grantState(r.key()) != r.State {
		return nil
	}
	present, err := s.settle(r, r.State == stateRevoking)
	if err != nil {
		return err
	}
	if r.State == stateRevoking {
		return s.record(r, "removed")
	}
	if present {
		return s.record(r, "applied")
	}
	return s.record(r, "removed")
}

// clearHomeRoot takes off the permissions an earlier version gave on the
// folder that holds every workspace's private home. It was one home for all
// then; left there, each workspace could still write into the others' homes.
func (s *appContainerSandbox) clearHomeRoot(root string) error {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, shareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	id, err := folderID(h)
	_ = windows.CloseHandle(h)
	if err != nil {
		return err
	}
	var errs error
	for _, r := range s.records("") {
		if r.Identity == id && r.Rights == "M" {
			errs = errors.Join(errs, s.takeOff(r))
		}
	}
	return errs
}

func (s *appContainerSandbox) takeOff(r grantRecord) error {
	release := s.profiles.lock(profileBase(r.Profile))
	defer release()
	if s.grantState(r.key()) == "" {
		return nil // meanwhile done
	}
	if _, err := s.settle(r, true); err != nil {
		return errors.Join(err, s.record(r, stateRevoking))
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
	defer func() { _ = windows.FreeSid(sid) }()
	return sid.Copy()
}

// RevokeWorkspace takes off every permission given for ws.
func (s *appContainerSandbox) RevokeWorkspace(ws string) error { return s.revoke(ws, false) }

// RetireWorkspace is RevokeWorkspace for a workspace that was removed: its
// commands are refused until AdmitWorkspace, even if the revoke fails.
func (s *appContainerSandbox) RetireWorkspace(ws string) error { return s.revoke(ws, true) }

// AdmitWorkspace lets a folder that is registered again be used.
func (s *appContainerSandbox) AdmitWorkspace(ws string) {
	if path, err := filepath.Abs(ws); err == nil {
		s.retired.Delete(s.baseProfile(path))
	}
}

func (s *appContainerSandbox) revoke(ws string, retire bool) error {
	path, err := filepath.Abs(ws)
	if err != nil {
		return err
	}
	base := s.baseProfile(path)
	release := s.profiles.lock(base)
	defer release()
	if retire {
		s.retired.Store(base, true)
	}
	// The current profile, and any the workspace used before it.
	names := []string{s.profileName(path)}
	for _, r := range s.records("") {
		if _, ok := generation(base, r.Profile); ok && !slices.Contains(names, r.Profile) {
			names = append(names, r.Profile)
		}
	}
	var errs error
	for _, name := range names {
		errs = errors.Join(errs, s.revokeProfile(name))
	}
	return errs
}

func (s *appContainerSandbox) revokeProfile(name string) error {
	sid, err := profileSID(name)
	if err != nil {
		return err
	}
	var failures, skipped error
	settled := 0
	for _, r := range s.records(name) {
		if r.SID != sid.String() {
			return errors.New("grant SID does not match the workspace profile")
		}
		_, err := s.settle(r, true)
		switch {
		case errors.Is(err, errReplaced) && r.State == "orphaned":
			continue // reported when it was found
		case errors.Is(err, errReplaced):
			r.State = "orphaned"
			skipped = errors.Join(skipped, fmt.Errorf("orphaned grant for %s at original path %s: %w", r.SID, r.Path, err))
		case err != nil:
			failures = errors.Join(failures, fmt.Errorf("revoking %s: %w", r.Path, err))
			r.State = stateRevoking
		default:
			r.State = "removed"
		}
		settled++
		if err := s.record(r, r.State); err != nil {
			failures = errors.Join(failures, err)
		}
	}
	// Keep the profile for the retry.
	if failures != nil {
		return errors.Join(failures, skipped)
	}
	if _, cached := s.sids.Load(name); settled == 0 && !cached {
		return nil
	}
	n, _ := windows.UTF16PtrFromString(name)
	hr, _, _ := acDeleteProfile.Call(uintptr(unsafe.Pointer(n)))
	if hr != 0 && hr != 0x80070002 && hr != 0x80070003 && hr != 0x80070490 {
		return errors.Join(skipped, fmt.Errorf("deleting profile %s: HRESULT 0x%x", name, hr))
	}
	s.sids.Delete(name)
	return skipped
}
