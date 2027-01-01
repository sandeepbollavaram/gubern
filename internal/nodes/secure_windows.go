//go:build windows

package nodes

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A node's key, the control plane's key it trusts, its ledger and the control
// plane's signing key must be private. A file mode sets no access list on
// Windows: a folder takes its parent's, which on a data drive often lets any
// signed-in user change files, and may carry sandbox (AppContainer) entries.
// So these get an access list of their own, naming only this account and
// SYSTEM, and it is checked before they are used (E10 review, E10-3).

func ourSIDs() (me, system *windows.SID, err error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, fmt.Errorf("nodes: reading this account: %w", err)
	}
	system, err = windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return nil, nil, fmt.Errorf("nodes: %w", err)
	}
	return user.User.Sid, system, nil
}

// writePrivate creates path, which must not exist, with an access list for
// this account and SYSTEM from the moment it exists, and writes data to it.
// Restricting after writing leaves a moment in which another account could
// open it, and a handle opened then keeps its access (E10R2-5).
func writePrivate(path string, data []byte) error {
	me, system, err := ourSIDs()
	if err != nil {
		return err
	}
	var entries []windows.EXPLICIT_ACCESS
	for _, sid := range []*windows.SID{me, system} {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.NO_INHERITANCE,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("nodes: building an access list: %w", err)
	}
	sd, err := windows.NewSecurityDescriptor()
	if err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	if err := sd.SetDACL(acl, true, false); err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	if err := sd.SetControl(windows.SE_DACL_PROTECTED, windows.SE_DACL_PROTECTED); err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return fmt.Errorf("nodes: creating %s: %w", path, err)
	}
	var done uint32
	werr := windows.WriteFile(h, data, &done, nil)
	if werr == nil && int(done) != len(data) {
		werr = errors.New("short write")
	}
	if werr == nil {
		werr = windows.FlushFileBuffers(h)
	}
	cerr := windows.CloseHandle(h)
	if werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("nodes: writing %s: %w", path, werr)
	}
	return nil
}

// restrict replaces path's access list with one for this account and SYSTEM,
// inherited by what is created inside a folder, and stops inheritance from
// the parent.
func restrict(path string, dir bool) error {
	me, system, err := ourSIDs()
	if err != nil {
		return err
	}
	inherit := uint32(windows.NO_INHERITANCE)
	if dir {
		inherit = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	var entries []windows.EXPLICIT_ACCESS
	for _, sid := range []*windows.SID{me, system} {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       inherit,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("nodes: building an access list: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("nodes: restricting %s: %w", path, err)
	}
	return nil
}

// checkPrivate refuses a path that another account owns, or that anyone but
// this account and SYSTEM is allowed to use.
func checkPrivate(path string) error {
	me, system, err := ourSIDs()
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("nodes: reading the access list of %s: %w", path, err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("nodes: reading the owner of %s: %w", path, err)
	}
	// An elevated process's files are owned by Administrators; another user
	// can't give a file either owner.
	if !owner.Equals(me) && !owner.Equals(system) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return fmt.Errorf("%w: %s belongs to another account (%s)", ErrExposed, path, owner.String())
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("%w: %s has no access list, so anyone may use it", ErrExposed, path)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("nodes: reading the access list of %s: %w", path, err)
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		default:
			return fmt.Errorf("%w: %s has an access entry this check doesn't understand", ErrExposed, path)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(me) && !sid.Equals(system) {
			return fmt.Errorf("%w: %s is open to %s", ErrExposed, path, sid.String())
		}
	}
	return nil
}

// ErrExposed means a private node file or folder isn't private.
var ErrExposed = errors.New("nodes: this must be private to the account running Gubern (use a new folder, for example under your user profile)")
