package edi

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// charset is a syntax identifier's repertoire (contract 0095 §2). A single-byte ISO 8859 set decodes bytes to
// UTF-8 and encodes back; the others are UTF-8 with an optional repertoire check.
type charset struct {
	name  string
	cm    *charmap.Charmap // ISO 8859 sets
	allow func(r rune) bool
}

// levelA and levelB are the ISO 9735 repertoires of syntax levels A and B: level B is level A plus the lower case
// letters. Real traffic sometimes sends lower case under UNOA; it is refused (contract 0095 §2).
const (
	levelA = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 .,-()/='+:?!\"%&*;<>"
	levelB = levelA + "abcdefghijklmnopqrstuvwxyz"
)

var charsets = map[string]*charset{
	"UNOA": {name: "UNOA", allow: func(r rune) bool { return r < 0x80 && strings.ContainsRune(levelA, r) }},
	"UNOB": {name: "UNOB", allow: func(r rune) bool { return r < 0x80 && strings.ContainsRune(levelB, r) }},
	// the IATA syntax identifiers carry the same repertoires (the IATA PAORES example uses IATB)
	"IATA": {name: "IATA", allow: func(r rune) bool { return r < 0x80 && strings.ContainsRune(levelA, r) }},
	"IATB": {name: "IATB", allow: func(r rune) bool { return r < 0x80 && strings.ContainsRune(levelB, r) }},
	"UNOC": {name: "UNOC", cm: charmap.ISO8859_1},
	"UNOD": {name: "UNOD", cm: charmap.ISO8859_2},
	"UNOE": {name: "UNOE", cm: charmap.ISO8859_5},
	"UNOF": {name: "UNOF", cm: charmap.ISO8859_7},
	"UNOG": {name: "UNOG", cm: charmap.ISO8859_3},
	"UNOH": {name: "UNOH", cm: charmap.ISO8859_4},
	"UNOI": {name: "UNOI", cm: charmap.ISO8859_6},
	"UNOJ": {name: "UNOJ", cm: charmap.ISO8859_8},
	"UNOK": {name: "UNOK", cm: charmap.ISO8859_9},
	"UNOL": {name: "UNOL", cm: charmap.ISO8859_15},
	"UNOW": {name: "UNOW"},
	"UNOY": {name: "UNOY"},
}

// x12Charset is X12's: UTF-8, control characters refused.
var x12Charset = &charset{name: "X12"}

// charsetFor returns the set of an EDIFACT syntax identifier. UNOX (ISO 2022 code extension) and identifiers the
// kernel does not know are refused: guessing a character set would decode a partner's bytes wrongly.
func charsetFor(id string) (*charset, error) {
	if id == "UNOX" {
		return nil, fmt.Errorf("character set UNOX (ISO 2022 code extension) is not supported")
	}
	if c, ok := charsets[id]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("the syntax identifier is not a known character set (UNOA..UNOL, UNOW, UNOY, IATA, IATB)")
}

// control reports a C0 or C1 control character or DEL.
func control(r rune) bool { return r < 0x20 || r >= 0x7f && r < 0xa0 }

// decode turns raw bytes of this set into UTF-8 text, refusing control characters and characters outside the set.
func (c *charset) decode(raw string) (string, error) {
	if c.cm != nil {
		var b strings.Builder
		for i := 0; i < len(raw); i++ {
			r := c.cm.DecodeByte(raw[i])
			if control(r) || r == utf8.RuneError {
				return "", fmt.Errorf("byte 0x%02x is not a %s character", raw[i], c.name)
			}
			b.WriteRune(r)
		}
		return b.String(), nil
	}
	return raw, c.check(raw)
}

// check reports a character of text (UTF-8) that this set cannot carry.
func (c *charset) check(text string) error {
	if !utf8.ValidString(text) {
		return fmt.Errorf("text is not valid UTF-8")
	}
	for _, r := range text {
		if control(r) {
			return fmt.Errorf("control character U+%04X", r)
		}
		if c.allow != nil && !c.allow(r) {
			return fmt.Errorf("U+%04X is not a %s character", r, c.name)
		}
		if c.cm != nil {
			if _, ok := c.cm.EncodeRune(r); !ok {
				return fmt.Errorf("U+%04X is not a %s character", r, c.name)
			}
		}
	}
	return nil
}

// encodeChecked turns UTF-8 text whose characters were checked into this set's bytes.
func (c *charset) encodeChecked(text string) []byte {
	if c.cm == nil {
		return []byte(text)
	}
	out := make([]byte, 0, len(text))
	for _, r := range text {
		b, _ := c.cm.EncodeRune(r)
		out = append(out, b)
	}
	return out
}
