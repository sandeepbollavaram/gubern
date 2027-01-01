//go:build !windows

package pathguard

func shortPath(_ string) string { return "" }
