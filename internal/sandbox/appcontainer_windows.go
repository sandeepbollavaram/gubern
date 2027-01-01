//go:build windows

package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The AppContainer adapter (Milestone M.8; design and evidence in
// docs/design/windows-appcontainer-sandbox.md). Each command runs with an
// AppContainer ("lowbox") token derived from the server's own token, handed
// to os/exec through SysProcAttr.Token, inside the same Job Object as the
// job adapter. The token is deny-by-default:
//
//   - files: only folders granted to the workspace's AppContainer SID (the
//     workspace and the private home read-write; extra read paths and the
//     program's folder read-only), plus what Windows grants every
//     AppContainer (Program Files and System32, read-only);
//   - network: none, or the public internet when the run's network is on
//     (internetClient); loopback stays closed, private ranges too.
//
// The journal tracks the ACEs until the workspace is removed.

var (
	acUserenv              = windows.NewLazySystemDLL("userenv.dll")
	acCreateProfile        = acUserenv.NewProc("CreateAppContainerProfile")
	acDeleteProfile        = acUserenv.NewProc("DeleteAppContainerProfile")
	acDeriveSID            = acUserenv.NewProc("DeriveAppContainerSidFromAppContainerName")
	acNtCreateLowBoxToken  = ntdll.NewProc("NtCreateLowBoxToken")
	acInternetClientSID, _ = windows.StringToSid("S-1-15-3-1")
)

type appContainerSandbox struct {
	job           *jobSandbox
	cfg           Config
	profiles      grantLocks[string] // by workspace (baseProfile)
	folders       pathLocks          // permission changes, by folder tree
	retired       sync.Map           // baseProfile of each removed workspace
	sids          sync.Map           // profile name -> *windows.SID
	journalMu     sync.Mutex         // journal and grant cache
	grantACL      func(target, sid, rights string) error
	profilePrefix string
	journal       string
	grants        map[grantKey]grantRecord
	// grantLog records every grant (one per line) for operators.
	grantLog string
}

func newAppContainer(cfg Config, job *jobSandbox) (Sandbox, error) {
	if err := acNtCreateLowBoxToken.Find(); err != nil {
		return nil, fmt.Errorf("%w: NtCreateLowBoxToken: %v", ErrUnavailable, err)
	}
	if err := acCreateProfile.Find(); err != nil {
		return nil, fmt.Errorf("%w: CreateAppContainerProfile: %v", ErrUnavailable, err)
	}
	if acInternetClientSID == nil {
		return nil, fmt.Errorf("%w: internetClient SID", ErrUnavailable)
	}
	s := &appContainerSandbox{job: job, cfg: cfg, grantACL: grantFolderACL, profilePrefix: "gubern.ws."}
	switch {
	case cfg.GrantLog != "":
		s.grantLog = cfg.GrantLog
	case cfg.Home != "":
		s.grantLog = filepath.Join(filepath.Dir(cfg.Home), "appcontainer-grants.log")
	default:
		cache, err := os.UserCacheDir()
		if err != nil {
			return nil, err
		}
		s.grantLog = filepath.Join(cache, "gubern", "appcontainer-grants.log")
	}
	s.journal = s.grantLog + ".jsonl"
	if err := s.Reconcile(); err != nil {
		return nil, fmt.Errorf("sandbox: reconciling grants: %w", err)
	}
	return s, nil
}

func (s *appContainerSandbox) Info() Info {
	in := Info{
		Adapter: "appcontainer", Level: LevelIsolated, Platform: "Windows", Mode: s.cfg.Mode,
		Network: string(s.cfg.Network),
		Enforced: []string{
			"only the workspace and a private home are writable",
			"other folders (home, server state, other workspaces) can't be read",
			"no network unless the run's network is on (then the public internet only)",
			"loopback and host services are closed",
			"every process the command starts is killed with it",
			fmt.Sprintf("at most %d processes", s.cfg.MaxProcesses),
		},
		NotEnforced: []string{
			"destination filtering (network on means the whole public internet)",
			"Program Files and System32 are readable (Windows grants that to every AppContainer)",
		},
	}
	if s.cfg.MemoryMB > 0 {
		in.Enforced = append(in.Enforced, fmt.Sprintf("at most %d MB of memory", s.cfg.MemoryMB))
	}
	if loopbackResolver() {
		in.NotEnforced = append(in.NotEnforced, "name lookups: this host's DNS resolver is on loopback (a VPN client?), which AppContainers can't reach")
	}
	return in
}

func (s *appContainerSandbox) Prepare(cmd *exec.Cmd, p Policy) (Process, error) {
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	ws, err := filepath.Abs(p.Writable)
	if err != nil {
		return nil, err
	}
	if p.Home != "" {
		if root := filepath.Dir(p.Home); !strings.EqualFold(filepath.Clean(root), ws) {
			if err := s.clearHomeRoot(root); err != nil {
				return nil, fmt.Errorf("sandbox: an earlier permission on the shared home folder is still there: %w", err)
			}
		}
	}
	base := s.baseProfile(ws)
	release := s.profiles.lock(base)
	defer release()
	// Checked under the lock the removal holds, so a command either gets its
	// permission before the removal takes it off, or gets none.
	if _, gone := s.retired.Load(base); gone {
		return nil, ErrWorkspaceRemoved
	}
	name := s.profileName(ws)
	sid, err := s.profile(name)
	if err != nil {
		return nil, err
	}
	// Grants: the workspace and private home writable, read paths and the
	// program's own folder readable.
	if err := s.ensureGrant(name, sid, ws, "M"); err != nil {
		return nil, err
	}
	home := p.Home
	if home == "" {
		home = filepath.Join(ws, ".gubern-home")
		// Inside the workspace, so an earlier command may have replaced it
		// (E10 review, E10-9), or may swap it for a link while this runs
		// (E10R2-4). The home is pinned by a handle that refuses links and
		// lets no one rename, delete or write it while held, so tmp is
		// reset inside the real home, never through a swapped one.
		pin, err := pinWorkspaceHome(ws, home)
		if err != nil {
			return nil, fmt.Errorf("sandbox: home folder: %w", err)
		}
		defer func() { _ = windows.CloseHandle(pin) }()
		if err := removeIfNotPlainDir(filepath.Join(home, "tmp")); err != nil {
			return nil, fmt.Errorf("sandbox: home folder: %w", err)
		}
	}
	tmp := filepath.Join(home, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, fmt.Errorf("sandbox: home folder: %w", err)
	}
	if err := s.ensureGrant(name, sid, home, "M"); err != nil {
		return nil, err
	}
	for _, r := range p.ReadPaths {
		if fi, err := os.Stat(r); err == nil && fi.IsDir() {
			if err := s.ensureGrant(name, sid, r, "RX"); err != nil {
				return nil, err
			}
		}
	}
	if prog := filepath.Dir(cmd.Path); filepath.IsAbs(prog) && !systemReadable(prog) {
		if err := s.ensureGrant(name, sid, prog, "RX"); err != nil {
			return nil, err
		}
	}
	var caps []windows.SIDAndAttributes
	if p.Network == NetworkOn {
		caps = append(caps, windows.SIDAndAttributes{Sid: acInternetClientSID, Attributes: windows.SE_GROUP_ENABLED})
	}
	tok, err := lowbox(sid, caps)
	if err != nil {
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Token = syscall.Token(tok)
	// No console: a process the server starts without one gets a new
	// console, whose host can't start inside the AppContainer (cmd.exe then
	// fails with STATUS_DLL_INIT_FAILED). Commands talk over pipes anyway.
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, "TEMP="+tmp, "TMP="+tmp, "USERPROFILE="+home, "HOME="+home)
	jp, err := s.job.Prepare(cmd, p)
	if err != nil {
		_ = tok.Close()
		return nil, err
	}
	return &acProcess{Process: jp, token: tok}, nil
}

// pinWorkspaceHome makes home a plain folder directly inside ws and returns
// a handle that holds it: opened without following links, shared for
// reading only (no one may rename, delete or change it while it is open),
// and checked to be a folder, not a link, whose real path is ws's own.
func pinWorkspaceHome(ws, home string) (windows.Handle, error) {
	for attempt := 0; ; attempt++ {
		if err := removeIfNotPlainDir(home); err != nil {
			return 0, err
		}
		if err := os.Mkdir(home, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return 0, err
		}
		h, err := openDirNoFollow(home)
		if err == nil {
			if err = sameFolder(h, ws); err == nil {
				return h, nil
			}
			_ = windows.CloseHandle(h)
		}
		// Something changed it between the steps: try a few times, then
		// refuse rather than run with a home that isn't ours.
		if attempt >= 3 {
			return 0, err
		}
	}
}

// openDirNoFollow opens path itself (a link is not followed) for reading its
// attributes, sharing it for reading only, and refuses anything but a plain
// folder.
func openDirNoFollow(path string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	// FILE_LIST_DIRECTORY (read data) as well: Windows ignores the share
	// mode of a handle that asks only for attributes, and the share mode is
	// what keeps the folder from being renamed, deleted or turned into a
	// link while it is held.
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, fmt.Errorf("opening %s: %w", path, err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return 0, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(h)
		return 0, fmt.Errorf("%s is not a plain folder", path)
	}
	return h, nil
}

// sameFolder checks that the folder held by h is directly inside ws, by real
// (final) paths.
func sameFolder(h windows.Handle, ws string) error {
	got, err := finalPath(h)
	if err != nil {
		return err
	}
	wp, err := windows.UTF16PtrFromString(ws)
	if err != nil {
		return err
	}
	wh, err := windows.CreateFile(wp, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("opening the workspace: %w", err)
	}
	defer func() { _ = windows.CloseHandle(wh) }()
	want, err := finalPath(wh)
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Dir(got), want) {
		return fmt.Errorf("the home folder resolves to %s, outside the workspace %s", got, want)
	}
	return nil
}

func finalPath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", err
	}
	if int(n) > len(buf) {
		return "", errors.New("path too long")
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// removeIfNotPlainDir removes path when it is a file or a link of any kind
// (the link itself, never what it points at), so a folder can be made there.
func removeIfNotPlainDir(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.IsDir() && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
		return nil
	}
	return os.Remove(path)
}

// acProcess closes the token once the command is done.
type acProcess struct {
	Process
	token windows.Token
	once  sync.Once
}

func (a *acProcess) Close() {
	a.Process.Close()
	a.once.Do(func() { _ = a.token.Close() })
}

// baseProfile names a workspace path's first profile.
func (s *appContainerSandbox) baseProfile(ws string) string {
	h := sha256.Sum256([]byte(foldPath(ws)))
	return s.profilePrefix + hex.EncodeToString(h[:6])
}

// foldPath lower-cases a path for naming its profile. Go also turns a few
// other letters (the Kelvin sign, a dotted capital I) into plain k and i,
// which Windows doesn't: those keep their own spelling, so two folders never
// share a profile.
func foldPath(path string) string {
	return strings.Map(func(r rune) rune {
		if l := unicode.ToLower(r); r < unicode.MaxASCII || l > unicode.MaxASCII {
			return l
		}
		return r
	}, path)
}

// profileName is the workspace's current profile. Windows derives a
// profile's identity from its name, so a name used before would bring an old
// permission back to life. When a folder that once stood at this path still
// carries one that couldn't be removed (an orphaned record), the workspace
// moves on to a fresh name.
func (s *appContainerSandbox) profileName(ws string) string {
	base := s.baseProfile(ws)
	next := 0
	for _, r := range s.records("") {
		if r.State != "orphaned" && r.State != stateRevoking {
			continue
		}
		if n, ok := generation(base, r.Profile); ok && n >= next {
			next = n + 1
		}
	}
	if next == 0 {
		return base
	}
	return base + ".g" + strconv.Itoa(next)
}

// generation reports whether name is one of base's profiles, and which.
func generation(base, name string) (int, bool) {
	if name == base {
		return 0, true
	}
	n, err := strconv.Atoi(strings.TrimPrefix(name, base+".g"))
	return n, err == nil && n > 0 && name == base+".g"+strconv.Itoa(n)
}

// profileBase is the base profile of any generation's name.
func profileBase(name string) string {
	if i := strings.LastIndex(name, ".g"); i > 0 {
		if _, ok := generation(name[:i], name); ok {
			return name[:i]
		}
	}
	return name
}

// pathLocks serializes permission changes on folders that contain one
// another. Windows copies a folder's inheritable permissions into everything
// below it by reading and rewriting each child's list, so a change to an
// inner folder made meanwhile is lost. Waiters go first come, first served,
// and a holder takes one path at a time, so there is no deadlock.
type pathLocks struct {
	mu    sync.Mutex
	wake  *sync.Cond
	queue []*pathWaiter
}

type pathWaiter struct{ path string }

func (l *pathLocks) lock(path string) func() {
	w := &pathWaiter{path: strings.ToLower(grantPath(path))}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.wake == nil {
		l.wake = sync.NewCond(&l.mu)
	}
	l.queue = append(l.queue, w)
	for l.blocked(w) {
		l.wake.Wait()
	}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.queue = slices.DeleteFunc(l.queue, func(q *pathWaiter) bool { return q == w })
		l.wake.Broadcast()
	}
}

// blocked reports whether an earlier entry covers a folder containing w's,
// or one inside it.
func (l *pathLocks) blocked(w *pathWaiter) bool {
	for _, q := range l.queue {
		if q == w {
			return false
		}
		if within(q.path, w.path) || within(w.path, q.path) {
			return true
		}
	}
	return false
}

// A waiter holds a reference before blocking, so the same key never
// acquires a second lock while a previous operation is still in flight.
type grantLocks[K comparable] struct {
	mu      sync.Mutex
	entries map[K]*grantLock
}

type grantLock struct {
	mu   sync.Mutex
	refs int
}

func (l *grantLocks[K]) lock(key K) func() {
	l.mu.Lock()
	if l.entries == nil {
		l.entries = make(map[K]*grantLock)
	}
	entry := l.entries[key]
	if entry == nil {
		entry = &grantLock{}
		l.entries[key] = entry
	}
	entry.refs++
	l.mu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.entries, key)
		}
		l.mu.Unlock()
	}
}

func (s *appContainerSandbox) profile(name string) (*windows.SID, error) {
	if sid, ok := s.sids.Load(name); ok {
		return sid.(*windows.SID), nil
	}
	n, _ := windows.UTF16PtrFromString(name)
	var sid *windows.SID
	hr, _, _ := acCreateProfile.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(n)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if hr == 0x800700B7 { // already exists
		hr, _, _ = acDeriveSID.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(&sid)))
	}
	if hr != 0 || sid == nil {
		return nil, fmt.Errorf("sandbox: AppContainer profile %s: HRESULT 0x%x", name, hr)
	}
	copied, err := sid.Copy()
	_ = windows.FreeSid(sid)
	if err != nil {
		return nil, err
	}
	s.sids.Store(name, copied)
	return copied, nil
}

// Keep the folder pinned from identification through the permission change.
func (s *appContainerSandbox) ensureGrant(name string, sid *windows.SID, dir, rights string) error {
	path, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if s.alreadyGranted(name, sid, path, rights) {
		return nil
	}
	h, target, err := s.grantFolder(path, rights)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	path = grantPath(target)
	id, err := folderID(h)
	if err != nil {
		return err
	}
	rec := grantRecord{Profile: name, SID: sid.String(), Path: path, Rights: rights, Identity: id}
	if s.grantState(rec.key()) == "applied" {
		return nil
	}
	if err := s.record(rec, "pending"); err != nil {
		return err
	}
	// Another workspace may be changing a folder around or inside this one.
	unlock := s.folders.lock(target)
	err = s.grantACL(target, rec.SID, rights)
	unlock()
	if err != nil {
		return err
	}
	if err := s.record(rec, "applied"); err != nil {
		return err
	}
	f, err := os.OpenFile(s.grantLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%s\t%s\t%s\n", rec.SID, rights, path)
	return errors.Join(err, f.Close())
}

// alreadyGranted reports whether path is, itself and by its real name, a
// folder this profile has its permission on. Nothing will be changed, so the
// folder needn't be pinned, and a command that holds it open for writing
// doesn't get in the next one's way.
func (s *appContainerSandbox) alreadyGranted(name string, sid *windows.SID, path, rights string) bool {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, shareAll, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false
	}
	actual, err := finalPath(h)
	if err != nil {
		return false
	}
	id, err := folderID(h)
	if err != nil {
		return false
	}
	return s.grantState(grantRecord{Profile: name, SID: sid.String(), Path: grantPath(actual), Rights: rights, Identity: id}.key()) == "applied"
}

// GetFinalPathNameByHandle returns an extended path. Keep the journal in
// ordinary DOS/UNC form so comparisons also cover differently cased aliases.
func grantPath(path string) string {
	switch {
	case strings.HasPrefix(path, `\\?\UNC\`):
		path = `\\` + path[len(`\\?\UNC\`):]
	case strings.HasPrefix(path, `\\?\`):
		path = path[len(`\\?\`):]
	}
	return filepath.Clean(path)
}

// A writable grant is pending before icacls starts. Count pending and
// orphaned roots too, since their ACE may still be present.
func (s *appContainerSandbox) writablePath(path string) bool {
	path = strings.ToLower(grantPath(path))
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	for _, r := range s.grants {
		if r.Rights == "M" && within(strings.ToLower(grantPath(r.Path)), path) {
			return true
		}
	}
	return false
}

// Follow only an owner's read-only link. Inspect the link itself by
// handle before resolving it, including when a parent is an alias.
func (s *appContainerSandbox) readLinkTarget(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	location, err := finalPath(h)
	if err != nil {
		return "", err
	}
	location = grantPath(location)
	if s.writablePath(location) || s.writablePath(path) {
		return "", fmt.Errorf("sandbox: refusing read link in a writable folder: %s", path)
	}
	target, err := os.Readlink(location)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(location), target)
	}
	return grantPath(target), nil
}

// grantFolder opens the folder a permission is for and returns its real
// path. A writable folder must be exactly the one named, with no link on the
// way. A read-only one may be reached through links the owner made (a
// toolchain's "current" folder), resolved one at a time so that none of them
// is somewhere a command could have written it.
func (s *appContainerSandbox) grantFolder(path, rights string) (windows.Handle, string, error) {
	path = grantPath(path)
	h, actual, err := openExact(path)
	if err == nil {
		return h, actual, nil
	}
	if rights != "RX" {
		return 0, "", fmt.Errorf("sandbox: writable path must be a plain folder: %w", err)
	}
	resolved, rerr := s.resolveReadLinks(path)
	if rerr != nil {
		return 0, "", rerr
	}
	if resolved == path {
		return 0, "", err
	}
	return openExact(resolved)
}

// openExact opens path's folder and checks that it is the folder path names.
// Opening the leaf without following it does not stop a redirect through an
// ancestor, so the real path must match: as written, or with its short (8.3)
// names written out. Windows expands short names without following links, so
// a redirect still shows.
func openExact(path string) (windows.Handle, string, error) {
	h, err := openDirNoFollow(path)
	if err != nil {
		return 0, "", err
	}
	actual, err := finalPath(h)
	if err != nil {
		_ = windows.CloseHandle(h)
		return 0, "", err
	}
	if got := grantPath(actual); !strings.EqualFold(got, path) && !strings.EqualFold(got, longPath(path)) {
		_ = windows.CloseHandle(h)
		return 0, "", fmt.Errorf("sandbox: grant path resolves through another folder: %s", path)
	}
	return h, actual, nil
}

// longPath writes out a path's short names; path itself if it can't.
func longPath(path string) string {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetLongPathName(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return path
	}
	return grantPath(windows.UTF16ToString(buf[:n]))
}

// maxReadLinks bounds how many links a read path may pass through.
const maxReadLinks = 8

// resolveReadLinks replaces every link on the way to path, outermost first.
// readLinkTarget refuses a link inside any folder a command can write.
func (s *appContainerSandbox) resolveReadLinks(path string) (string, error) {
	for range maxReadLinks {
		link := firstLink(path)
		if link == "" {
			return path, nil
		}
		target, err := s.readLinkTarget(link)
		if err != nil {
			return "", err
		}
		path = filepath.Join(target, path[len(link):])
	}
	return "", fmt.Errorf("sandbox: too many links in read path: %s", path)
}

// firstLink is the outermost folder of path that is a link, or "".
func firstLink(path string) string {
	vol := len(filepath.VolumeName(path))
	for i := vol + 1; i <= len(path); i++ {
		if i < len(path) && path[i] != '\\' {
			continue
		}
		p, err := windows.UTF16PtrFromString(path[:i])
		if err != nil {
			return ""
		}
		attrs, err := windows.GetFileAttributes(p)
		if err != nil {
			return ""
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return path[:i]
		}
	}
	return ""
}

func grantFolderACL(target, sid, rights string) error {
	out, err := exec.Command("icacls", target, "/grant", "*"+sid+":(OI)(CI)"+rights, "/q").CombinedOutput()
	if err != nil {
		return fmt.Errorf("sandbox: granting %s on %s: %w %s", rights, target, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func lowbox(pkg *windows.SID, caps []windows.SIDAndAttributes) (windows.Token, error) {
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &self); err != nil {
		return 0, fmt.Errorf("sandbox: OpenProcessToken: %w", err)
	}
	defer self.Close()
	var capPtr uintptr
	if len(caps) > 0 {
		capPtr = uintptr(unsafe.Pointer(&caps[0]))
	}
	var tok windows.Token
	st, _, _ := acNtCreateLowBoxToken.Call(uintptr(unsafe.Pointer(&tok)), uintptr(self), uintptr(windows.TOKEN_ALL_ACCESS), 0,
		uintptr(unsafe.Pointer(pkg)), uintptr(len(caps)), capPtr, 0, 0)
	if st != 0 {
		return 0, fmt.Errorf("sandbox: NtCreateLowBoxToken: NTSTATUS 0x%x", st)
	}
	return tok, nil
}

// systemReadable reports folders every AppContainer can already read.
func systemReadable(dir string) bool {
	d := strings.ToLower(filepath.Clean(dir))
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "SystemRoot"} {
		if v := os.Getenv(env); v != "" && within(strings.ToLower(filepath.Clean(v)), d) {
			return true
		}
	}
	return false
}

// loopbackResolver reports whether a DNS server of this host is on
// loopback, which an AppContainer can't reach.
func loopbackResolver() bool {
	b, err := exec.Command("powershell", "-NoProfile", "-Command",
		"(Get-DnsClientServerAddress -AddressFamily IPv4).ServerAddresses -join ' '").Output()
	if err != nil {
		return false
	}
	for _, f := range strings.Fields(string(b)) {
		if ip := net.ParseIP(f); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	return false
}

// Exposed reports a folder every sandboxed command can read, whatever its
// workspace: the ones Windows grants every AppContainer.
func Exposed(dir string) bool { return systemReadable(dir) }
