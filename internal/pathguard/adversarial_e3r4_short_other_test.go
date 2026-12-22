//go:build !windows

package pathguard

func shortPath(p string) string { return "" }
