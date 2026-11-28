package edi

import "strconv"

// Ack builds the positive acknowledgement of a parsed interchange (contract 0095 §4): CONTRL for EDIFACT (UCI
// action 7, one UCM per message) and 997 for X12 (AK1, AK2/AK5 A per transaction set, AK9 A). Sender and
// receiver are swapped; control is the acknowledgement's own interchange control reference. Dates and times are
// left empty for Render to fill.
func Ack(t *Tree, control string) (*Tree, error) {
	if control == "" {
		return nil, renderErr("an acknowledgement needs its own interchange control reference")
	}
	ix := t.Interchange
	out := &Tree{Standard: t.Standard, Syntax: t.Syntax, Separators: t.Separators,
		Interchange: Interchange{Sender: ix.Receiver, SenderQualifier: ix.ReceiverQualifier, Receiver: ix.Sender,
			ReceiverQualifier: ix.SenderQualifier, Control: control, Test: ix.Test}}
	switch t.Standard {
	case EDIFACT:
		out.Separators.UNA = t.Separators.UNA
		uci := Segment{Tag: "UCI", Elements: []Element{elem(ix.Control), elem(ix.Sender, ix.SenderQualifier), elem(ix.Receiver, ix.ReceiverQualifier), elem("7")}}
		trimComps(&uci)
		body := []Segment{uci}
		for _, m := range t.Messages {
			s009 := []string{m.Type}
			if m.Segment != nil && len(m.Segment.Elements) > 1 && len(m.Segment.Elements[1]) > 0 {
				s009 = append([]string(nil), m.Segment.Elements[1][0]...)
			}
			body = append(body, Segment{Tag: "UCM", Elements: []Element{elem(m.Ref), Element{s009}, elem("7")}})
		}
		out.Messages = []Message{{Group: -1, Type: "CONTRL", Version: "D:3:UN", Ref: "1", Segments: body}}
	case X12:
		version := "004010"
		for gi, g := range t.Groups {
			var body []Segment
			ak1 := Segment{Tag: "AK1", Elements: []Element{elem(g.Type), elem(g.Control)}}
			if g.Version >= "005010" {
				ak1.Elements = append(ak1.Elements, elem(g.Version))
			}
			body = append(body, ak1)
			n := 0
			for _, m := range t.Messages {
				if m.Group != gi {
					continue
				}
				n++
				body = append(body, Segment{Tag: "AK2", Elements: []Element{elem(m.Type), elem(m.Ref)}}, Segment{Tag: "AK5", Elements: []Element{elem("A")}})
			}
			c := strconv.Itoa(n)
			body = append(body, Segment{Tag: "AK9", Elements: []Element{elem("A"), elem(c), elem(c), elem(c)}})
			if g.Version != "" {
				version = g.Version
			}
			out.Groups = append(out.Groups, Group{Type: "FA", Sender: g.Receiver, Receiver: g.Sender, Control: strconv.Itoa(gi + 1), Version: version})
			out.Messages = append(out.Messages, Message{Group: gi, Type: "997", Ref: "0001", Segments: body})
		}
		out.Syntax = Syntax{Version: t.Syntax.Version}
	default:
		return nil, renderErr("standard must be edifact or x12")
	}
	return out, nil
}

// trimComps drops empty trailing components (a qualifier the original did not send).
func trimComps(s *Segment) {
	for i, el := range s.Elements {
		for j, rep := range el {
			for len(rep) > 1 && rep[len(rep)-1] == "" {
				rep = rep[:len(rep)-1]
			}
			s.Elements[i][j] = rep
		}
	}
}
