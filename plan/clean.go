package plan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf16"
)

// Unsafe reports a character that steers a terminal or hides what a reader
// sees: C0 and C1 controls, which start escape sequences, the format
// characters that reorder text or make it invisible, the separators that
// break a line, and the selectors and fillers that draw nothing, which can
// also smuggle text past a reader. Tab and newline are safe, and so are the
// zero-width joiner and non-joiner, which Persian words and emoji need.
func Unsafe(r rune) bool {
	switch r {
	case '\t', '\n', 0x200c, 0x200d:
		return false
	}
	switch r {
	case 0x034f, 0x115f, 0x1160, 0x17b4, 0x17b5, 0x2800, 0x3164, 0xffa0:
		return true
	}
	return unicode.IsControl(r) ||
		unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// Clean drops what Unsafe reports, such as an escape sequence in a package
// name or a command's output. Everything printed from outside the tool goes
// through it or Line.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		if Unsafe(r) {
			return -1
		}
		return r
	}, s)
}

// Line is Clean for one table cell: it drops newlines too, so a detail cannot
// forge the row after it.
func Line(s string) string { return strings.ReplaceAll(Clean(s), "\n", "") }

// WriteIndented writes v as indented JSON that is safe to print: what Unsafe
// reports and encoding/json lets through, such as C1 controls and bidi
// overrides, is written as a \u escape.
func WriteIndented(w io.Writer, v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := io.WriteString(w, escapeUnsafe(b.String()))
	return err
}

func escapeUnsafe(text string) string {
	var b strings.Builder
	for _, r := range text {
		switch {
		case !Unsafe(r):
			b.WriteRune(r)
		case r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		}
	}
	return b.String()
}

// CleanOutput cleans a command's output for a reader that is not a terminal
// session of the tool's own, such as an agent: in a JSON document every
// string, keys included, loses what Unsafe reports, escaped or not; any other
// text goes through Clean. A JSON document with nothing to clean is returned
// as it was.
func CleanOutput(text string) string {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil || dec.More() {
		return Clean(text)
	}
	if !dirty(doc) {
		return Clean(text)
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if enc.Encode(cleanValue(doc)) != nil {
		return Clean(text)
	}
	return strings.TrimSpace(out.String())
}

// dirty reports whether any string in a decoded JSON document, keys included,
// holds a character Unsafe reports.
func dirty(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.IndexFunc(x, Unsafe) >= 0
	case []any:
		for _, e := range x {
			if dirty(e) {
				return true
			}
		}
	case map[string]any:
		for k, e := range x {
			if dirty(k) || dirty(e) {
				return true
			}
		}
	}
	return false
}

func cleanValue(v any) any {
	switch x := v.(type) {
	case string:
		return Clean(x)
	case []any:
		for i := range x {
			x[i] = cleanValue(x[i])
		}
	case map[string]any:
		cleaned := make(map[string]any, len(x))
		for k, e := range x {
			cleaned[Clean(k)] = cleanValue(e)
		}
		return cleaned
	}
	return v
}
