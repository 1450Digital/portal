// Package envfile parses and edits .env files without disturbing them:
// comments, blank lines, ordering, `export` prefixes and quoting survive a
// parse/serialise round trip byte for byte, and edits touch only the lines
// they change.
package envfile

import (
	"bytes"
	"fmt"
	"strings"
)

// Line is one logical line of a .env file. A quoted value may span
// several physical lines; Raw holds all of them, including the final newline.
type Line struct {
	Raw   string
	Key   string // empty for blank lines, comments and unparseable lines
	Value string // decoded value, for assignments
}

// IsAssignment reports whether the line sets a key.
func (l Line) IsAssignment() bool { return l.Key != "" }

// Doc is a parsed .env file.
type Doc struct {
	Lines []Line
}

// Parse never fails: lines it can't understand are kept verbatim as
// non-assignments, so serialising always reproduces the input.
func Parse(src []byte) *Doc {
	d := &Doc{}
	s := string(src)
	for len(s) > 0 {
		n := strings.IndexByte(s, '\n')
		if n < 0 {
			n = len(s)
		} else {
			n++
		}
		raw := s[:n]
		key, val, ok, consumed := parseAssignment(s)
		if ok {
			raw = s[:consumed]
			d.Lines = append(d.Lines, Line{Raw: raw, Key: key, Value: val})
			s = s[consumed:]
			continue
		}
		d.Lines = append(d.Lines, Line{Raw: raw})
		s = s[n:]
	}
	return d
}

// Bytes serialises the document.
func (d *Doc) Bytes() []byte {
	var b bytes.Buffer
	for _, l := range d.Lines {
		b.WriteString(l.Raw)
	}
	return b.Bytes()
}

// Get returns the value of key. As in dotenv, the last assignment wins.
func (d *Doc) Get(key string) (string, bool) {
	i := d.last(key)
	if i < 0 {
		return "", false
	}
	return d.Lines[i].Value, true
}

// Keys returns each key once, in order of first appearance.
func (d *Doc) Keys() []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range d.Lines {
		if l.IsAssignment() && !seen[l.Key] {
			seen[l.Key] = true
			out = append(out, l.Key)
		}
	}
	return out
}

// Map returns the effective key/value pairs.
func (d *Doc) Map() map[string]string {
	m := map[string]string{}
	for _, l := range d.Lines {
		if l.IsAssignment() {
			m[l.Key] = l.Value
		}
	}
	return m
}

func (d *Doc) last(key string) int {
	for i := len(d.Lines) - 1; i >= 0; i-- {
		if d.Lines[i].Key == key {
			return i
		}
	}
	return -1
}

// Set assigns key. An existing assignment is rewritten in place (keeping an
// `export ` prefix); a new key is appended. raw, if non-empty, is used as the
// exact line text (it must parse to key=value); otherwise the value is
// formatted with the minimum quoting it needs.
func (d *Doc) Set(key, value, raw string) error {
	if !validKey(key) {
		return fmt.Errorf("envfile: invalid key %q", key)
	}
	if raw == "" {
		raw = key + "=" + Quote(value) + "\n"
		if i := d.last(key); i >= 0 && strings.HasPrefix(strings.TrimLeft(d.Lines[i].Raw, " \t"), "export ") {
			raw = "export " + raw
		}
	} else if !strings.HasSuffix(raw, "\n") {
		raw += "\n"
	}
	line := Line{Raw: raw, Key: key, Value: value}
	if i := d.last(key); i >= 0 {
		d.dropOthers(key, i)
		d.Lines[d.last(key)] = line
		return nil
	}
	d.ensureTrailingNewline()
	d.Lines = append(d.Lines, line)
	return nil
}

// InsertAfter adds a new key directly after the last assignment of anchor,
// or at the end if anchor is absent. Use Set for keys that already exist.
func (d *Doc) InsertAfter(anchor, key, value, raw string) error {
	i := d.last(anchor)
	if i < 0 || anchor == "" {
		return d.Set(key, value, raw)
	}
	if err := d.Set(key, value, raw); err != nil {
		return err
	}
	// Set appended it; move it into place.
	added := d.Lines[len(d.Lines)-1]
	d.Lines = d.Lines[:len(d.Lines)-1]
	d.Lines = append(d.Lines[:i+1], append([]Line{added}, d.Lines[i+1:]...)...)
	return nil
}

// Delete removes every assignment of key.
func (d *Doc) Delete(key string) {
	out := d.Lines[:0]
	for _, l := range d.Lines {
		if l.Key != key {
			out = append(out, l)
		}
	}
	d.Lines = out
}

// dropOthers removes every assignment of key except the one at keep.
func (d *Doc) dropOthers(key string, keep int) {
	out := d.Lines[:0]
	for i, l := range d.Lines {
		if l.Key != key || i == keep {
			out = append(out, l)
		}
	}
	d.Lines = out
}

func (d *Doc) ensureTrailingNewline() {
	if n := len(d.Lines); n > 0 && !strings.HasSuffix(d.Lines[n-1].Raw, "\n") {
		d.Lines[n-1].Raw += "\n"
	}
}

func validKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case (r >= '0' && r <= '9') || r == '.' || r == '-':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// parseAssignment tries to read one assignment at the start of s. It returns
// how many bytes of s the assignment occupies (several lines for a quoted
// value that spans them).
func parseAssignment(s string) (key, value string, ok bool, consumed int) {
	i := 0
	skipBlank := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
	}
	skipBlank()
	if strings.HasPrefix(s[i:], "export ") || strings.HasPrefix(s[i:], "export\t") {
		i += len("export")
		skipBlank()
	}
	start := i
	for i < len(s) && s[i] != '=' && s[i] != '\n' && s[i] != ' ' && s[i] != '\t' {
		i++
	}
	key = s[start:i]
	if !validKey(key) {
		return "", "", false, 0
	}
	skipBlank()
	if i >= len(s) || s[i] != '=' {
		return "", "", false, 0
	}
	i++
	skipBlank()

	endOfLine := func(from int) int {
		n := strings.IndexByte(s[from:], '\n')
		if n < 0 {
			return len(s)
		}
		return from + n + 1
	}

	if i < len(s) && s[i] == '`' {
		// As dotenv reads them: everything up to the next backtick, as it is.
		// One that isn't closed is an ordinary character (below).
		if n := strings.IndexByte(s[i+1:], '`'); n >= 0 {
			after := i + 1 + n + 1
			end := endOfLine(after)
			if t := strings.TrimSpace(s[after:end]); t == "" || t[0] == '#' {
				return key, s[i+1 : after-1], true, end
			}
		}
	}
	if i < len(s) && (s[i] == '"' || s[i] == '\'') {
		q := s[i]
		var b strings.Builder
		j := i + 1
		for j < len(s) {
			c := s[j]
			if c == q {
				// Only whitespace or a comment may follow the closing quote.
				rest := s[j+1 : endOfLine(j+1)]
				t := strings.TrimRight(rest, "\r\n")
				t = strings.TrimLeft(t, " \t")
				if t != "" && t[0] != '#' {
					return "", "", false, 0
				}
				return key, b.String(), true, endOfLine(j + 1)
			}
			if q == '"' && c == '\\' && j+1 < len(s) {
				j++
				switch s[j] {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte(s[j]) // \" \\ \$ and anything else: literal
				}
				j++
				continue
			}
			b.WriteByte(c)
			j++
		}
		return "", "", false, 0 // unterminated
	}

	end := endOfLine(i)
	v := strings.TrimRight(s[i:end], "\r\n")
	if k := strings.Index(v, " #"); k >= 0 {
		v = v[:k]
	} else if k := strings.Index(v, "\t#"); k >= 0 {
		v = v[:k]
	}
	return key, strings.TrimRight(v, " \t"), true, end
}

// Quote formats a value with the least quoting that parses back to it.
func Quote(v string) string {
	if v == "" {
		return ""
	}
	plain := true
	for _, r := range v {
		if r == ' ' || r == '\t' || r == '#' || r == '"' || r == '\'' || r == '\\' || r == '\n' || r == '\r' || r == '`' || r == '$' {
			plain = false
			break
		}
	}
	if plain {
		return v
	}
	if !strings.ContainsAny(v, "'\n\r") {
		return "'" + v + "'"
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "$", `\$`)
	return `"` + r.Replace(v) + `"`
}
