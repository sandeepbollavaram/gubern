package breakglass

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ErrAnchorPlacement is returned when an external anchor isn't outside the
// journal's folder.
var ErrAnchorPlacement = errors.New("breakglass: the anchor must be outside the journal's folder")

// NewExternalFileAnchor is an anchor file kept outside the journal's folder
// (third review B5): deleting or rolling back the journal folder, journal and
// default head together, no longer goes unnoticed. The server is to place it
// in a different protected location (for example the config directory when
// the journal is in the data directory) and pass it to OpenJournalAnchored.
// Both locations are writable by the same OS user, so this detects
// accidental or partial loss and naive tampering, not an attacker who
// controls the account; that limit is stated in doc 36.
func NewExternalFileAnchor(journalPath, anchorPath string, key []byte) (Anchor, error) {
	jd, err := filepath.Abs(filepath.Dir(journalPath))
	if err != nil {
		return nil, err
	}
	ap, err := filepath.Abs(anchorPath)
	if err != nil {
		return nil, err
	}
	ad := filepath.Dir(ap)
	rel, err := filepath.Rel(jd, ad)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(jd, ad) || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return nil, fmt.Errorf("%w: %s is inside %s", ErrAnchorPlacement, ap, jd)
	}
	if len(key) < 32 {
		return nil, fmt.Errorf("breakglass: the anchor key must be at least 32 bytes")
	}
	return fileAnchor{path: ap, key: key}, nil
}
