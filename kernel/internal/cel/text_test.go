package cel

import (
	"fmt"
	"strings"
	"testing"
)

// Contract 0087 §1: hash, base64, URL and text functions for connectors and flows.
func TestConnectorTextFunctions(t *testing.T) {
	e := env(map[string]any{"email": "  Budi@Example.COM ", "none": nil, "empty": "",
		"link": "https://graph.microsoft.com/v1.0/me/calendarView/delta?$deltatoken=R0usmc%3D%3D&x=1",
		"wa":   "Halo, apa kabar? ok", "uni": "café ☕ ok"})
	cases := []struct {
		src  string
		want any
	}{
		// published vectors: SHA-256/SHA-1/MD5 of "abc" (FIPS 180, RFC 1321), Meta's normalised email
		{"sha256('abc')", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{"sha256('abc', 'base64')", "ungWv48Bz+pBQUDeXa4iI7ADYaOWF3qctBD/YfIAFa0="},
		{"sha256('abc', 'hex')", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{"sha1('abc')", "a9993e364706816aba3e25717850c26c9cd0d89d"},
		{"md5('abc')", "900150983cd24fb0d6963f7d28e17f72"},
		{"sha512('abc')", "ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f"},
		{"sha256(email.trim().lowerAscii())", "0b56f1259b38a335ddd59dde3b9e33ce84db52ca53b050c4d28e1fd0bb2b1525"},
		{"md5(email.trim().lowerAscii())", "63c7a0cf69f5169b08cbfebc1dc4a2f0"},
		{"sha256(none)", nil},
		{"sha256(empty)", nil},
		{"md5(empty)", nil},
		{"base64_encode('Rangka:rahasia')", "UmFuZ2thOnJhaGFzaWE="},
		{"base64_encode(none)", nil},
		{"base64_encode('')", ""},
		{"base64url_encode('??>')", "Pz8-"},
		{"base64url_encode('a')", "YQ"},
		{"base64_decode('UmFuZ2thOnJhaGFzaWE=')", "Rangka:rahasia"},
		{"base64_decode('UmFuZ2thOnJhaGFzaWE')", "Rangka:rahasia"},
		{"base64_decode('aGk=')", "hi"},
		{"base64_decode('Pz8_')", "???"},
		{"base64_decode('aGk')", "hi"},
		{"url_query('https://x/y?a=1;b=2&c=3', 'c')", "3"},
		{"url_query('?bad=%zz&ok=1', 'ok')", "1"},
		{"base64_decode('Pz8-')", "??>"},
		{"base64_decode(base64url_encode(uni))", "café ☕ ok"},
		{"base64_decode(none)", nil},
		{"url_encode('a b&c=d/é')", "a+b%26c%3Dd%2F%C3%A9"},
		{"url_decode('a+b%26c%3Dd%2F%C3%A9')", "a b&c=d/é"},
		{"url_encode(none)", nil},
		{"url_query(link, '$deltatoken')", "R0usmc=="},
		{"url_query(link, 'x')", "1"},
		{"url_query(link, 'nope')", nil},
		{"url_query('?a=1&a=2', 'a')", "1"},
		{"url_query(none, 'a')", nil},
		{"wa.split(', ')", []any{"Halo", "apa kabar? ok"}},
		{"wa.split(' ', 2)", []any{"Halo,", "apa kabar? ok"}},
		{"wa.split(' ', 0)", []any{}},
		{"wa.split(' ', -1)", []any{"Halo,", "apa", "kabar?", "ok"}},
		{"'abc'.split('')", []any{"a", "b", "c"}},
		{"'a,b'.split(',')[1]", "b"},
		{"size('x'.split(','))", int64(1)},
		{"uni.substring(5)", "☕ ok"},
		{"uni.substring(0, 4)", "café"},
		{"uni.substring(3, 3)", ""},
		{"uni.indexOf('☕')", int64(5)},
		{"uni.indexOf('zz')", int64(-1)},
		{"'a-b-c'.lastIndexOf('-')", int64(3)},
		{"'a-b-c'.lastIndexOf('x')", int64(-1)},
		{"'AWB123456789'.substring(size('AWB123456789') - 6)", "456789"},
	}
	for _, c := range cases {
		got, err := Eval(c.src, e)
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		if fmt.Sprintf("%#v", Unwrap(got)) != fmt.Sprintf("%#v", c.want) {
			t.Errorf("%s = %#v, want %#v", c.src, Unwrap(got), c.want)
		}
	}
	big := strings.Repeat("a", 1<<20+1)
	be := env(map[string]any{"big": big, "many": strings.Repeat(",", 10000)})
	for _, bad := range []string{
		"sha256(1)", "sha256('a', 'base32')", "sha256()", "md5('a', 'base64', 1)",
		"base64_decode('!!')", "base64_decode('/w==')", // not base64; not UTF-8
		"url_decode('%zz')", "url_query('a', 1)", "url_query('?a=%zz', 'a')", "url_query('https://x/y?a=1;b=2&c=3', 'a')",
		"base64_decode('aGl=')", "base64_decode('aGk=\\n')", "base64_decode('aG\\nk=')", "base64_decode('P+8_')", "base64_decode('aGk===')",
		"'abc'.substring(-1)", "'abc'.substring(4)", "'abc'.substring(2, 1)", "'abc'.substring(1, 4)",
		"'abc'.split(1)", "'abc'.indexOf(1)", "'abc'.split(',', 'x')",
	} {
		if v, err := Eval(bad, e); err == nil {
			t.Errorf("%s: no error (got %#v)", bad, v)
		}
	}
	for _, bad := range []string{"sha256(big)", "base64_encode(big)", "url_encode(big)", "big.split(',')", "many.split(',')", "big.indexOf('b')"} {
		if _, err := Eval(bad, be); err == nil {
			t.Errorf("%s: no error over the bound", bad)
		}
	}
}
