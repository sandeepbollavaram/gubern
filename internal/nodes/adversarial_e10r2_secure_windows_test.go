//go:build windows

package nodes

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// E10 scoped re-review: checkPrivate and restrict against crafted access lists.

// r2SetDACL replaces path's access list with the one in sddl (unprotected
// inheritance is switched off), leaving the owner as it is.
func r2SetDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Skipf("this Windows can't parse %q: %v", sddl, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatalf("DACL of %q: %v", sddl, err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatalf("setting %q: %v", sddl, err)
	}
}

func r2Me(t *testing.T) string {
	t.Helper()
	me, _, err := ourSIDs()
	if err != nil {
		t.Fatal(err)
	}
	return me.String()
}

func TestE10R2_CheckPrivateAccessListMatrix(t *testing.T) {
	me := r2Me(t)
	base := "(A;;FA;;;" + me + ")(A;;FA;;;SY)"
	const guid = "bf967aba-0de6-11d0-a285-00aa003049e2"
	cases := []struct {
		name   string
		sddl   string
		accept bool
	}{
		{"this account and SYSTEM", "D:PAI" + base, true},
		{"this account only", "D:PAI(A;;FA;;;" + me + ")", true},
		{"plus Users", "D:PAI" + base + "(A;;FR;;;BU)", false},
		{"plus Everyone", "D:PAI" + base + "(A;;FR;;;WD)", false},
		{"plus Authenticated Users", "D:PAI" + base + "(A;;FR;;;AU)", false},
		{"plus Administrators", "D:PAI" + base + "(A;;FA;;;BA)", false},
		{"plus an object ACE for Users", "D:PAI" + base + "(OA;;CC;" + guid + ";;BU)", false},
		{"plus an inherit-only ACE for Users (future children)", "D:PAI" + base + "(A;OICIIO;FA;;;BU)", false},
		{"plus a callback ACE for Users", "D:PAI" + base + `(XA;;FA;;;BU;(Exists WIN://SYSAPPID))`, false},
		{"plus OWNER RIGHTS", "D:PAI" + base + "(A;;FA;;;OW)", false},
		{"plus CREATOR OWNER (inherited into children)", "D:PAI" + base + "(A;OICI;FA;;;CO)", false},
		{"plus ALL APPLICATION PACKAGES", "D:PAI" + base + "(A;;FA;;;AC)", false},
		{"plus an AppContainer profile", "D:PAI" + base + "(A;;FA;;;S-1-15-2-3624051433-2125758914-1423191267-1740899205-1073925389-3782572162-737981194)", false},
		{"plus a deny for Users", "D:PAI" + base + "(D;;FA;;;BU)", true},
		{"deny object ACE for Users", "D:PAI" + base + "(OD;;CC;" + guid + ";;BU)", false},
		{"empty list (nobody)", "D:PAI", true},
	}
	for _, tc := range cases {
		dir := filepath.Join(t.TempDir(), "d")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "f")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{file, dir} {
			if p == file && strings.Contains(tc.sddl, "OICIIO") || p == file && strings.Contains(tc.sddl, "OICI;") {
				continue // inheritance flags mean nothing on a file; Windows drops them
			}
			r2SetDACL(t, p, tc.sddl)
			err := checkPrivate(p)
			kind := "file"
			if p == dir {
				kind = "folder"
			}
			if tc.accept && err != nil {
				t.Errorf("%s (%s) was refused: %v", tc.name, kind, err)
			}
			if !tc.accept && err == nil {
				t.Errorf("FINDING: %s (%s) was accepted as private", tc.name, kind)
			}
			if !tc.accept && err != nil && !errors.Is(err, ErrExposed) {
				t.Errorf("%s (%s): refused, but not as ErrExposed: %v", tc.name, kind, err)
			}
		}
		// Leave it deletable.
		r2SetDACL(t, file, "D:PAI"+base)
		r2SetDACL(t, dir, "D:PAI"+base)
	}
}

// A null access list means anyone.
func TestE10R2_CheckPrivateRefusesANullAccessList(t *testing.T) {
	f := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(f, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, nil, nil); err != nil {
		t.Skipf("can't set a null DACL: %v", err)
	}
	if err := checkPrivate(f); err == nil {
		t.Fatal("FINDING: a file with a null access list (open to everyone) was accepted")
	}
}

// restrict then check: a new folder's children are private too, and a
// hand-made loosening of one child is noticed where the node looks (the
// files it opens).
func TestE10R2_RestrictedFolderChildrenInheritAndLooseningIsCaught(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := PrepareStateDir(dir); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "node.json")
	if err := os.WriteFile(child, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivate(child); err != nil {
		t.Fatalf("FINDING: a file made in a restricted folder isn't private: %v", err)
	}
	out, _ := exec.Command("icacls", dir).CombinedOutput()
	t.Logf("restricted folder: %s", strings.TrimSpace(string(out)))
	if err := exec.Command("icacls", child, "/grant", "*S-1-5-32-545:(R)").Run(); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivate(child); err == nil {
		t.Fatal("FINDING: a file opened to Users inside a restricted folder is accepted")
	}
}

// A junction named as the state folder: checkPrivate looks at what the
// junction points to (it follows it), so an exposed target is refused.
func TestE10R2_CheckPrivateFollowsAJunctionToAnExposedFolder(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "exposed")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("icacls", target, "/grant", "*S-1-5-32-545:(OI)(CI)(R)").Run(); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("no junction: %v %s", err, out)
	}
	if err := checkPrivate(link); err == nil {
		t.Fatal("FINDING: a junction to a folder open to Users passed checkPrivate")
	}
}

// The state folder must be empty to be taken: nothing is changed in one that
// holds anything, hidden files and alternate streams included.
func TestE10R2_PrepareStateDirRefusesAnythingInside(t *testing.T) {
	for name, make := range map[string]func(dir string) error{
		"hidden file": func(dir string) error {
			p := filepath.Join(dir, "h")
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				return err
			}
			return exec.Command("attrib", "+h", "+s", p).Run()
		},
		"empty subfolder": func(dir string) error { return os.Mkdir(filepath.Join(dir, "s"), 0o700) },
		"junction": func(dir string) error {
			return exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(dir, "j"), os.TempDir()).Run()
		},
	} {
		dir := t.TempDir()
		if err := make(dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		before, _ := exec.Command("icacls", dir).CombinedOutput()
		if err := PrepareStateDir(dir); err == nil {
			t.Errorf("FINDING: a folder with a %s in it was taken over", name)
		}
		after, _ := exec.Command("icacls", dir).CombinedOutput()
		if string(before) != string(after) {
			t.Errorf("FINDING: refusing a folder with a %s in it still changed its access list", name)
		}
	}
}

// Open writes the grant signing seed with the folder's inherited access list
// and only then restricts it. A reader allowed by the folder (here: Users)
// can read the seed in between.
func TestE10R2_GrantKeyIsNotReadableBeforeItIsRestricted(t *testing.T) {
	exposed := 0
	for i := 0; i < 60 && exposed == 0; i++ {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command("icacls", dir, "/grant", "*S-1-5-32-545:(OI)(CI)(R)").Run(); err != nil {
			t.Fatal(err)
		}
		key := filepath.Join(dir, keyFile)
		stop := make(chan struct{})
		done := make(chan int, 1)
		go func() {
			n := 0
			for {
				select {
				case <-stop:
					done <- n
					return
				default:
				}
				if _, err := os.Stat(key); err == nil {
					if err := checkPrivate(key); errors.Is(err, ErrExposed) {
						n++
					}
				}
			}
		}()
		_, err := Open(dir, "c", nil)
		close(stop)
		n := <-done
		if err != nil {
			t.Fatal(err)
		}
		exposed += n
	}
	if exposed > 0 {
		t.Fatalf("FINDING: the grant signing seed existed with an access list open to Users (observed %d times) before restrict ran (internal/nodes/hub.go Open: os.WriteFile, then restrict)", exposed)
	}
}
