package audit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"
)

// An entry's text often comes from a request: a name, a path, a description,
// an id a client sent. So the log bounds what it writes, whoever calls it:
//
//   - a field too long to keep is cut, and says how long it was and its
//     SHA-256, so the record is still written and still identifies it;
//   - text is made valid UTF-8 before it is hashed, because JSON replaces
//     invalid bytes on the way to disk and the chain would then never verify.
//
// Both happen before the entry's hash is computed: the HMAC covers exactly
// what is written. An entry is never refused for its size: most records are
// written after the fact, and refusing one would lose it.

const (
	// maxFieldBytes bounds actor, action and resource.
	maxFieldBytes = 4 << 10
	// maxDetailBytes bounds the encoded detail.
	maxDetailBytes = 64 << 10
	// A detail over its bound keeps its smaller values, up to these.
	maxKeptValue  = 8 << 10
	maxKeptDetail = 32 << 10
	maxOmitted    = 20
	// maxDetailDepth bounds how deeply a detail value may nest. The decoder
	// refuses 10,000 levels and the entry wraps the detail in more, so an
	// unbounded value could write a line the log can't read back, and the
	// server would not start (E10R2-1). No real detail comes near this.
	maxDetailDepth = 64
)

// truncNote is the key of the note a truncated detail carries.
const truncNote = "detail_truncated"

// boundText returns s as valid UTF-8 of at most about maxFieldBytes.
func boundText(s string) string {
	valid := strings.ToValidUTF8(s, "�")
	if len(valid) <= maxFieldBytes {
		return valid
	}
	cut := maxFieldBytes
	for cut > 0 && !utf8.RuneStart(valid[cut]) {
		cut--
	}
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%s…[cut: %d bytes, sha256 %s]", valid[:cut], len(s), hex.EncodeToString(sum[:]))
}

// boundDetail returns detail, or when it is too large to keep, its small
// values and a "detail_truncated" note with the size and SHA-256 of the whole.
// It never changes the caller's map.
func boundDetail(detail map[string]any) (map[string]any, error) {
	if len(detail) == 0 {
		return detail, nil
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return nil, fmt.Errorf("audit: encoding detail: %w", err)
	}
	if len(raw) <= maxDetailBytes && jsonDepth(raw) <= maxDetailDepth {
		return detail, nil
	}
	type field struct {
		k       string
		v, key  []byte
		tooDeep bool
	}
	fields := make([]field, 0, len(detail))
	for k, val := range detail {
		v, err := json.Marshal(val)
		if err != nil {
			return nil, fmt.Errorf("audit: encoding detail: %w", err)
		}
		key, err := json.Marshal(k)
		if err != nil {
			return nil, fmt.Errorf("audit: encoding detail: %w", err)
		}
		fields = append(fields, field{k: k, v: v, key: key, tooDeep: jsonDepth(v) > maxDetailDepth-1})
	}
	// Smallest first, so one huge value doesn't take a moderate one (a
	// command line, a path) with it while the kept budget has room.
	sort.Slice(fields, func(i, j int) bool {
		if a, b := len(fields[i].v)+len(fields[i].key), len(fields[j].v)+len(fields[j].key); a != b {
			return a < b
		}
		return fields[i].k < fields[j].k
	})
	out := map[string]any{}
	var omitted []string
	kept, dropped := 0, 0
	for _, f := range fields {
		// A caller's own key of the note's name is replaced by the note, so
		// it is listed as omitted rather than lost silently.
		if f.k != truncNote && !f.tooDeep && len(f.v) <= maxKeptValue && len(f.key) <= maxKeptValue && kept+len(f.v)+len(f.key) <= maxKeptDetail {
			out[f.k] = detail[f.k]
			kept += len(f.v) + len(f.key)
			continue
		}
		dropped++
		if len(omitted) < maxOmitted {
			omitted = append(omitted, cutName(f.k))
		}
	}
	sort.Strings(omitted)
	sum := sha256.Sum256(raw)
	out[truncNote] = map[string]any{
		"bytes": len(raw), "sha256": hex.EncodeToString(sum[:]), "omitted": omitted, "omitted_count": dropped,
	}
	return out, nil
}

// Keep the spelling of numbers, including large integers. The hash still
// uses the same canonical form as older entries.
func normalizedDetail(detail map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(detail)
	if err != nil {
		return nil, fmt.Errorf("audit: encoding detail: %w", err)
	}
	var out map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		return nil, fmt.Errorf("audit: decoding detail: %w", err)
	}
	return out, nil
}

// Encoding/json accepts case-folded field names and ignores extra ones.
// Verification must see only the exact names the writer uses.
var entryFields = func() map[string]bool {
	fields := make(map[string]bool)
	typ := reflect.TypeFor[Entry]()
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.IsExported() && name != "" && name != "-" {
			fields[name] = true
		}
	}
	return fields
}()

// entryKeyIssue walks a line already accepted by json.Unmarshal. Keep only
// open containers and their decoded keys. Older logs can nest much deeper
// than today's writer allows, so don't use the call stack.
func entryKeyIssue(line []byte) string {
	type frame struct {
		keys    map[string]struct{} // nil for arrays
		wantKey bool
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	var stack []frame
	for {
		token, err := d.Token()
		if err != nil {
			if err == io.EOF {
				return ""
			}
			return "invalid JSON"
		}
		delim, _ := token.(json.Delim)
		if delim == '}' || delim == ']' {
			stack[len(stack)-1] = frame{}
			stack = stack[:len(stack)-1]
			continue
		}
		if len(stack) > 0 {
			parent := &stack[len(stack)-1]
			if parent.wantKey {
				key := token.(string)
				if len(stack) == 1 && !entryFields[key] {
					return "unknown JSON field"
				}
				if _, exists := parent.keys[key]; exists {
					return "duplicate JSON key"
				}
				parent.keys[key] = struct{}{}
				parent.wantKey = false
				continue
			}
			parent.wantKey = parent.keys != nil
		}
		switch delim {
		case '{':
			stack = append(stack, frame{keys: make(map[string]struct{}), wantKey: true})
		case '[':
			stack = append(stack, frame{})
		}
	}
}

// jsonDepth is the deepest nesting of arrays and objects in encoded JSON.
func jsonDepth(raw []byte) int {
	depth, deepest, inString, escaped := 0, 0, false, false
	for _, c := range raw {
		switch {
		case escaped:
			escaped = false
		case inString:
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
		case c == '"':
			inString = true
		case c == '[' || c == '{':
			depth++
			if depth > deepest {
				deepest = depth
			}
		case c == ']' || c == '}':
			depth--
		}
	}
	return deepest
}

// cutName shortens a detail key for the list of omitted ones.
func cutName(k string) string {
	k = strings.ToValidUTF8(k, "�")
	if len(k) <= 100 {
		return k
	}
	return strings.ToValidUTF8(k[:100], "") + "…"
}

// eachLine calls fn with every non-empty line of r, whatever its length: an
// entry an earlier version wrote must never make the log unreadable.
func eachLine(r io.Reader, fn func([]byte) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("audit: reading log: %w", err)
		}
		if trimmed := bytes.TrimRight(line, "\r\n"); len(trimmed) > 0 {
			if ferr := fn(trimmed); ferr != nil {
				return ferr
			}
		}
		if err != nil {
			return nil
		}
	}
}
