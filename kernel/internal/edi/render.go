package edi

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultEDIFACT and DefaultX12 are the separators a tree without separators gets.
var (
	DefaultEDIFACT = Separators{Component: ':', Element: '+', Decimal: '.', Release: '?', Segment: '\''}
	DefaultX12     = Separators{Component: '>', Element: '*', Repetition: '^', Segment: '~'}
)

// functionalIDs give an X12 group's GS01 from the first transaction set when the tree has no group.
var functionalIDs = map[string]string{"850": "PO", "855": "PR", "856": "SH", "810": "IN", "997": "FA", "846": "IB",
	"940": "OW", "945": "SW", "820": "RA", "204": "SM", "214": "QM", "860": "PC", "865": "CA", "999": "FA"}

func renderErr(format string, a ...any) error {
	return &Error{Code: CodeRender, Msg: fmt.Sprintf(format, a...)}
}

// Render writes the tree as an interchange in its character set's bytes (contract 0095 §3). now fills a missing
// date or time.
func Render(t *Tree, now time.Time) ([]byte, error) {
	s, cs, err := render(t, now)
	if err != nil {
		return nil, err
	}
	// every value was checked against the set when it was written; separators and line breaks are ASCII
	return cs.encodeChecked(s), nil
}

// RenderText writes the tree as UTF-8 text, every value checked against the declared character set.
func RenderText(t *Tree, now time.Time) (string, error) {
	s, _, err := render(t, now)
	return s, err
}

type writer struct {
	b   strings.Builder
	sep Separators
	std string
	cs  *charset
}

func (w *writer) value(where string, v string) error {
	if err := w.cs.check(v); err != nil {
		return renderErr("%s: %v", where, err)
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == w.sep.Component || c == w.sep.Element || c == w.sep.Segment || w.sep.Repetition != 0 && c == w.sep.Repetition || w.sep.Release != 0 && c == w.sep.Release {
			if w.std == X12 || w.sep.Release == 0 {
				return renderErr("%s holds the separator %q, which X12 cannot escape", where, c)
			}
			w.b.WriteByte(w.sep.Release)
		}
		w.b.WriteByte(c)
	}
	return nil
}

func (w *writer) segment(s *Segment) error {
	if !validTag(w.std, s.Tag) {
		return renderErr("%q is not a segment tag", s.Tag)
	}
	w.b.WriteString(s.Tag)
	for i, el := range s.Elements {
		w.b.WriteByte(w.sep.Element)
		if len(el) > 1 && w.sep.Repetition == 0 {
			return renderErr("%s element %d repeats but there is no repetition separator", s.Tag, i+1)
		}
		for r, rep := range el {
			if r > 0 {
				w.b.WriteByte(w.sep.Repetition)
			}
			for c, v := range rep {
				if c > 0 {
					w.b.WriteByte(w.sep.Component)
				}
				if err := w.value(fmt.Sprintf("%s element %d", s.Tag, i+1), v); err != nil {
					return err
				}
			}
		}
	}
	w.b.WriteByte(w.sep.Segment)
	w.b.WriteString(w.sep.Suffix)
	return nil
}

func (w *writer) body(m *Message) error {
	for i := range m.Segments {
		s := &m.Segments[i]
		if envelopeTags[w.std][s.Tag] {
			return renderErr("%s is an envelope segment: it is written from the message, not its segments", s.Tag)
		}
		if err := w.segment(s); err != nil {
			return err
		}
	}
	return nil
}

func render(t *Tree, now time.Time) (string, *charset, error) {
	if t == nil {
		return "", nil, renderErr("no tree")
	}
	if err := checkShape(t, DefaultLimits); err != nil {
		return "", nil, err
	}
	switch t.Standard {
	case EDIFACT:
		return renderEDIFACT(t, now)
	case X12:
		return renderX12(t, now)
	}
	return "", nil, renderErr("standard must be edifact or x12")
}

func sepsOr(s, def Separators) Separators {
	if s.Element == 0 && s.Segment == 0 && s.Component == 0 {
		def.UNA, def.Suffix = s.UNA, s.Suffix
		return def
	}
	return s
}

// groupsOf lists each group's messages in order; messages without a group go to -1.
func groupsOf(t *Tree) (map[int][]*Message, error) {
	out := map[int][]*Message{}
	for i := range t.Messages {
		m := &t.Messages[i]
		g := m.Group
		if g >= len(t.Groups) || g < -1 {
			return nil, renderErr("message %d names group %d, which does not exist", i+1, g)
		}
		out[g] = append(out[g], m)
	}
	return out, nil
}

func renderEDIFACT(t *Tree, now time.Time) (string, *charset, error) {
	sep := sepsOr(t.Separators, DefaultEDIFACT)
	if err := checkSeparators(sep); err != nil {
		return "", nil, renderErr("%v", err)
	}
	if sep.Decimal == 0 {
		sep.Decimal = '.'
	}
	ix := t.Interchange
	hdr := ix.Segment.clone()
	if hdr == nil {
		hdr = &Segment{Tag: "UNB"}
	}
	hdr.Tag = "UNB"
	charsetID, version := t.Syntax.Charset, t.Syntax.Version
	if charsetID == "" {
		charsetID = hdr.comp(1, 1)
	}
	if version == "" {
		version = hdr.comp(1, 2)
	}
	if charsetID == "" {
		charsetID, version = "UNOC", "3"
	}
	if version == "" {
		version = "3"
	}
	cs, err := charsetFor(charsetID)
	if err != nil {
		return "", nil, renderErr("%v", err)
	}
	if t.Separators.Element == 0 && version == "4" {
		sep.Repetition = '*' // the syntax 4 default
	}
	def := DefaultEDIFACT
	if version == "4" {
		def.Repetition = '*'
	}
	if sep.Component != def.Component || sep.Element != def.Element || sep.Decimal != def.Decimal || sep.Release != def.Release ||
		sep.Repetition != def.Repetition || sep.Segment != def.Segment {
		sep.UNA = true
	}
	hdr.setComp(1, 1, charsetID)
	hdr.setComp(1, 2, version)
	set := func(e, c int, v string) {
		if v != "" {
			hdr.setComp(e, c, v)
		}
	}
	set(2, 1, ix.Sender)
	set(2, 2, ix.SenderQualifier)
	set(3, 1, ix.Receiver)
	set(3, 2, ix.ReceiverQualifier)
	date, clock := ix.Date, ix.Time
	if date == "" && hdr.comp(4, 1) == "" {
		date = now.Format("060102")
		if version == "4" {
			date = now.Format("20060102")
		}
	}
	if clock == "" && hdr.comp(4, 2) == "" {
		clock = now.Format("1504")
	}
	set(4, 1, date)
	set(4, 2, clock)
	set(5, 1, ix.Control)
	if ix.Test != nil {
		if *ix.Test {
			hdr.setComp(11, 1, "1")
		} else if hdr.comp(11, 1) == "1" {
			hdr.setComp(11, 1, "")
			for len(hdr.Elements) > 5 && hdr.comp(len(hdr.Elements), 1) == "" && len(hdr.Elements[len(hdr.Elements)-1][0]) == 1 {
				hdr.Elements = hdr.Elements[:len(hdr.Elements)-1]
			}
		}
	}
	if hdr.comp(2, 1) == "" || hdr.comp(3, 1) == "" {
		return "", nil, renderErr("the interchange needs a sender and a receiver")
	}
	control := hdr.comp(5, 1)
	if control == "" {
		return "", nil, renderErr("the interchange needs a control reference (interchange.control)")
	}
	byGroup, err := groupsOf(t)
	if err != nil {
		return "", nil, err
	}
	if len(t.Groups) > 0 && len(byGroup[-1]) > 0 {
		return "", nil, renderErr("an interchange with groups cannot have messages outside a group")
	}
	w := &writer{sep: sep, std: EDIFACT, cs: cs}
	if sep.UNA {
		rel, rep := sep.Release, sep.Repetition
		if rel == 0 {
			rel = ' '
		}
		if rep == 0 {
			rep = ' '
		}
		w.b.WriteString("UNA")
		w.b.Write([]byte{sep.Component, sep.Element, sep.Decimal, rel, rep, sep.Segment})
		w.b.WriteString(sep.Suffix)
	}
	if err := w.segment(hdr); err != nil {
		return "", nil, err
	}
	seq := 0
	messages := func(list []*Message) error {
		for _, m := range list {
			seq++
			h := m.Segment.clone()
			if h == nil {
				h = &Segment{Tag: "UNH"}
			}
			h.Tag = "UNH"
			ref := m.Ref
			if ref == "" && h.comp(1, 1) == "" {
				ref = strconv.Itoa(seq)
			}
			if ref != "" {
				h.setComp(1, 1, ref)
			}
			if m.Type != "" {
				h.setComp(2, 1, m.Type)
			}
			typ := h.comp(2, 1)
			if typ == "" {
				return renderErr("message %d needs a type", seq)
			}
			// the version is written only when it differs from the header's own components: a parsed header keeps
			// its components as received (an escaped ':' inside one stays a character, contract 0095 §3)
			if m.Version != "" && m.Version != joinFrom(h, 2, 2) {
				h.setComp(2, 1, typ)
				h.Elements[1][0] = append([]string{typ}, strings.Split(m.Version, ":")...)
			}
			if err := w.segment(h); err != nil {
				return err
			}
			if err := w.body(m); err != nil {
				return err
			}
			if err := w.segment(&Segment{Tag: "UNT", Elements: []Element{elem(strconv.Itoa(len(m.Segments) + 2)), elem(h.comp(1, 1))}}); err != nil {
				return err
			}
		}
		return nil
	}
	count := len(t.Messages)
	if len(t.Groups) == 0 {
		if err := messages(byGroup[-1]); err != nil {
			return "", nil, err
		}
	} else {
		count = len(t.Groups)
		for gi := range t.Groups {
			g := &t.Groups[gi]
			gh := g.Segment.clone()
			if gh == nil {
				gh = &Segment{Tag: "UNG"}
			}
			gh.Tag = "UNG"
			gset := func(e, c int, v string) {
				if v != "" {
					gh.setComp(e, c, v)
				}
			}
			gset(1, 1, g.Type)
			gset(2, 1, g.Sender)
			gset(3, 1, g.Receiver)
			gset(4, 1, g.Date)
			gset(4, 2, g.Time)
			ctl := g.Control
			if ctl == "" && gh.comp(5, 1) == "" {
				ctl = strconv.Itoa(gi + 1)
			}
			gset(5, 1, ctl)
			if g.Version != "" && g.Version != joinFrom(gh, 7, 1) {
				gh.setComp(7, 1, "")
				gh.Elements[6][0] = strings.Split(g.Version, ":")
			}
			if err := w.segment(gh); err != nil {
				return "", nil, err
			}
			if err := messages(byGroup[gi]); err != nil {
				return "", nil, err
			}
			if err := w.segment(&Segment{Tag: "UNE", Elements: []Element{elem(strconv.Itoa(len(byGroup[gi]))), elem(gh.comp(5, 1))}}); err != nil {
				return "", nil, err
			}
		}
	}
	if err := w.segment(&Segment{Tag: "UNZ", Elements: []Element{elem(strconv.Itoa(count)), elem(control)}}); err != nil {
		return "", nil, err
	}
	return w.b.String(), cs, nil
}

func pad(v string, w int, zero bool) string {
	if len(v) >= w {
		return v
	}
	if zero {
		return strings.Repeat("0", w-len(v)) + v
	}
	return v + strings.Repeat(" ", w-len(v))
}

func renderX12(t *Tree, now time.Time) (string, *charset, error) {
	sep := sepsOr(t.Separators, DefaultX12)
	sep.Release, sep.Decimal, sep.UNA = 0, 0, false
	ix := t.Interchange
	hdr := ix.Segment.clone()
	version := t.Syntax.Version
	if hdr == nil {
		if version == "" {
			version = "00401"
		}
		hdr = &Segment{Tag: "ISA", Elements: []Element{elem("00"), elem(""), elem("00"), elem(""), elem("ZZ"), elem(""), elem("ZZ"), elem(""),
			elem(""), elem(""), elem("U"), elem(version), elem(""), elem("0"), elem("P"), elem("")}}
	}
	hdr.Tag = "ISA"
	if len(hdr.Elements) != 16 {
		return "", nil, renderErr("ISA needs 16 elements, the tree has %d", len(hdr.Elements))
	}
	if version != "" {
		hdr.setComp(12, 1, version)
	}
	version = hdr.comp(12, 1)
	if version < "00402" {
		sep.Repetition = 0
	} else if sep.Repetition == 0 {
		sep.Repetition = '^'
	}
	if err := checkSeparators(sep); err != nil {
		return "", nil, renderErr("%v", err)
	}
	set := func(e int, v string) {
		if v != "" {
			hdr.setComp(e, 1, v)
		}
	}
	set(5, ix.SenderQualifier)
	set(6, ix.Sender)
	set(7, ix.ReceiverQualifier)
	set(8, ix.Receiver)
	date, clock := ix.Date, ix.Time
	if date == "" && strings.TrimSpace(hdr.comp(9, 1)) == "" {
		date = now.Format("060102")
	}
	if clock == "" && strings.TrimSpace(hdr.comp(10, 1)) == "" {
		clock = now.Format("1504")
	}
	set(9, date)
	set(10, clock)
	set(13, ix.Control)
	if ix.Test != nil && *ix.Test != (hdr.comp(15, 1) == "T") {
		hdr.setComp(15, 1, map[bool]string{true: "T", false: "P"}[*ix.Test])
	}
	if sep.Repetition != 0 {
		hdr.setComp(11, 1, string(sep.Repetition))
	} else if hdr.comp(11, 1) == "" {
		hdr.setComp(11, 1, "U")
	}
	hdr.setComp(16, 1, string(sep.Component))
	if strings.TrimSpace(hdr.comp(6, 1)) == "" || strings.TrimSpace(hdr.comp(8, 1)) == "" {
		return "", nil, renderErr("the interchange needs a sender and a receiver")
	}
	if strings.TrimSpace(hdr.comp(13, 1)) == "" {
		return "", nil, renderErr("the interchange needs a control number (interchange.control)")
	}
	cs := x12Charset
	w := &writer{sep: sep, std: X12, cs: cs}
	w.b.WriteString("ISA")
	for i := 0; i < 16; i++ {
		if len(hdr.Elements[i]) != 1 || len(hdr.Elements[i][0]) != 1 {
			return "", nil, renderErr("ISA%02d must be one value", i+1)
		}
		v := hdr.Elements[i][0][0]
		if i == 12 {
			if _, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64); err != nil {
				return "", nil, renderErr("ISA13 must be digits")
			}
		}
		v = pad(v, isaWidths[i], i == 12)
		if len(v) != isaWidths[i] {
			return "", nil, renderErr("ISA%02d is %d characters wide, the value has %d", i+1, isaWidths[i], len(v))
		}
		if err := cs.check(v); err != nil {
			return "", nil, renderErr("ISA%02d: %v", i+1, err)
		}
		if i < 10 || i > 10 && i < 15 {
			for k := 0; k < len(v); k++ {
				if c := v[k]; c == sep.Element || c == sep.Segment || c == sep.Component || sep.Repetition != 0 && c == sep.Repetition {
					return "", nil, renderErr("ISA%02d holds a separator", i+1)
				}
			}
		}
		w.b.WriteByte(sep.Element)
		w.b.WriteString(v)
	}
	w.b.WriteByte(sep.Segment)
	w.b.WriteString(sep.Suffix)
	control := hdr.comp(13, 1)
	byGroup, err := groupsOf(t)
	if err != nil {
		return "", nil, err
	}
	groups := t.Groups
	if len(groups) == 0 {
		if len(t.Messages) == 0 {
			return "", nil, renderErr("an X12 interchange needs at least one transaction set")
		}
		fid := functionalIDs[t.Messages[0].Type]
		if fid == "" {
			return "", nil, renderErr("no functional group id is known for transaction set %q: give the group", t.Messages[0].Type)
		}
		gv := version + "0"
		groups = []Group{{Type: fid, Sender: strings.TrimSpace(hdr.comp(6, 1)), Receiver: strings.TrimSpace(hdr.comp(8, 1)), Version: gv}}
		byGroup[0] = byGroup[-1]
		delete(byGroup, -1)
	} else if len(byGroup[-1]) > 0 {
		return "", nil, renderErr("every X12 transaction set belongs to a group")
	}
	for gi := range groups {
		g := &groups[gi]
		gh := g.Segment.clone()
		if gh == nil {
			gh = &Segment{Tag: "GS"}
		}
		gh.Tag = "GS"
		gset := func(e int, v string) {
			if v != "" {
				gh.setComp(e, 1, v)
			}
		}
		gset(1, g.Type)
		gset(2, g.Sender)
		gset(3, g.Receiver)
		d, c := g.Date, g.Time
		if d == "" && gh.comp(4, 1) == "" {
			d = now.Format("20060102")
		}
		if c == "" && gh.comp(5, 1) == "" {
			c = now.Format("1504")
		}
		gset(4, d)
		gset(5, c)
		ctl := g.Control
		if ctl == "" && gh.comp(6, 1) == "" {
			ctl = strconv.Itoa(gi + 1)
		}
		gset(6, ctl)
		if g.Segment == nil {
			gh.setComp(7, 1, "X") // responsible agency: X12
		}
		gset(8, g.Version)
		if gh.comp(1, 1) == "" || gh.comp(8, 1) == "" {
			return "", nil, renderErr("group %d needs a functional id and a version", gi+1)
		}
		if err := w.segment(gh); err != nil {
			return "", nil, err
		}
		for mi, m := range byGroup[gi] {
			h := m.Segment.clone()
			if h == nil {
				h = &Segment{Tag: "ST"}
			}
			h.Tag = "ST"
			if m.Type != "" {
				h.setComp(1, 1, m.Type)
			}
			ref := m.Ref
			if ref == "" && h.comp(2, 1) == "" {
				ref = fmt.Sprintf("%04d", mi+1)
			}
			if ref != "" {
				h.setComp(2, 1, ref)
			}
			if m.Version != "" {
				h.setComp(3, 1, m.Version)
			}
			if h.comp(1, 1) == "" {
				return "", nil, renderErr("transaction set %d of group %d needs a type", mi+1, gi+1)
			}
			if err := w.segment(h); err != nil {
				return "", nil, err
			}
			if err := w.body(m); err != nil {
				return "", nil, err
			}
			if err := w.segment(&Segment{Tag: "SE", Elements: []Element{elem(strconv.Itoa(len(m.Segments) + 2)), elem(h.comp(2, 1))}}); err != nil {
				return "", nil, err
			}
		}
		if err := w.segment(&Segment{Tag: "GE", Elements: []Element{elem(strconv.Itoa(len(byGroup[gi]))), elem(gh.comp(6, 1))}}); err != nil {
			return "", nil, err
		}
	}
	if err := w.segment(&Segment{Tag: "IEA", Elements: []Element{elem(strconv.Itoa(len(groups))), elem(pad(control, 9, true))}}); err != nil {
		return "", nil, err
	}
	return w.b.String(), cs, nil
}
