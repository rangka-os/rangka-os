package edi

import (
	"fmt"
	"strings"
)

// lexer cuts an interchange into segments with the separators known. Values keep their raw bytes (release
// characters removed); conversion to UTF-8 happens once the character set is known.
type lexer struct {
	data   []byte
	pos    int
	sep    Separators
	std    string
	lim    Limits
	n      int  // segments read
	suffix bool // the first suffix was recorded
	elems  int  // elements read in the interchange
	values int  // values (components) read in the interchange
}

// rawSeg is a lexed segment and where it started.
type rawSeg struct {
	Segment
	n, off int
}

func (l *lexer) fail(code string, n, off int, tag, format string, a ...any) error {
	return &Error{Code: code, Seg: n, Tag: tag, Offset: off, Msg: fmt.Sprintf(format, a...)}
}

// skipSpace skips the line break after a terminator, recording the first one as the suffix.
func (l *lexer) skipSpace() {
	start := l.pos
	for l.pos < len(l.data) && (l.data[l.pos] == '\r' || l.data[l.pos] == '\n') {
		l.pos++
	}
	if !l.suffix && l.n > 0 {
		// the suffix is one line break; a run of blank lines reads, and renders as a single line break
		switch run := string(l.data[start:l.pos]); {
		case run == "" || run == "\n" || run == "\r\n" || run == "\r":
			l.sep.Suffix = run
		case strings.Contains(run, "\r\n"):
			l.sep.Suffix = "\r\n"
		case strings.Contains(run, "\n"):
			l.sep.Suffix = "\n"
		default:
			l.sep.Suffix = "\r"
		}
		l.suffix = true
	}
}

// next returns the next segment, or nil at the end of the input.
func (l *lexer) next() (*rawSeg, error) {
	l.skipSpace()
	if l.pos >= len(l.data) {
		return nil, nil
	}
	l.n++
	n, off := l.n, l.pos
	if l.n > l.lim.MaxSegments {
		return nil, l.fail(CodeLimit, n, off, "", "more than %d segments", l.lim.MaxSegments)
	}
	s := &rawSeg{n: n, off: off}
	// the tag runs to the first element separator or the terminator
	i := l.pos
	for i < len(l.data) && l.data[i] != l.sep.Element && l.data[i] != l.sep.Segment {
		if i-l.pos > 3 {
			break
		}
		i++
	}
	s.Tag = string(l.data[l.pos:i])
	if !validTag(l.std, s.Tag) {
		if i == l.pos && i < len(l.data) && l.data[i] == l.sep.Segment {
			return nil, l.fail(CodeSyntax, n, off, "", "empty segment")
		}
		return nil, l.fail(CodeSyntax, n, off, "", "not a segment tag")
	}
	if i >= len(l.data) {
		return nil, l.fail(CodeSyntax, n, off, s.Tag, "segment has no terminator")
	}
	l.pos = i
	if l.data[l.pos] == l.sep.Segment {
		l.pos++
		return s, nil
	}
	var (
		el   Element
		comp []string
		buf  []byte
	)
	segValues := 0
	endComp := func() error {
		// every limit is checked before the value is kept
		if len(comp) >= l.lim.MaxComponents {
			return l.fail(CodeLimit, n, off, s.Tag, "more than %d components in element %d", l.lim.MaxComponents, len(s.Elements)+1)
		}
		if segValues++; segValues > l.lim.MaxSegmentValues {
			return l.fail(CodeLimit, n, off, s.Tag, "more than %d values in one segment", l.lim.MaxSegmentValues)
		}
		if l.values++; l.values > l.lim.MaxTotalValues {
			return l.fail(CodeLimit, n, off, s.Tag, "more than %d values in the interchange", l.lim.MaxTotalValues)
		}
		comp = append(comp, string(buf))
		buf = buf[:0]
		return nil
	}
	endRep := func() error {
		if err := endComp(); err != nil {
			return err
		}
		if len(el) >= l.lim.MaxRepeats {
			return l.fail(CodeLimit, n, off, s.Tag, "more than %d repetitions in element %d", l.lim.MaxRepeats, len(s.Elements)+1)
		}
		el = append(el, comp)
		comp = nil
		return nil
	}
	endElem := func() error {
		if err := endRep(); err != nil {
			return err
		}
		if len(s.Elements) >= l.lim.MaxElements {
			return l.fail(CodeLimit, n, off, s.Tag, "more than %d elements", l.lim.MaxElements)
		}
		if l.elems++; l.elems > l.lim.MaxTotalElements {
			return l.fail(CodeLimit, n, off, s.Tag, "more than %d elements in the interchange", l.lim.MaxTotalElements)
		}
		s.Elements = append(s.Elements, el)
		el = nil
		return nil
	}
	l.pos++ // the element separator after the tag
	for {
		if l.pos >= len(l.data) {
			return nil, l.fail(CodeSyntax, n, off, s.Tag, "segment has no terminator")
		}
		if l.pos-off > l.lim.MaxSegmentBytes {
			return nil, l.fail(CodeLimit, n, off, s.Tag, "segment longer than %d bytes", l.lim.MaxSegmentBytes)
		}
		b := l.data[l.pos]
		l.pos++
		var err error
		switch {
		case l.sep.Release != 0 && b == l.sep.Release:
			if l.pos >= len(l.data) {
				return nil, l.fail(CodeSyntax, n, off, s.Tag, "release character at the end of the input")
			}
			r := l.data[l.pos]
			if r < 0x20 || r == 0x7f {
				return nil, l.fail(CodeCharset, n, off, s.Tag, "control character 0x%02x after the release character", r)
			}
			buf = append(buf, r)
			l.pos++
		case b == l.sep.Segment:
			if err := endElem(); err != nil {
				return nil, err
			}
			return s, nil
		case b == l.sep.Element:
			err = endElem()
		case b == l.sep.Component:
			err = endComp()
		case l.sep.Repetition != 0 && b == l.sep.Repetition:
			err = endRep()
		case b < 0x20 || b == 0x7f:
			return nil, l.fail(CodeCharset, n, off, s.Tag, "control character 0x%02x in element %d", b, len(s.Elements)+1)
		default:
			buf = append(buf, b)
		}
		if err != nil {
			return nil, err
		}
	}
}

// convert decodes every value of s with cs (bytes), or only checks it (text that is already UTF-8).
func convert(s *rawSeg, cs *charset, text bool) error {
	for i, el := range s.Elements {
		for _, rep := range el {
			for k, v := range rep {
				d, err := v, error(nil)
				if text {
					err = cs.check(v)
				} else {
					d, err = cs.decode(v)
				}
				if err != nil {
					return &Error{Code: CodeCharset, Seg: s.n, Tag: s.Tag, Offset: s.off, Msg: fmt.Sprintf("element %d: %v", i+1, err)}
				}
				rep[k] = d
			}
		}
	}
	return nil
}
