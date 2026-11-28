package edi

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Parse reads one interchange from raw bytes, decoding values with the character set its envelope declares
// (EDIFACT UNB S001; X12 is UTF-8).
func Parse(data []byte, lim Limits) (*Tree, error) { return parse(data, lim, false) }

// ParseText reads one interchange from text that is already UTF-8 (a webhook text body, a CEL value): values are
// checked against the declared character set, not decoded.
func ParseText(text string, lim Limits) (*Tree, error) { return parse([]byte(text), lim, true) }

func parse(data []byte, lim Limits, text bool) (*Tree, error) {
	if lim.MaxBytes == 0 {
		lim = DefaultLimits
	}
	if len(data) > lim.MaxBytes {
		return nil, &Error{Code: CodeLimit, Msg: fmt.Sprintf("interchange over %d bytes", lim.MaxBytes)}
	}
	switch {
	case bytes.HasPrefix(data, []byte("UNA")), bytes.HasPrefix(data, []byte("UNB")):
		return parseEDIFACT(data, lim, text)
	case bytes.HasPrefix(data, []byte("ISA")):
		return parseX12(data, lim, text)
	}
	return nil, &Error{Code: CodeSyntax, Msg: "not an EDIFACT (UNA/UNB) or X12 (ISA) interchange"}
}

// checkSeparators refuses service characters that are letters, digits, spaces or control characters, or that
// are not all different.
func checkSeparators(s Separators) error {
	seen := map[byte]string{}
	for _, x := range []struct {
		name string
		c    byte
	}{{"component", s.Component}, {"element", s.Element}, {"release", s.Release}, {"repetition", s.Repetition}, {"segment", s.Segment}} {
		if x.c == 0 {
			continue
		}
		c := x.c
		if c <= ' ' || c >= 0x7f || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			return fmt.Errorf("the %s separator 0x%02x is not a printable ASCII mark", x.name, c)
		}
		if o, dup := seen[c]; dup {
			return fmt.Errorf("the %s and %s separators are the same character", o, x.name)
		}
		seen[c] = x.name
	}
	if s.Decimal != 0 && s.Decimal != '.' && s.Decimal != ',' {
		return fmt.Errorf("the decimal mark must be . or ,")
	}
	if s.Element == 0 || s.Segment == 0 || s.Component == 0 {
		return fmt.Errorf("the component, element and segment separators are required")
	}
	return nil
}

func envErr(s *rawSeg, format string, a ...any) error {
	return &Error{Code: CodeEnvelope, Seg: s.n, Tag: s.Tag, Offset: s.off, Msg: fmt.Sprintf(format, a...)}
}

// countIs compares a trailer count with the real one.
func countIs(s *rawSeg, got string, want int, what string) error {
	n, err := strconv.Atoi(got)
	if err != nil || n != want || strings.HasPrefix(got, "+") || strings.HasPrefix(got, "-") {
		return envErr(s, "the trailer counts %s %s, there are %d", got, what, want)
	}
	return nil
}

func joinFrom(s *Segment, e, from int) string {
	if e < 1 || e > len(s.Elements) || len(s.Elements[e-1]) == 0 {
		return ""
	}
	c := s.Elements[e-1][0]
	if from > len(c) {
		return ""
	}
	return strings.Join(c[from-1:], ":")
}

func boolPtr(b bool) *bool { return &b }

func parseEDIFACT(data []byte, lim Limits, text bool) (*Tree, error) {
	sep := Separators{Component: ':', Element: '+', Decimal: '.', Release: '?', Segment: '\''}
	pos := 0
	if bytes.HasPrefix(data, []byte("UNA")) {
		if len(data) < 9 {
			return nil, &Error{Code: CodeSyntax, Seg: 1, Tag: "UNA", Msg: "UNA needs six service characters"}
		}
		sep = Separators{Component: data[3], Element: data[4], Decimal: data[5], Release: data[6], Repetition: data[7], Segment: data[8], UNA: true}
		if sep.Release == ' ' {
			sep.Release = 0
		}
		if sep.Repetition == ' ' {
			sep.Repetition = 0
		}
		if err := checkSeparators(sep); err != nil {
			return nil, &Error{Code: CodeSyntax, Seg: 1, Tag: "UNA", Msg: err.Error()}
		}
		pos = 9
	}
	lx := &lexer{data: data, pos: pos, sep: sep, std: EDIFACT, lim: lim}
	if sep.UNA {
		lx.n = 1 // UNA is segment 1
	}
	first, err := lx.next()
	if err != nil {
		return nil, err
	}
	if first == nil || first.Tag != "UNB" {
		return nil, &Error{Code: CodeEnvelope, Msg: "the interchange does not start with UNB"}
	}
	if !sep.UNA && first.comp(1, 2) == "4" {
		// syntax version 4 without UNA: the default repetition separator is *
		sep.Repetition = '*'
		lx = &lexer{data: data, pos: pos, sep: sep, std: EDIFACT, lim: lim}
		if first, err = lx.next(); err != nil {
			return nil, err
		}
	}
	cs, err := charsetFor(first.comp(1, 1))
	if err != nil {
		return nil, &Error{Code: CodeCharset, Seg: first.n, Tag: "UNB", Offset: first.off, Msg: err.Error()}
	}
	if err := convert(first, cs, text); err != nil {
		return nil, err
	}
	t := &Tree{Standard: EDIFACT, Syntax: Syntax{Charset: first.comp(1, 1), Version: first.comp(1, 2)}}
	hdr := first.Segment
	t.Interchange = Interchange{Segment: (&hdr).clone(), Sender: hdr.comp(2, 1), SenderQualifier: hdr.comp(2, 2),
		Receiver: hdr.comp(3, 1), ReceiverQualifier: hdr.comp(3, 2), Date: hdr.comp(4, 1), Time: hdr.comp(4, 2),
		Control: hdr.comp(5, 1), Test: boolPtr(hdr.comp(11, 1) == "1")}
	if ix := t.Interchange; t.Syntax.Charset == "" || t.Syntax.Version == "" || ix.Sender == "" || ix.Receiver == "" || ix.Date == "" || ix.Time == "" || ix.Control == "" {
		return nil, envErr(first, "UNB needs a syntax identifier and version, a sender, a recipient, a date and time, and a control reference")
	}
	var cur *Message
	group, groupMsgs, outside := -1, 0, 0
	for {
		s, err := lx.next()
		if err != nil {
			return nil, err
		}
		if s == nil {
			return nil, &Error{Code: CodeEnvelope, Msg: "the interchange has no UNZ"}
		}
		if err := convert(s, cs, text); err != nil {
			return nil, err
		}
		switch s.Tag {
		case "UNA", "UNB":
			return nil, envErr(s, "a second interchange: one interchange per text")
		case "UNG":
			if cur != nil {
				return nil, envErr(s, "UNG inside a message")
			}
			if group >= 0 {
				return nil, envErr(s, "UNG before the UNE of the previous group")
			}
			if outside > 0 {
				return nil, envErr(s, "UNG after messages outside a group")
			}
			g := s.Segment
			t.Groups = append(t.Groups, Group{Segment: (&g).clone(), Type: g.comp(1, 1), Sender: g.comp(2, 1), Receiver: g.comp(3, 1),
				Date: g.comp(4, 1), Time: g.comp(4, 2), Control: g.comp(5, 1), Version: joinFrom(&g, 7, 1)})
			group, groupMsgs = len(t.Groups)-1, 0
		case "UNE":
			if cur != nil {
				return nil, envErr(s, "UNE inside a message")
			}
			if group < 0 {
				return nil, envErr(s, "UNE without UNG")
			}
			if err := countIs(s, s.comp(1, 1), groupMsgs, "messages"); err != nil {
				return nil, err
			}
			if s.comp(2, 1) != t.Groups[group].Control {
				return nil, envErr(s, "the UNE reference differs from the UNG reference")
			}
			group = -1
		case "UNH":
			if cur != nil {
				return nil, envErr(s, "UNH before the UNT of the previous message")
			}
			if len(t.Groups) > 0 && group < 0 {
				return nil, envErr(s, "a message outside a group in an interchange with groups")
			}
			if len(t.Messages) >= lim.MaxMessages {
				return nil, &Error{Code: CodeLimit, Seg: s.n, Tag: s.Tag, Offset: s.off, Msg: fmt.Sprintf("more than %d messages", lim.MaxMessages)}
			}
			h := s.Segment
			cur = &Message{Group: group, Segment: (&h).clone(), Type: h.comp(2, 1), Version: joinFrom(&h, 2, 2), Ref: h.comp(1, 1)}
			if cur.Type == "" || cur.Ref == "" {
				return nil, envErr(s, "UNH needs a reference and a message type")
			}
		case "UNT":
			if cur == nil {
				return nil, envErr(s, "UNT without UNH")
			}
			if err := countIs(s, s.comp(1, 1), len(cur.Segments)+2, "segments"); err != nil {
				return nil, err
			}
			if s.comp(2, 1) != cur.Ref {
				return nil, envErr(s, "the UNT reference differs from the UNH reference")
			}
			t.Messages = append(t.Messages, *cur)
			cur = nil
			if group >= 0 {
				groupMsgs++
			} else {
				outside++
			}
		case "UNZ":
			if cur != nil {
				return nil, envErr(s, "UNZ inside a message")
			}
			if group >= 0 {
				return nil, envErr(s, "UNZ before the UNE of the last group")
			}
			want, what := len(t.Messages), "messages"
			if len(t.Groups) > 0 {
				want, what = len(t.Groups), "groups"
			}
			if err := countIs(s, s.comp(1, 1), want, what); err != nil {
				return nil, err
			}
			if s.comp(2, 1) != t.Interchange.Control {
				return nil, envErr(s, "the UNZ reference differs from the UNB reference")
			}
			lx.skipSpace()
			if lx.pos < len(data) {
				return nil, envErr(s, "data after UNZ")
			}
			t.Separators = lx.sep
			return t, nil
		default:
			if cur == nil {
				return nil, envErr(s, "a segment outside a message")
			}
			cur.Segments = append(cur.Segments, s.Segment)
		}
	}
}

// isaWidths are the fixed widths of ISA01..ISA16.
var isaWidths = [16]int{2, 10, 2, 10, 2, 15, 2, 15, 6, 4, 1, 5, 9, 1, 1, 1}

func parseX12(data []byte, lim Limits, text bool) (*Tree, error) {
	if len(data) < 106 {
		return nil, &Error{Code: CodeSyntax, Seg: 1, Tag: "ISA", Msg: "ISA is shorter than 106 characters"}
	}
	el := data[3]
	isa := Segment{Tag: "ISA"}
	p := 3
	for i, w := range isaWidths {
		if data[p] != el {
			// the separator before ISA(i+1) is missing, so ISA(i) has the wrong width (data[3] is the first separator)
			return nil, &Error{Code: CodeSyntax, Seg: 1, Tag: "ISA", Msg: fmt.Sprintf("ISA%02d is not %d characters wide", i, isaWidths[i-1])}
		}
		isa.Elements = append(isa.Elements, elem(string(data[p+1:p+1+w])))
		p += 1 + w
	}
	sep := Separators{Element: el, Component: data[104], Segment: data[105]}
	version := isa.comp(12, 1)
	if version >= "00402" {
		sep.Repetition = data[82]
	}
	if err := checkSeparators(sep); err != nil {
		return nil, &Error{Code: CodeSyntax, Seg: 1, Tag: "ISA", Msg: err.Error()}
	}
	for i, w := range isaWidths[:15] {
		v := isa.comp(i+1, 1)
		if i == 10 {
			continue // ISA11 is the repetition separator from 00402
		}
		for k := 0; k < len(v); k++ {
			if c := v[k]; c == sep.Element || c == sep.Segment || c == sep.Component || sep.Repetition != 0 && c == sep.Repetition {
				return nil, &Error{Code: CodeSyntax, Seg: 1, Tag: "ISA", Msg: fmt.Sprintf("ISA%02d holds a separator", i+1)}
			}
		}
		if (i == 8 || i == 9 || i == 12) && !digits(v) {
			return nil, &Error{Code: CodeSyntax, Seg: 1, Tag: "ISA", Msg: fmt.Sprintf("ISA%02d must be %d digits", i+1, w)}
		}
	}
	if strings.TrimSpace(isa.comp(6, 1)) == "" || strings.TrimSpace(isa.comp(8, 1)) == "" {
		return nil, &Error{Code: CodeEnvelope, Seg: 1, Tag: "ISA", Msg: "ISA needs a sender and a receiver"}
	}
	cs := x12Charset
	first := &rawSeg{Segment: isa, n: 1}
	if err := convert(first, cs, text); err != nil {
		return nil, err
	}
	trim := func(s string) string { return strings.TrimRight(s, " ") }
	t := &Tree{Standard: X12, Syntax: Syntax{Version: version}}
	t.Interchange = Interchange{Segment: isa.clone(), SenderQualifier: isa.comp(5, 1), Sender: trim(isa.comp(6, 1)),
		ReceiverQualifier: isa.comp(7, 1), Receiver: trim(isa.comp(8, 1)), Date: isa.comp(9, 1), Time: isa.comp(10, 1),
		Control: isa.comp(13, 1), Test: boolPtr(isa.comp(15, 1) == "T")}
	lx := &lexer{data: data, pos: 106, sep: sep, std: X12, lim: lim, n: 1}
	lx.skipSpace()
	var cur *Message
	group, groupMsgs := -1, 0
	for {
		s, err := lx.next()
		if err != nil {
			return nil, err
		}
		if s == nil {
			return nil, &Error{Code: CodeEnvelope, Msg: "the interchange has no IEA"}
		}
		if err := convert(s, cs, text); err != nil {
			return nil, err
		}
		switch s.Tag {
		case "ISA":
			return nil, envErr(s, "a second interchange: one interchange per text")
		case "GS":
			if cur != nil || group >= 0 {
				return nil, envErr(s, "GS before the GE of the previous group")
			}
			g := s.Segment
			t.Groups = append(t.Groups, Group{Segment: (&g).clone(), Type: g.comp(1, 1), Sender: g.comp(2, 1), Receiver: g.comp(3, 1),
				Date: g.comp(4, 1), Time: g.comp(5, 1), Control: g.comp(6, 1), Version: g.comp(8, 1)})
			group, groupMsgs = len(t.Groups)-1, 0
			if g := t.Groups[group]; g.Type == "" || g.Date == "" || g.Time == "" || g.Control == "" || g.Version == "" {
				return nil, envErr(s, "GS needs a functional id, a date and time, a control number and a version")
			}
		case "GE":
			if cur != nil {
				return nil, envErr(s, "GE inside a transaction set")
			}
			if group < 0 {
				return nil, envErr(s, "GE without GS")
			}
			if err := countIs(s, s.comp(1, 1), groupMsgs, "transaction sets"); err != nil {
				return nil, err
			}
			if s.comp(2, 1) != t.Groups[group].Control {
				return nil, envErr(s, "the GE control number differs from the GS control number")
			}
			group = -1
		case "ST":
			if cur != nil {
				return nil, envErr(s, "ST before the SE of the previous transaction set")
			}
			if group < 0 {
				return nil, envErr(s, "a transaction set outside a GS group")
			}
			if len(t.Messages) >= lim.MaxMessages {
				return nil, &Error{Code: CodeLimit, Seg: s.n, Tag: s.Tag, Offset: s.off, Msg: fmt.Sprintf("more than %d transaction sets", lim.MaxMessages)}
			}
			h := s.Segment
			cur = &Message{Group: group, Segment: (&h).clone(), Type: h.comp(1, 1), Ref: h.comp(2, 1), Version: h.comp(3, 1)}
			if cur.Type == "" || cur.Ref == "" {
				return nil, envErr(s, "ST needs a type and a control number")
			}
		case "SE":
			if cur == nil {
				return nil, envErr(s, "SE without ST")
			}
			if err := countIs(s, s.comp(1, 1), len(cur.Segments)+2, "segments"); err != nil {
				return nil, err
			}
			if s.comp(2, 1) != cur.Ref {
				return nil, envErr(s, "the SE control number differs from the ST control number")
			}
			t.Messages = append(t.Messages, *cur)
			cur = nil
			groupMsgs++
		case "IEA":
			if cur != nil || group >= 0 {
				return nil, envErr(s, "IEA before the GE of the last group")
			}
			if err := countIs(s, s.comp(1, 1), len(t.Groups), "groups"); err != nil {
				return nil, err
			}
			if s.comp(2, 1) != t.Interchange.Control {
				return nil, envErr(s, "the IEA control number differs from ISA13")
			}
			lx.skipSpace()
			if lx.pos < len(data) {
				return nil, envErr(s, "data after IEA")
			}
			t.Separators = lx.sep
			return t, nil
		default:
			if cur == nil {
				return nil, envErr(s, "a segment outside a transaction set")
			}
			cur.Segments = append(cur.Segments, s.Segment)
		}
	}
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
