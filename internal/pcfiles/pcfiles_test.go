package pcfiles

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	a      *Access
	root   string // a stand-in for "the PC"
	gubern string // Gubern's protected data dir
}

func newFixture(t *testing.T, mode Mode) fixture {
	t.Helper()
	root := t.TempDir()
	gubern := filepath.Join(root, "gubern-data")
	if err := os.MkdirAll(gubern, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(gubern, "audit.log"), []byte("secret"), 0o600)
	a, err := Open(filepath.Join(gubern, "pc-files.json"), []string{gubern})
	if err != nil {
		t.Fatal(err)
	}
	if mode != Off {
		if _, err := a.Set(mode, "owner", "dashboard"); err != nil {
			t.Fatal(err)
		}
	}
	return fixture{a: a, root: root, gubern: gubern}
}

func TestOffByDefault_NothingIsReachable(t *testing.T) {
	f := newFixture(t, Off)
	if _, _, err := f.a.List(f.root); !errors.Is(err, ErrOff) {
		t.Fatalf("list while off: %v", err)
	}
	if _, err := f.a.Roots(); !errors.Is(err, ErrOff) {
		t.Fatalf("roots while off: %v", err)
	}
	if _, _, err := f.a.WriteFile(filepath.Join(f.root, "x"), strings.NewReader("x"), false); !errors.Is(err, ErrOff) {
		t.Fatalf("write while off: %v", err)
	}
}

func TestReadOnly_ReadsButNeverWrites(t *testing.T) {
	f := newFixture(t, Read)
	_ = os.WriteFile(filepath.Join(f.root, "notes.txt"), []byte("hello"), 0o644)
	r, _, err := f.a.OpenFile(filepath.Join(f.root, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	_ = r.Close()
	if string(b) != "hello" {
		t.Fatalf("read %q", b)
	}
	for name, err := range map[string]error{
		"write": func() error {
			_, _, e := f.a.WriteFile(filepath.Join(f.root, "n.txt"), strings.NewReader("x"), false)
			return e
		}(),
		"mkdir":  func() error { _, e := f.a.Mkdir(filepath.Join(f.root, "d")); return e }(),
		"delete": func() error { _, e := f.a.Delete(filepath.Join(f.root, "notes.txt")); return e }(),
		"rename": func() error {
			_, _, e := f.a.Rename(filepath.Join(f.root, "notes.txt"), filepath.Join(f.root, "m.txt"))
			return e
		}(),
	} {
		if !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s in read-only mode: %v", name, err)
		}
	}
}

func TestReadWrite_RoundTrip(t *testing.T) {
	f := newFixture(t, Write)
	dir := filepath.Join(f.root, "docs")
	if _, err := f.a.Mkdir(dir); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "plan.md")
	if n, _, err := f.a.WriteFile(p, strings.NewReader("# plan"), false); err != nil || n != 6 {
		t.Fatalf("write = %d %v", n, err)
	}
	if _, _, err := f.a.WriteFile(p, strings.NewReader("again"), false); !errors.Is(err, ErrExists) {
		t.Fatalf("write over an existing file without overwrite: %v", err)
	}
	if _, _, err := f.a.WriteFile(p, strings.NewReader("v2"), true); err != nil {
		t.Fatal(err)
	}
	entries, _, err := f.a.List(dir)
	if err != nil || len(entries) != 1 || entries[0].Name != "plan.md" || entries[0].Size != 2 {
		t.Fatalf("list = %+v %v", entries, err)
	}
	if _, err := f.a.Delete(dir); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("deleting a non-empty folder: %v", err)
	}
	moved := filepath.Join(dir, "plan-v2.md")
	if _, _, err := f.a.Rename(p, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Delete(moved); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Delete(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("folder still there")
	}
}

// Gubern's own state and any ".secrets" folder are never reachable, by any
// spelling: relative paths, "..", case, or a symlink.
func TestProtectedLocations(t *testing.T) {
	f := newFixture(t, Write)
	secrets := filepath.Join(f.root, "project", ".secrets")
	_ = os.MkdirAll(secrets, 0o700)
	_ = os.WriteFile(filepath.Join(secrets, "key"), []byte("k"), 0o600)

	cases := map[string]string{
		"gubern data dir":    f.gubern,
		"audit log":          filepath.Join(f.gubern, "audit.log"),
		"dotdot into it":     filepath.Join(f.root, "x", "..", "gubern-data", "audit.log"),
		"a .secrets folder":  filepath.Join(secrets, "key"),
		"switch file itself": filepath.Join(f.gubern, "pc-files.json"),
	}
	if runtime.GOOS == "windows" {
		cases["other case"] = strings.ToUpper(filepath.Join(f.gubern, "audit.log"))
	}
	for name, p := range cases {
		if _, _, err := f.a.OpenFile(p); !errors.Is(err, ErrProtected) {
			t.Errorf("%s: read %v, want protected", name, err)
		}
		if _, _, err := f.a.WriteFile(p, strings.NewReader("x"), true); !errors.Is(err, ErrProtected) {
			t.Errorf("%s: write %v, want protected", name, err)
		}
	}
	if _, _, err := f.a.List(f.gubern); !errors.Is(err, ErrProtected) {
		t.Errorf("listing the data dir: %v", err)
	}
	// Moving something into (or out of) a protected place is refused.
	_ = os.WriteFile(filepath.Join(f.root, "x.txt"), []byte("x"), 0o644)
	if _, _, err := f.a.Rename(filepath.Join(f.root, "x.txt"), filepath.Join(f.gubern, "x.txt")); !errors.Is(err, ErrProtected) {
		t.Errorf("rename into the data dir: %v", err)
	}
	// The parent lists it, marked protected.
	entries, _, _ := f.a.List(f.root)
	for _, e := range entries {
		if e.Name == "gubern-data" && !e.Protected {
			t.Error("the data dir is listed without its protected mark")
		}
	}
	// Relative paths are refused outright.
	if _, _, err := f.a.List("gubern-data"); !errors.Is(err, ErrPath) {
		t.Errorf("relative path: %v", err)
	}

	// A symlink pointing into the data dir doesn't get around it.
	link := filepath.Join(f.root, "innocent")
	if err := os.Symlink(f.gubern, link); err == nil {
		if _, _, err := f.a.OpenFile(filepath.Join(link, "audit.log")); !errors.Is(err, ErrProtected) {
			t.Errorf("through a symlink: %v", err)
		}
	} else {
		t.Logf("symlinks unavailable here (%v); the symlink case is covered on Linux/macOS CI", err)
	}
}

func TestPolicyPersistsAndRejectsTampering(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pc-files.json")
	a, _ := Open(path, nil)
	if _, err := a.Set(Write, "owner", "dashboard"); err != nil {
		t.Fatal(err)
	}
	b, err := Open(path, nil)
	if err != nil || b.Get().Mode != Write || b.Get().PrincipalID != "owner" {
		t.Fatalf("after restart: %+v %v", b.Get(), err)
	}
	_ = os.WriteFile(path, []byte(`{"mode":"write"}`), 0o600)
	if _, err := Open(path, nil); err == nil {
		t.Fatal("on without an owner accepted")
	}
	_ = os.WriteFile(path, []byte(`{"mode":"everything"}`), 0o600)
	if _, err := Open(path, nil); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if _, err := a.Set(Read, "", "api"); err == nil {
		t.Fatal("on without a principal accepted")
	}
}

func TestUploadsAreBounded(t *testing.T) {
	f := newFixture(t, Write)
	big := io.LimitReader(zeros{}, MaxWrite+10)
	p := filepath.Join(f.root, "big.bin")
	if _, _, err := f.a.WriteFile(p, big, false); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized upload: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("a refused upload left a file behind")
	}
	left, _ := filepath.Glob(filepath.Join(f.root, ".gubern-upload-*"))
	if len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestSearch_NamesAndContentsWithinLimits(t *testing.T) {
	f := newFixture(t, Read)
	_ = os.MkdirAll(filepath.Join(f.root, "proj", "node_modules", "lib"), 0o755)
	_ = os.WriteFile(filepath.Join(f.root, "proj", "Budget-2026.xlsx"), []byte("bin"), 0o644)
	_ = os.WriteFile(filepath.Join(f.root, "proj", "notes.md"), []byte("intro\nthe budget is approved\n"), 0o644)
	_ = os.WriteFile(filepath.Join(f.root, "proj", "node_modules", "lib", "budget.js"), []byte("budget"), 0o644)
	_ = os.WriteFile(filepath.Join(f.gubern, "budget-keys.txt"), []byte("budget"), 0o600)

	hits, cut, err := f.a.Search(f.root, "BUDGET", true, DefaultSearchLimits)
	if err != nil || cut {
		t.Fatalf("search: %v cut=%v", err, cut)
	}
	got := map[string]Hit{}
	for _, h := range hits {
		got[h.Name] = h
	}
	if _, ok := got["Budget-2026.xlsx"]; !ok {
		t.Errorf("name match missing: %v", hits)
	}
	if h, ok := got["notes.md"]; !ok || h.Line != 2 || !strings.Contains(h.Snippet, "budget is approved") {
		t.Errorf("content match = %+v", h)
	}
	if _, ok := got["budget.js"]; ok {
		t.Error("descended into node_modules")
	}
	if _, ok := got["budget-keys.txt"]; ok {
		t.Error("searched Gubern's protected data dir")
	}
	// Names only.
	hits, _, _ = f.a.Search(f.root, "budget", false, DefaultSearchLimits)
	for _, h := range hits {
		if h.Snippet != "" {
			t.Errorf("content hit without content search: %+v", h)
		}
	}
	// A tiny budget is reported as cut short, never an error.
	_, cut, err = f.a.Search(f.root, "zzz", true, SearchLimits{MaxHits: 10, MaxVisited: 2, MaxContent: 1 << 20, Budget: time.Second})
	if err != nil || !cut {
		t.Errorf("limited search: err=%v cut=%v", err, cut)
	}
	// Off means off.
	_, _ = f.a.Set(Off, "", "mobile")
	if _, _, err := f.a.Search(f.root, "budget", true, DefaultSearchLimits); !errors.Is(err, ErrOff) {
		t.Errorf("search while off: %v", err)
	}
}
