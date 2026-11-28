// Package edi parses and renders EDI interchanges, UN/EDIFACT (ISO 9735) and ANSI ASC X12, into one generic tree
// (contract 0095). It checks syntax, character sets and control envelopes, never message directories: what a
// segment means is the business of the connector or flow that reads it.
package edi

import (
	"fmt"
	"strings"
)

// Standards.
const (
	EDIFACT = "edifact"
	X12     = "x12"
)

// Error codes (contract 0095 §2, §3).
const (
	CodeSyntax   = "edi_syntax"   // the text is not an interchange of its standard
	CodeEnvelope = "edi_envelope" // a header, trailer, count or control reference is missing or wrong
	CodeCharset  = "edi_charset"  // a character outside the declared character set, or a control character
	CodeLimit    = "edi_limit"    // a size limit was passed
	CodeRender   = "edi_render"   // a tree that cannot be written as an interchange
)

// Error is a parse or render failure. Seg is the 1-based segment number (0 when the failure is not in a segment),
// Tag its tag, Offset the byte offset of the segment in the input. The message never quotes input beyond the tag.
type Error struct {
	Code   string
	Seg    int
	Tag    string
	Offset int
	Msg    string
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.Code)
	b.WriteString(": ")
	if e.Seg > 0 {
		fmt.Fprintf(&b, "segment %d", e.Seg)
		if e.Tag != "" {
			fmt.Fprintf(&b, " (%s)", e.Tag)
		}
		fmt.Fprintf(&b, " at byte %d: ", e.Offset)
	}
	b.WriteString(e.Msg)
	return b.String()
}

// Limits bound what Parse reads and what Render accepts (contract 0095 §2). The per-interchange totals bound the
// memory a tree takes, whatever its shape: every element and every value costs a slice header and a string.
type Limits struct {
	MaxBytes         int
	MaxSegments      int
	MaxMessages      int
	MaxSegmentBytes  int
	MaxElements      int // per segment
	MaxSegmentValues int // components over all elements and repetitions of one segment
	MaxComponents    int // per repetition of an element
	MaxRepeats       int // per element
	MaxTotalElements int // per interchange
	MaxTotalValues   int // per interchange
}

// DefaultLimits are the contract's limits for a file (an SFTP get, the library entry point).
var DefaultLimits = Limits{MaxBytes: 8 << 20, MaxSegments: 100000, MaxMessages: 10000, MaxSegmentBytes: 64 << 10,
	MaxElements: 512, MaxSegmentValues: 2048, MaxComponents: 99, MaxRepeats: 99, MaxTotalElements: 200000,
	MaxTotalValues: 400000}

// TextLimits are DefaultLimits with the 1 MiB input of a webhook body (contract 0017 §7) and of a CEL text argument:
// edi_parse and body: edi read at most this much.
var TextLimits = func() Limits { l := DefaultLimits; l.MaxBytes = 1 << 20; return l }()

// Separators are the service characters. Repetition 0 means none. Suffix is what follows each segment terminator
// (a line break or nothing).
type Separators struct {
	Component, Element, Decimal, Release, Repetition, Segment byte
	UNA                                                       bool // EDIFACT: the input had (or the output gets) a UNA
	Suffix                                                    string
}

// Segment is one segment: its tag and its elements.
type Segment struct {
	Tag      string
	Elements []Element
}

// Element is one data element: its repetitions (one unless the repetition separator split it), each a list of
// components.
type Element [][]string

// Syntax is the character set and syntax version: EDIFACT UNB S001 (UNOC, 3), X12 ISA12 (charset empty).
type Syntax struct {
	Charset, Version string
}

// Interchange is the UNB/ISA envelope. Segment is the header as received (nil when building).
type Interchange struct {
	Segment                                                          *Segment
	Sender, SenderQualifier, Receiver, ReceiverQualifier, Date, Time string
	Control                                                          string
	Test                                                             *bool
}

// Group is a UNG/UNE (EDIFACT, optional) or GS/GE (X12) functional group.
type Group struct {
	Segment                                              *Segment
	Type, Sender, Receiver, Date, Time, Control, Version string
}

// Message is one UNH...UNT or ST...SE message; Segments is its body without header and trailer. Group indexes
// Tree.Groups, -1 for none.
type Message struct {
	Group              int
	Segment            *Segment
	Type, Version, Ref string
	Segments           []Segment
}

// Tree is one interchange.
type Tree struct {
	Standard    string
	Syntax      Syntax
	Separators  Separators
	Interchange Interchange
	Groups      []Group
	Messages    []Message
}

// comp returns component c (1-based) of element e (1-based) of s, first repetition; "" when absent.
func (s *Segment) comp(e, c int) string {
	if s == nil || e < 1 || e > len(s.Elements) {
		return ""
	}
	el := s.Elements[e-1]
	if len(el) == 0 || c < 1 || c > len(el[0]) {
		return ""
	}
	return el[0][c-1]
}

// setComp writes component c of element e (first repetition), growing the segment as needed.
func (s *Segment) setComp(e, c int, v string) {
	for len(s.Elements) < e {
		s.Elements = append(s.Elements, Element{{""}})
	}
	el := s.Elements[e-1]
	if len(el) == 0 {
		el = Element{{""}}
	}
	for len(el[0]) < c {
		el[0] = append(el[0], "")
	}
	el[0][c-1] = v
	s.Elements[e-1] = el
}

// clone deep-copies a segment.
func (s *Segment) clone() *Segment {
	if s == nil {
		return nil
	}
	out := &Segment{Tag: s.Tag, Elements: make([]Element, len(s.Elements))}
	for i, el := range s.Elements {
		reps := make(Element, len(el))
		for j, r := range el {
			reps[j] = append([]string(nil), r...)
		}
		out.Elements[i] = reps
	}
	return out
}

// elem is an element of one repetition with the given components.
func elem(vals ...string) Element { return Element{vals} }

// envelopeTags are never in a message body.
var envelopeTags = map[string]map[string]bool{
	EDIFACT: {"UNA": true, "UNB": true, "UNG": true, "UNH": true, "UNT": true, "UNE": true, "UNZ": true},
	X12:     {"ISA": true, "GS": true, "ST": true, "SE": true, "GE": true, "IEA": true},
}

// validTag reports whether tag is a segment tag of std: EDIFACT three letters or digits starting with a letter,
// X12 two or three, both upper case.
func validTag(std, tag string) bool {
	min := 3
	if std == X12 {
		min = 2
	}
	if len(tag) < min || len(tag) > 3 || tag[0] < 'A' || tag[0] > 'Z' {
		return false
	}
	for i := 1; i < len(tag); i++ {
		c := tag[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
