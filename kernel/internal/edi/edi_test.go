package edi

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

var clock = time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)

func sample(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustParse(t *testing.T, b []byte) *Tree {
	t.Helper()
	tr, err := Parse(b, DefaultLimits)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return tr
}

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Every published sample parses and renders back to the same bytes, also through the map form CEL sees.
func TestSamplesRoundTrip(t *testing.T) {
	for _, name := range []string{"wikipedia_paores.edi", "bol_orders.edi", "kion_orders_latin1.edi", "orderful_850.edi", "orderful_810.edi", "orderful_856.edi"} {
		t.Run(name, func(t *testing.T) {
			in := sample(t, name)
			tr := mustParse(t, in)
			out, err := Render(tr, clock)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if string(out) != string(in) {
				t.Fatalf("round trip differs:\n%s\n---\n%s", in, out)
			}
			back, err := FromMap(ToMap(tr))
			if err != nil {
				t.Fatalf("from map: %v", err)
			}
			out2, err := Render(back, clock)
			if err != nil || string(out2) != string(in) {
				t.Fatalf("map round trip: %v\n%s", err, out2)
			}
		})
	}
}

func TestEDIFACTTree(t *testing.T) {
	tr := mustParse(t, sample(t, "bol_orders.edi"))
	if tr.Standard != EDIFACT || tr.Syntax != (Syntax{"UNOC", "3"}) || !tr.Separators.UNA || tr.Separators.Suffix != "\n" {
		t.Fatalf("header: %+v %+v", tr.Syntax, tr.Separators)
	}
	ix := tr.Interchange
	if ix.Sender != "8712423020597" || ix.SenderQualifier != "14" || ix.Receiver != "8713386784113" || ix.Date != "160704" ||
		ix.Time != "0511" || ix.Control != "2050194" || *ix.Test {
		t.Fatalf("interchange: %+v", ix)
	}
	if len(tr.Messages) != 1 {
		t.Fatal(len(tr.Messages))
	}
	m := tr.Messages[0]
	if m.Type != "ORDERS" || m.Version != "D:96A:UN:EAN008" || m.Ref != "1" || len(m.Segments) != 18 || m.Group != -1 {
		t.Fatalf("message: %+v", m)
	}
	if m.Segments[0].Tag != "BGM" || m.Segments[0].comp(2, 1) != "2050194" {
		t.Fatalf("BGM: %+v", m.Segments[0])
	}
	nad := m.Segments[2]
	if nad.Tag != "NAD" || nad.comp(2, 1) != "8712423020597" || nad.comp(2, 3) != "9" || nad.comp(4, 1) != "BOL.COM BV" {
		t.Fatalf("NAD: %+v", nad)
	}
}

func TestLatin1Decoded(t *testing.T) {
	in := sample(t, "kion_orders_latin1.edi")
	tr := mustParse(t, in)
	var pia string
	for _, s := range tr.Messages[0].Segments {
		if s.Tag == "PIA" && strings.HasPrefix(s.comp(2, 1), "TC_396") {
			pia = s.comp(3, 1)
		}
	}
	if pia != "Heckverkleid.m.Rückl.H50-H80" {
		t.Fatalf("PIA not decoded from ISO 8859-1: %q", pia)
	}
	// the UTF-8 text of the same interchange parses with ParseText and renders as text
	txt := string(mustDecodeLatin1(in))
	tt, err := ParseText(txt, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderText(tt, clock)
	if err != nil || out != txt {
		t.Fatalf("text round trip: %v", err)
	}
	// a character outside UNOC is refused when rendering
	tt.Messages[0].Segments[0].Elements[0] = elem("€")
	if _, err := RenderText(tt, clock); code(err) != CodeRender {
		t.Fatalf("euro in UNOC: %v", err)
	}
}

func mustDecodeLatin1(b []byte) []byte {
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return []byte(string(r))
}

func TestX12Tree(t *testing.T) {
	tr := mustParse(t, sample(t, "orderful_850.edi"))
	if tr.Standard != X12 || tr.Syntax.Version != "00401" || tr.Separators.Element != '*' || tr.Separators.Component != '>' ||
		tr.Separators.Segment != '~' || tr.Separators.Repetition != 0 || tr.Separators.Suffix != "\n" {
		t.Fatalf("separators: %+v", tr.Separators)
	}
	ix := tr.Interchange
	if ix.Sender != "ODF_BUYER" || ix.Receiver != "ODF_SUPPLIER" || ix.SenderQualifier != "ZZ" || ix.Control != "001234321" || !*ix.Test {
		t.Fatalf("interchange: %+v", ix)
	}
	if len(tr.Groups) != 1 || tr.Groups[0].Type != "PO" || tr.Groups[0].Version != "004010" || tr.Groups[0].Control != "1234321" {
		t.Fatalf("group: %+v", tr.Groups)
	}
	m := tr.Messages[0]
	if m.Type != "850" || m.Ref != "0001" || m.Group != 0 || len(m.Segments) != 15 {
		t.Fatalf("message: %+v", m)
	}
	if m.Segments[0].Tag != "BEG" || m.Segments[0].comp(3, 1) != "PO123456789" || m.Segments[0].comp(4, 1) != "" {
		t.Fatalf("BEG: %+v", m.Segments[0])
	}
}

func TestX12RepetitionSeparator(t *testing.T) {
	tr := mustParse(t, sample(t, "orderful_856.edi"))
	if tr.Syntax.Version != "00501" || tr.Separators.Repetition != '^' {
		t.Fatalf("5010 repetition: %+v", tr.Separators)
	}
	// a repeated element round-trips and reads as {repeats}
	tr.Messages[0].Segments[0].Elements = append(tr.Messages[0].Segments[0].Elements, Element{{"A"}, {"B", "C"}})
	out, err := Render(tr, clock)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "*A^B>C~") {
		t.Fatalf("repetition not written: %s", out)
	}
	back := mustParse(t, out)
	got := ToMap(back)["messages"].([]any)[0].(map[string]any)["segments"].([]any)[0].(map[string]any)["elements"].([]any)
	want := map[string]any{"repeats": []any{"A", []any{"B", "C"}}}
	if !reflect.DeepEqual(got[len(got)-1], want) {
		t.Fatalf("repeats: %#v", got[len(got)-1])
	}
	v, _ := Value(ToMap(back)["messages"].([]any)[0].(map[string]any)["segments"].([]any)[0], int64(len(got)), int64(2), int64(2))
	if v != "C" {
		t.Fatalf("value of repetition 2 component 2: %v", v)
	}
}

// The samples as published carry errors a strict reader must refuse.
func TestPublishedDefectsRefused(t *testing.T) {
	_, err := Parse(sample(t, "orderful_850_published.edi"), DefaultLimits)
	if code(err) != CodeEnvelope || !strings.Contains(err.Error(), "GE control number") || !strings.Contains(err.Error(), "segment 20 (GE)") {
		t.Fatalf("850 GE02 != GS06: %v", err)
	}
	_, err = Parse(sample(t, "orderful_810_published.edi"), DefaultLimits)
	if code(err) != CodeCharset || !strings.Contains(err.Error(), "(ITD)") {
		t.Fatalf("810 ITD without terminator: %v", err)
	}
}

func TestReleaseCharacter(t *testing.T) {
	in := "UNA:+.? '\nUNB+UNOB:3+SENDER:ZZ+RECEIVER:ZZ+261128:0930+42'\nUNH+1+ORDERS:D:96A:UN'\nFTX+AAI+++It?'s 50% off?: a?+b??c'\nUNT+3+1'\nUNZ+1+42'\n"
	tr, err := ParseText(in, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.Messages[0].Segments[0].comp(4, 1); got != "It's 50% off: a+b?c" {
		t.Fatalf("released value: %q", got)
	}
	out, err := RenderText(tr, clock)
	if err != nil || out != in {
		t.Fatalf("release round trip: %v\n%s", err, out)
	}
	// ? escapes only the next character; a release at the end is refused
	_, err = ParseText("UNB+UNOB:3+S+R+261128:0930+1'UNH+1+X:D:96A:UN'FTX+A?", DefaultLimits)
	if code(err) != CodeSyntax || !strings.Contains(err.Error(), "release character at the end") {
		t.Fatalf("trailing release: %v", err)
	}
}

func TestCustomUNAAndDefaults(t *testing.T) {
	// non-default service characters: the renderer writes UNA and escapes with the declared release character
	tr := &Tree{Standard: EDIFACT, Separators: Separators{Component: '>', Element: '|', Decimal: ',', Release: '\\', Segment: '~', Suffix: "\n"},
		Interchange: Interchange{Sender: "A", Receiver: "B", Control: "7"},
		Messages:    []Message{{Group: -1, Type: "INVOIC", Version: "D:96A:UN", Segments: []Segment{{Tag: "FTX", Elements: []Element{elem("x|y~z>w\\")}}}}}}
	out, err := RenderText(tr, clock)
	if err != nil {
		t.Fatal(err)
	}
	want := "UNA>|,\\ ~\nUNB|UNOC>3|A|B|261128>0930|7~\nUNH|1|INVOIC>D>96A>UN~\nFTX|x\\|y\\~z\\>w\\\\~\nUNT|3|1~\nUNZ|1|7~\n"
	if out != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
	back, err := ParseText(out, DefaultLimits)
	if err != nil || back.Messages[0].Segments[0].comp(1, 1) != "x|y~z>w\\" {
		t.Fatalf("custom UNA reparse: %v", err)
	}
	// defaults without UNA
	tr.Separators = Separators{}
	out, _ = RenderText(tr, clock)
	if !strings.HasPrefix(out, "UNB+UNOC:3+A+B+261128:0930+7'UNH") {
		t.Fatalf("defaults: %s", out)
	}
}

func TestSyntaxVersion4DefaultRepetition(t *testing.T) {
	in := "UNB+UNOW:4+S+R+20261128:0930+9'UNH+1+ORDERS:D:01B:UN'RFF+ON:1*ON:2'UNT+3+1'UNZ+1+9'"
	tr, err := ParseText(in, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Separators.Repetition != '*' || len(tr.Messages[0].Segments[0].Elements[0]) != 2 {
		t.Fatalf("syntax 4 repetition: %+v", tr.Messages[0].Segments[0])
	}
	if out, err := RenderText(tr, clock); err != nil || out != in {
		t.Fatalf("v4 round trip: %v %s", err, out)
	}
}

func TestEnvelopeRefusals(t *testing.T) {
	base := "UNB+UNOA:3+S+R+261128:0930+5'UNH+1+ORDERS:D:96A:UN'BGM+220+PO1'UNT+3+1'UNZ+1+5'"
	cases := []struct{ name, in, code, msg string }{
		{"unt count", strings.Replace(base, "UNT+3", "UNT+4", 1), CodeEnvelope, "segment 4 (UNT)"},
		{"unt ref", strings.Replace(base, "UNT+3+1", "UNT+3+2", 1), CodeEnvelope, "UNT reference"},
		{"unz count", strings.Replace(base, "UNZ+1", "UNZ+2", 1), CodeEnvelope, "counts 2 messages"},
		{"unz control", strings.Replace(base, "UNZ+1+5", "UNZ+1+6", 1), CodeEnvelope, "UNZ reference"},
		{"no unz", strings.TrimSuffix(base, "UNZ+1+5'"), CodeEnvelope, "no UNZ"},
		{"trailing data", base + "XYZ'", CodeEnvelope, "data after UNZ"},
		{"second interchange", strings.Replace(base, "UNZ+1+5'", "UNB+UNOA:3+S+R+1:1+6'", 1), CodeEnvelope, "second interchange"},
		{"segment outside", strings.Replace(base, "UNH+1", "BGM+1'UNH+1", 1), CodeEnvelope, "outside a message"},
		{"no terminator", strings.TrimSuffix(base, "'"), CodeSyntax, "no terminator"},
		{"bad tag", strings.Replace(base, "BGM", "bgm", 1), CodeSyntax, "not a segment tag"},
		{"empty segment", strings.Replace(base, "BGM+220+PO1'", "'", 1), CodeSyntax, "empty segment"},
		{"lowercase in UNOA", strings.Replace(base, "PO1", "po1", 1), CodeCharset, "UNOA"},
		{"control char", strings.Replace(base, "PO1", "P\x01", 1), CodeCharset, "control character"},
		{"UNOX", strings.Replace(base, "UNOA", "UNOX", 1), CodeCharset, "UNOX"},
		{"not edi", "hello", CodeSyntax, "not an EDIFACT"},
		{"short UNA", "UNA:+", CodeSyntax, "six service"},
		{"bad UNA", "UNA:+.?  'UNB'", CodeSyntax, ""},
		{"duplicate seps", "UNA++.? 'UNB+UNOA'", CodeSyntax, "same character"},
		{"decimal mark", "UNA:+\xb0  'UNB+UNOA:0+0+0+0:0+1'UNH+1+0'A00'UNT+3+1'UNZ+1+1'", CodeSyntax, "decimal mark"},
		{"negative count", strings.Replace(base, "UNT+3", "UNT+-3", 1), CodeEnvelope, ""},
	}
	for _, c := range cases {
		_, err := ParseText(c.in, DefaultLimits)
		if code(err) != c.code || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: got %v, want %s %q", c.name, err, c.code, c.msg)
		}
	}
	if _, err := ParseText(base, DefaultLimits); err != nil {
		t.Fatalf("base: %v", err)
	}
}

func TestGroupsEDIFACT(t *testing.T) {
	in := "UNB+UNOA:3+S+R+261128:0930+5'UNG+ORDERS+S+R+261128:0930+G1+UN+D:96A'UNH+1+ORDERS:D:96A:UN'BGM+220'UNT+3+1'UNH+2+ORDERS:D:96A:UN'BGM+220'UNT+3+2'UNE+2+G1'UNZ+1+5'"
	tr, err := ParseText(in, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Groups) != 1 || tr.Groups[0].Control != "G1" || tr.Groups[0].Version != "D:96A" || tr.Messages[1].Group != 0 {
		t.Fatalf("groups: %+v", tr.Groups)
	}
	if out, err := RenderText(tr, clock); err != nil || out != in {
		t.Fatalf("group round trip: %v %s", err, out)
	}
	_, err = ParseText(strings.Replace(in, "UNE+2", "UNE+1", 1), DefaultLimits)
	if code(err) != CodeEnvelope {
		t.Fatalf("UNE count: %v", err)
	}
}

func TestX12Refusals(t *testing.T) {
	in := string(sample(t, "orderful_850.edi"))
	cases := []struct{ name, in, code, msg string }{
		{"se count", strings.Replace(in, "SE*17", "SE*16", 1), CodeEnvelope, "(SE)"},
		{"se control", strings.Replace(in, "SE*17*0001", "SE*17*0002", 1), CodeEnvelope, "SE control number"},
		{"ge count", strings.Replace(in, "GE*1*", "GE*2*", 1), CodeEnvelope, "transaction sets"},
		{"iea control", strings.Replace(in, "IEA*1*001234321", "IEA*1*001234322", 1), CodeEnvelope, "ISA13"},
		{"iea count", strings.Replace(in, "IEA*1*", "IEA*3*", 1), CodeEnvelope, "groups"},
		{"isa width", strings.Replace(in, "ODF_BUYER      *", "ODF_BUYER     *", 1), CodeSyntax, "ISA06 is not 15"},
		{"short isa", in[:50], CodeSyntax, "shorter than 106"},
		{"st outside gs", strings.Replace(in, "GS*PO*ODF_BUYER*ODF_SUPPLIER*20200828*0932*1234321*X*004010~\n", "", 1), CodeEnvelope, "outside a GS"},
		{"no iea", in[:strings.Index(in, "IEA")], CodeEnvelope, "no IEA"},
		{"invalid utf8", strings.Replace(in, "BUSH", "BU\xffH", 1), CodeCharset, "UTF-8"},
	}
	for _, c := range cases {
		_, err := ParseText(c.in, DefaultLimits)
		if code(err) != c.code || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: got %v, want %s %q", c.name, err, c.code, c.msg)
		}
	}
}

func TestX12RenderEscapesRefused(t *testing.T) {
	tr := mustParse(t, sample(t, "orderful_850.edi"))
	tr.Messages[0].Segments[1].Elements[1] = elem("A*B")
	if _, err := Render(tr, clock); code(err) != CodeRender || !strings.Contains(err.Error(), "cannot escape") {
		t.Fatalf("delimiter in X12 value: %v", err)
	}
	tr = mustParse(t, sample(t, "orderful_850.edi"))
	tr.Interchange.Sender = "A_SENDER_ID_LONGER_THAN_15"
	if _, err := Render(tr, clock); code(err) != CodeRender || !strings.Contains(err.Error(), "ISA06") {
		t.Fatalf("too long ISA06: %v", err)
	}
}

// A tree built from scratch (as a flow does) gets its envelope, counts, padded ISA and group from the renderer.
func TestRenderFromFields(t *testing.T) {
	tr := &Tree{Standard: X12, Interchange: Interchange{Sender: "RANGKA", Receiver: "PARTNER", Control: "17"},
		Messages: []Message{{Group: -1, Type: "810", Segments: []Segment{
			{Tag: "BIG", Elements: []Element{elem("20261128"), elem("INV-1"), elem(""), elem("PO-9")}},
			{Tag: "TDS", Elements: []Element{elem("455400")}},
		}}}}
	out, err := RenderText(tr, clock)
	if err != nil {
		t.Fatal(err)
	}
	want := "ISA*00*          *00*          *ZZ*RANGKA         *ZZ*PARTNER        *261128*0930*U*00401*000000017*0*P*>~" +
		"GS*IN*RANGKA*PARTNER*20261128*0930*1*X*004010~ST*810*0001~BIG*20261128*INV-1**PO-9~TDS*455400~SE*4*0001~GE*1*1~IEA*1*000000017~"
	if out != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
	if _, err := ParseText(out, DefaultLimits); err != nil {
		t.Fatalf("rendered X12 does not parse: %v", err)
	}
	// deterministic for one clock
	again, _ := RenderText(tr, clock)
	if again != out {
		t.Fatal("not deterministic")
	}
	// no control number is invented
	tr.Interchange.Control = ""
	if _, err := RenderText(tr, clock); code(err) != CodeRender || !strings.Contains(err.Error(), "control") {
		t.Fatalf("missing control: %v", err)
	}
	// an unknown transaction set without a group
	tr.Interchange.Control, tr.Messages[0].Type = "1", "123"
	if _, err := RenderText(tr, clock); code(err) != CodeRender || !strings.Contains(err.Error(), "functional group") {
		t.Fatalf("unknown functional id: %v", err)
	}
	// envelope segments are refused in a body
	tr.Messages[0].Type = "810"
	tr.Messages[0].Segments = append(tr.Messages[0].Segments, Segment{Tag: "SE", Elements: []Element{elem("1")}})
	if _, err := RenderText(tr, clock); code(err) != CodeRender || !strings.Contains(err.Error(), "envelope") {
		t.Fatalf("envelope segment in body: %v", err)
	}
}

func TestOverrideControlKeepsHeader(t *testing.T) {
	tr := mustParse(t, sample(t, "bol_orders.edi"))
	tr.Interchange.Control = "9999"
	tr.Messages[0].Ref = "77"
	out, err := Render(tr, clock)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "+160704:0511+9999+++++EANCOM'") || !strings.Contains(s, "UNH+77+ORDERS") || !strings.Contains(s, "UNT+20+77'") || !strings.HasSuffix(s, "UNZ+1+9999'\n") {
		t.Fatalf("override: %s", s)
	}
}

func TestAcknowledgements(t *testing.T) {
	tr := mustParse(t, sample(t, "bol_orders.edi"))
	ack, err := Ack(tr, "A1")
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderText(ack, clock)
	if err != nil {
		t.Fatal(err)
	}
	want := "UNA:+.? '\nUNB+UNOC:3+8713386784113:14+8712423020597:14+261128:0930+A1'\nUNH+1+CONTRL:D:3:UN'\n" +
		"UCI+2050194+8712423020597:14+8713386784113:14+7'\nUCM+1+ORDERS:D:96A:UN:EAN008+7'\nUNT+4+1'\nUNZ+1+A1'\n"
	if out != want {
		t.Fatalf("CONTRL:\n%s\nwant\n%s", out, want)
	}
	x := mustParse(t, sample(t, "orderful_856.edi"))
	ack, err = Ack(x, "5")
	if err != nil {
		t.Fatal(err)
	}
	out, err = RenderText(ack, clock)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "*ZZ*JAKUBTEST      *261128*") || !strings.Contains(out, "GS*FA*8559651887*JAKUBTEST*20261128*0930*1*X*005010~") ||
		!strings.Contains(out, "ST*997*0001~\nAK1*PR*21*005010~\nAK2*856*0001~\nAK5*A~\nAK9*A*1*1*1~\nSE*6*0001~") {
		t.Fatalf("997:\n%s", out)
	}
	if _, err := ParseText(out, DefaultLimits); err != nil {
		t.Fatalf("997 does not parse: %v", err)
	}
	if _, err := Ack(x, ""); code(err) != CodeRender {
		t.Fatalf("ack without control: %v", err)
	}
}

func TestLimits(t *testing.T) {
	lim := DefaultLimits
	lim.MaxSegments = 3
	if _, err := Parse(sample(t, "bol_orders.edi"), lim); code(err) != CodeLimit {
		t.Fatalf("segments: %v", err)
	}
	lim = DefaultLimits
	lim.MaxBytes = 100
	if _, err := Parse(sample(t, "bol_orders.edi"), lim); code(err) != CodeLimit {
		t.Fatalf("bytes: %v", err)
	}
	long := "UNB+UNOB:3+S+R+1:1+1'UNH+1+X:D:96A:UN'FTX" + strings.Repeat("+a", 1000) + "'UNT+3+1'UNZ+1+1'"
	if _, err := ParseText(long, DefaultLimits); code(err) != CodeLimit || !strings.Contains(err.Error(), "512 elements") {
		t.Fatalf("elements: %v", err)
	}
	comps := "UNB+UNOB:3+S+R+1:1+1'UNH+1+X:D:96A:UN'FTX+" + strings.Repeat("a:", 100) + "'UNT+3+1'UNZ+1+1'"
	if _, err := ParseText(comps, DefaultLimits); code(err) != CodeLimit {
		t.Fatalf("components: %v", err)
	}
	big := "UNB+UNOB:3+S+R+1:1+1'UNH+1+X:D:96A:UN'FTX+" + strings.Repeat("a", 70000) + "'UNT+3+1'UNZ+1+1'"
	if _, err := ParseText(big, DefaultLimits); code(err) != CodeLimit || !strings.Contains(err.Error(), "segment longer") {
		t.Fatalf("segment bytes: %v", err)
	}
}

func TestQueryHelpers(t *testing.T) {
	m := ToMap(mustParse(t, sample(t, "bol_orders.edi")))["messages"].([]any)[0]
	lins, _ := Segments(m, "LIN")
	if len(lins) != 2 {
		t.Fatal(len(lins))
	}
	if v, _ := Value(lins[1], int64(3), int64(1), int64(1)); v != "8710103647232" {
		t.Fatalf("LIN03: %v", v)
	}
	if v, _ := Value(lins[1], int64(2), int64(1), int64(1)); v != nil {
		t.Fatalf("empty element is null: %#v", v)
	}
	if v, _ := Value(lins[1], int64(9), int64(1), int64(1)); v != nil {
		t.Fatalf("absent element is null: %#v", v)
	}
	loops, _ := Loops(m, "LIN", nil)
	if len(loops) != 2 || len(loops[0].([]any)) != 4 || len(loops[1].([]any)) != 4 {
		t.Fatalf("loops: %v", loops)
	}
	pri, _ := Segments(loops[1], "PRI")
	if v, _ := Value(pri[0], int64(1), int64(2), int64(1)); v != "102.08" {
		t.Fatalf("PRI: %v", v)
	}
	if _, err := Value(lins[0], int64(0), int64(1), int64(1)); err == nil {
		t.Fatal("position 0 accepted")
	}
	x := ToMap(mustParse(t, sample(t, "orderful_850.edi")))["messages"].([]any)[0]
	po1, _ := Loops(x, "PO1", nil)
	if len(po1) != 2 || len(po1[1].([]any)) != 2 {
		t.Fatalf("PO1 loops: %v", po1)
	}
	if _, err := Segments(ToMap(mustParse(t, sample(t, "orderful_850.edi"))), "BEG"); err == nil {
		t.Fatal("the whole tree is not a message")
	}
}

// Review fix round 1, item 4: the reviewer's 8 MB of segments with 998 empty elements each is refused at the first
// segment, and segments under the per-segment cap stop at the interchange totals; neither allocates the tree.
func TestAllocationBounded(t *testing.T) {
	head := "ISA*00*          *00*          *ZZ*S              *ZZ*R              *261128*0930*U*00401*000000001*0*P*>~GS*PO*S*R*20261128*0930*1*X*004010~ST*850*0001~"
	build := func(elems int) []byte {
		seg := "REF" + strings.Repeat("*", elems) + "~"
		var b strings.Builder
		b.WriteString(head)
		for b.Len() < 8<<20-len(seg)-100 {
			b.WriteString(seg)
		}
		return []byte(b.String())
	}
	for _, c := range []struct {
		elems int
		msg   string
	}{{998, "more than 512 elements"}, {511, "elements in the interchange"}} {
		in := build(c.elems)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := Parse(in, DefaultLimits)
		runtime.ReadMemStats(&after)
		if code(err) != CodeLimit || !strings.Contains(err.Error(), c.msg) {
			t.Fatalf("%d elements: %v", c.elems, err)
		}
		if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
			t.Fatalf("%d elements: %d MB allocated before the refusal", c.elems, got>>20)
		}
	}
	// values are capped too: one segment of 2049 components
	many := "UNB+UNOB:3+S+R+1:1+1'UNH+1+X:D:96A:UN'FTX+" + strings.TrimSuffix(strings.Repeat(strings.Repeat("a:", 98)+"a+", 21), "+") + "'UNT+3+1'UNZ+1+1'"
	if _, err := ParseText(many, DefaultLimits); code(err) != CodeLimit || !strings.Contains(err.Error(), "values in one segment") {
		t.Fatalf("segment values: %v", err)
	}
}

// Review fix round 1, item 1: an escaped ':' inside a UNH S009 or UNG S008 component stays a character.
func TestEscapedColonInHeaderVersions(t *testing.T) {
	for _, in := range []string{
		"UNB+0:0+0+0+0:0+9'UNH+1+0:?:'A00'UNT+3+1'UNZ+1+9'", // the reviewer's fuzz input (syntax identifier 0 is now refused)
		"UNB+UNOB:3+S+R+1:1+9'UNH+1+ORDERS:D:96A?:X:UN'BGM+220'UNT+3+1'UNZ+1+9'",
		"UNB+UNOB:3+S+R+1:1+9'UNG+ORDERS+S+R+1:1+G1+UN+D?:1:96A'UNH+1+ORDERS:D:96A:UN'BGM+220'UNT+3+1'UNE+1+G1'UNZ+1+9'",
	} {
		tr, err := ParseText(in, DefaultLimits)
		if err != nil {
			if code(err) == CodeCharset {
				continue
			}
			t.Fatalf("%s: %v", in, err)
		}
		out, err := RenderText(tr, clock)
		if err != nil || out != in {
			t.Fatalf("round trip:\n%s\n%s %v", in, out, err)
		}
		back, err := FromMap(ToMap(tr))
		if err != nil {
			t.Fatal(err)
		}
		if out, err := RenderText(back, clock); err != nil || out != in {
			t.Fatalf("map round trip:\n%s\n%s %v", in, out, err)
		}
	}
	// a changed version is still written over the header
	tr, _ := ParseText("UNB+UNOB:3+S+R+1:1+9'UNH+1+ORDERS:D:96A?:X:UN'BGM+220'UNT+3+1'UNZ+1+9'", DefaultLimits)
	tr.Messages[0].Version = "D:01B:UN"
	if out, _ := RenderText(tr, clock); !strings.Contains(out, "UNH+1+ORDERS:D:01B:UN'") {
		t.Fatalf("version override: %s", out)
	}
}

// Review fix round 1, item 2: shapes that used to panic are render errors.
func TestRenderShapeErrors(t *testing.T) {
	for _, tree := range []map[string]any{
		{"standard": "edifact", "interchange": map[string]any{"sender": "S", "receiver": "R", "control": "1"},
			"messages": []any{map[string]any{"ref": "1", "version": "D:96A", "segments": []any{}}}},
		{"standard": "edifact", "interchange": map[string]any{"sender": "S", "receiver": "R", "control": "1"},
			"groups":   []any{map[string]any{"version": "D:96A"}},
			"messages": []any{map[string]any{"group": int64(0), "type": "ORDERS", "version": "D:96A:UN"}}},
		{"standard": "x12", "interchange": map[string]any{"sender": "S", "receiver": "R", "control": "1"},
			"messages": []any{map[string]any{"version": "005010X222"}}},
	} {
		tr, err := FromMap(tree)
		if err != nil {
			continue
		}
		if _, err := RenderText(tr, clock); err == nil && tree["groups"] == nil {
			t.Fatalf("rendered %v", tree)
		}
	}
	tr, _ := FromMap(map[string]any{"standard": "edifact", "interchange": map[string]any{"sender": "S", "receiver": "R", "control": "1"},
		"messages": []any{map[string]any{"ref": "1", "version": "D:96A", "segments": []any{}}}})
	if _, err := RenderText(tr, clock); code(err) != CodeRender || !strings.Contains(err.Error(), "needs a type") {
		t.Fatalf("version without type: %v", err)
	}
}

// Review fix round 1, minors.
func TestReviewMinors(t *testing.T) {
	// FromMap refuses what Parse would refuse for size
	big := make([]any, 513)
	for i := range big {
		big[i] = "x"
	}
	_, err := FromMap(map[string]any{"standard": "edifact", "messages": []any{map[string]any{"type": "X", "segments": []any{map[string]any{"tag": "FTX", "elements": big}}}}})
	if code(err) != CodeLimit {
		t.Fatalf("FromMap elements: %v", err)
	}
	msgs := make([]any, 10001)
	for i := range msgs {
		msgs[i] = map[string]any{"type": "X"}
	}
	if _, err := FromMap(map[string]any{"standard": "edifact", "messages": msgs}); code(err) != CodeLimit {
		t.Fatalf("FromMap messages: %v", err)
	}
	// the ISA width error names the element that is too short
	in := string(sample(t, "orderful_850.edi"))
	_, err = ParseText(strings.Replace(in, "ISA*00*          *", "ISA*00*         *", 1), DefaultLimits)
	if err == nil || !strings.Contains(err.Error(), "ISA02 is not 10 characters wide") {
		t.Fatalf("ISA width message: %v", err)
	}
	// UNOB is level B: letters of both cases, no @ or #
	if _, err := ParseText("UNB+UNOB:3+S+R+1:1+1'UNH+1+X:D:96A:UN'FTX+abc'UNT+3+1'UNZ+1+1'", DefaultLimits); err != nil {
		t.Fatalf("UNOB lower case: %v", err)
	}
	if _, err := ParseText("UNB+UNOB:3+S+R+1:1+1'UNH+1+X:D:96A:UN'FTX+a@b'UNT+3+1'UNZ+1+1'", DefaultLimits); code(err) != CodeCharset {
		t.Fatalf("UNOB @: %v", err)
	}
	// an unknown syntax identifier is refused, not read as UTF-8
	if _, err := ParseText("UNB+UNOZ:3+S+R+1:1+1'UNH+1+X:D:96A:UN'UNT+2+1'UNZ+1+1'", DefaultLimits); code(err) != CodeCharset || strings.Contains(err.Error(), "UNOZ") {
		t.Fatalf("UNOZ: %v", err)
	}
}

// Fuzz finding: blank lines between segments read, and the suffix stays one line break.
func TestBlankLinesBetweenSegments(t *testing.T) {
	tr, err := ParseText("UNB+UNOB:3+S+R+1:1+1'\n\n\nUNH+1+X:D:96A:UN'\r\n\r\nUNT+2+1'UNZ+1+1'", DefaultLimits)
	if err != nil || tr.Separators.Suffix != "\n" {
		t.Fatalf("%v %q", err, tr.Separators.Suffix)
	}
	if _, err := FromMap(ToMap(tr)); err != nil {
		t.Fatal(err)
	}
}

// Fuzz finding: an X12 interchange without groups (IEA*0) parses, so it renders.
func TestX12EmptyInterchange(t *testing.T) {
	in := "ISA*00*          *00*          *ZZ*S              *ZZ*R              *261128*0930*U*00401*000000001*0*P*>~IEA*0*000000001~"
	tr, err := ParseText(in, DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := RenderText(tr, clock); err != nil || out != in {
		t.Fatalf("%v %s", err, out)
	}
}
