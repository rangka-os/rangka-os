package connectors

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Contract 0093 §2: XML into values.
func TestParseXMLMapping(t *testing.T) {
	doc := `<?xml version="1.0" encoding="utf-8"?>
<EnumerationResults xmlns="http://example.test/ns" ContainerName="docs">
  <Blobs>
    <Blob><Name>a.pdf</Name><Properties><Content-Length>1024</Content-Length></Properties></Blob>
  </Blobs>
  <NextMarker/>
</EnumerationResults>`
	got, err := parseXML([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"EnumerationResults": map[string]any{
		"@ContainerName": "docs",
		"Blobs":          map[string]any{"Blob": map[string]any{"Name": "a.pdf", "Properties": map[string]any{"Content-Length": "1024"}}},
		"NextMarker":     "",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	// lists: one Blob becomes a one-item list
	listed := applyLists(got, []string{"EnumerationResults.Blobs.Blob", "EnumerationResults.Missing"})
	blob := listed.(map[string]any)["EnumerationResults"].(map[string]any)["Blobs"].(map[string]any)["Blob"]
	if l, ok := blob.([]any); !ok || len(l) != 1 {
		t.Fatalf("lists: got %#v", blob)
	}
	if _, ok := listed.(map[string]any)["EnumerationResults"].(map[string]any)["Missing"]; ok {
		t.Fatal("an absent path must stay absent")
	}
}

func TestParseXMLRepeatsNamespacesTextNil(t *testing.T) {
	doc := `<r:Root xmlns:r="urn:r" xmlns:a="urn:a" xmlns:b="urn:b" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xml:lang="id">
 <a:Item id="1">one</a:Item><b:Item id="2"> two </b:Item>
 <Mixed kind="m">hello <b>bold</b> world</Mixed>
 <Gone xsi:nil="true"/>
 <Amp>A &amp; B &#65; <![CDATA[<raw>]]></Amp>
 <Space>   </Space>
</r:Root>`
	got, err := parseXML([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	root := got["Root"].(map[string]any)
	if root["@lang"] != "id" {
		t.Fatalf("xml:lang: %#v", root)
	}
	if _, ok := root["@r"]; ok {
		t.Fatal("xmlns declarations are not values")
	}
	items := root["Item"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["#text"] != "one" || items[1].(map[string]any)["#text"] != " two " || items[1].(map[string]any)["@id"] != "2" {
		t.Fatalf("items: %#v", items)
	}
	mixed := root["Mixed"].(map[string]any)
	if mixed["b"] != "bold" || mixed["#text"] != "hello  world" || mixed["@kind"] != "m" {
		t.Fatalf("mixed: %#v", mixed)
	}
	if v, ok := root["Gone"]; !ok || v != nil {
		t.Fatalf("xsi:nil: %#v", root["Gone"])
	}
	if root["Amp"] != "A & B A <raw>" {
		t.Fatalf("entities: %q", root["Amp"])
	}
	if root["Space"] != "" {
		t.Fatalf("whitespace only: %q", root["Space"])
	}
}

// XXE, billion laughs and other declarations are refused before anything is expanded or fetched.
func TestParseXMLRefusesDeclarationsAndLimits(t *testing.T) {
	laughs := `<?xml version="1.0"?><!DOCTYPE lolz [<!ENTITY lol "lol"><!ENTITY lol2 "&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;">
<!ENTITY lol3 "&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;">]><lolz>&lol3;</lolz>`
	xxe := `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><foo>&xxe;</foo>`
	cases := map[string]string{
		"billion laughs":   laughs,
		"xxe":              xxe,
		"doctype only":     `<!DOCTYPE html><html/>`,
		"undeclared ent":   `<a>&xxe;</a>`,
		"two roots":        `<a/><b/>`,
		"text outside":     `<a/>junk`,
		"unclosed":         `<a><b></b>`,
		"mismatch":         `<a></b>`,
		"empty":            ``,
		"utf16":            `<?xml version="1.0" encoding="UTF-16"?><a/>`,
		"deep":             strings.Repeat("<d>", xmlMaxDepth+1) + strings.Repeat("</d>", xmlMaxDepth+1),
		"many":             "<r>" + strings.Repeat("<i/>", xmlMaxNodes) + "</r>",
		"invalid utf8":     "<a>\xff</a>",
		"not xml":          `{"json": true}`,
		"html entity":      `<a>&nbsp;</a>`,
		"external dtd ref": `<?xml version="1.0"?><!DOCTYPE a SYSTEM "http://169.254.169.254/latest"><a/>`,
	}
	for name, doc := range cases {
		if _, err := parseXML([]byte(doc)); !errors.Is(err, ErrResponseXML) {
			t.Errorf("%s: want response_xml, got %v", name, err)
		}
	}
	// at the limits it still parses
	if _, err := parseXML([]byte(strings.Repeat("<d>", xmlMaxDepth) + strings.Repeat("</d>", xmlMaxDepth))); err != nil {
		t.Errorf("depth %d: %v", xmlMaxDepth, err)
	}
}

func TestParseXMLEncodings(t *testing.T) {
	got, err := parseXML([]byte("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><a>caf\xe9</a>"))
	if err != nil || got["a"] != "café" {
		t.Fatalf("latin-1: %#v %v", got, err)
	}
	got, err = parseXML([]byte(`<?xml version="1.0" encoding="US-ASCII"?><a>plain</a>`))
	if err != nil || got["a"] != "plain" {
		t.Fatalf("ascii: %#v %v", got, err)
	}
	if _, err := parseXML([]byte("<?xml version=\"1.0\" encoding=\"US-ASCII\"?><a>caf\xe9</a>")); err == nil {
		t.Fatal("a byte outside US-ASCII must be refused")
	}
}

func TestResponseSpec(t *testing.T) {
	for _, c := range []struct {
		a      map[string]any
		format string
		lists  int
	}{
		{map[string]any{}, "json", 0},
		{map[string]any{"response": "xml"}, "xml", 0},
		{map[string]any{"response": map[string]any{"format": "xml", "lists": []any{"a.b", "c"}}}, "xml", 2},
		{map[string]any{"request": map[string]any{"soap": map[string]any{"body": "<x/>"}}}, "soap", 0},
	} {
		f, l := responseSpec(c.a)
		if f != c.format || len(l) != c.lists {
			t.Errorf("%v: got %s %v", c.a, f, l)
		}
	}
}

// Review L2: one leading UTF-8 BOM is accepted, before the declaration or the root; a BOM elsewhere is not.
func TestParseXMLByteOrderMark(t *testing.T) {
	for _, doc := range []string{"\xEF\xBB\xBF<a>x</a>", "\xEF\xBB\xBF<?xml version=\"1.0\" encoding=\"utf-8\"?><a>x</a>"} {
		if got, err := parseXML([]byte(doc)); err != nil || got["a"] != "x" {
			t.Fatalf("%q: %v %v", doc, got, err)
		}
	}
	if _, err := parseXML([]byte("\xEF\xBB\xBF\xEF\xBB\xBF<a/>")); err == nil {
		t.Fatal("a second BOM is text outside the root")
	}
	if _, err := parseXML([]byte("\xEF\xBB\xBF<!DOCTYPE a [<!ENTITY x \"y\">]><a>&x;</a>")); !errors.Is(err, ErrResponseXML) {
		t.Fatalf("a BOM does not get a DOCTYPE through: %v", err)
	}
}
