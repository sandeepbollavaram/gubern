//go:build !unix && !windows

package pathguard

import "os"

// linkCount is unknown here; callers then look for a second name.
func linkCount(string) (uint32, bool) { return 0, false }

// sysLinkCount is unknown here; callers then look for a second name.
func sysLinkCount(os.FileInfo) (uint32, bool) { return 0, false }
