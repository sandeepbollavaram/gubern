package archtest

// Second E3 core security review (2026-11-27): the process-start gate.
// TestNoBypass_ProcessesStartOnlyInReviewedFiles looks only for the
// "os/exec" import. A process can also be started with os.StartProcess
// (package os, imported everywhere), syscall.StartProcess/ForkExec/Exec, or
// golang.org/x/sys/windows.CreateProcess / ShellExecute, none of which the
// gate sees. This test scans for those calls outside the reviewed files.
// It passes when there are none (today); the gap is in the gate itself.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

var e3r2ProcessCalls = map[string]map[string]bool{
	"os":                       {"StartProcess": true},
	"syscall":                  {"StartProcess": true, "ForkExec": true, "Exec": true, "CreateProcess": true, "CreateProcessAsUser": true},
	"golang.org/x/sys/windows": {"CreateProcess": true, "CreateProcessAsUser": true, "ShellExecute": true, "CreateProcessWithLogon": true},
	"golang.org/x/sys/unix":    {"Exec": true, "ForkExec": true},
}

func TestE3R2_NoBypass_ProcessStartsOtherThanOsExec(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	var found []string
	for _, top := range []string{"cmd", "internal", "pkg", "plugins"} {
		_ = filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if n := d.Name(); n == "testdata" || n == "node_modules" || strings.HasPrefix(n, ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, perr := parser.ParseFile(fset, p, nil, 0)
			if perr != nil {
				return nil
			}
			names := map[string]string{} // local name -> import path
			for _, im := range f.Imports {
				path := strings.Trim(im.Path.Value, `"`)
				if _, watched := e3r2ProcessCalls[path]; !watched {
					continue
				}
				local := path[strings.LastIndex(path, "/")+1:]
				if im.Name != nil {
					local = im.Name.Name
				}
				names[local] = path
			}
			if len(names) == 0 {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			ast.Inspect(f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if path, ok := names[id.Name]; ok && e3r2ProcessCalls[path][sel.Sel.Name] {
					if _, reviewed := execAllowed[rel]; !reviewed {
						found = append(found, rel+": "+id.Name+"."+sel.Sel.Name)
					}
				}
				return true
			})
			return nil
		})
	}
	if len(found) > 0 {
		t.Errorf("FINDING: processes start outside the reviewed files by a path the os/exec gate doesn't see:\n  %s", strings.Join(found, "\n  "))
	}
}
