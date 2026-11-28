package meta

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
)

// Contract 0087 §1: the validators know the new functions and methods, and the kernel evaluates each of them (the
// lists and cel eval.go stay in step).
func TestDialectKnowsContract0087(t *testing.T) {
	for _, f := range []string{"sha256", "sha512", "sha1", "md5", "base64_encode", "base64url_encode", "base64_decode", "url_encode", "url_decode", "url_query"} {
		if !funcSet[f] {
			t.Errorf("%s() is not in Functions", f)
		}
		src := f + "('a')"
		if f == "url_query" {
			src = "url_query('?a=1', 'a')"
		}
		if _, err := cel.Eval(src, &cel.Env{}); err != nil && strings.Contains(err.Error(), "unknown function") {
			t.Errorf("%s: %v", src, err)
		}
	}
	for _, m := range []string{"split", "substring", "indexOf", "lastIndexOf"} {
		if !methodSet[m] {
			t.Errorf(".%s() is not in Methods", m)
		}
		if _, err := cel.Eval("'abc'."+m+"('b')", &cel.Env{}); err != nil && strings.Contains(err.Error(), "no such method") {
			t.Errorf(".%s(): %v", m, err)
		}
	}
}
