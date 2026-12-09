package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// Contract 0125 §5: rangka translations missing lists the texts without English.
func TestTranslationsMissing(t *testing.T) {
	var buf bytes.Buffer
	cmdOut = &buf
	defer func() { cmdOut = nil }()
	args := []string{"missing", "--apps", "../../testdata/translations/apps", "--site", "../../testdata/translations/site"}
	if code := cmdTranslations(append(args, "--json")); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var rep struct {
		Count   int
		Missing []struct {
			Text  string
			Where []string
		}
	}
	if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Count == 0 || rep.Count != len(rep.Missing) {
		t.Fatalf("report %+v", rep)
	}
	for _, m := range rep.Missing {
		if m.Text == "Pelanggan" || len(m.Where) == 0 {
			t.Errorf("entry %+v", m)
		}
	}
	buf.Reset()
	if code := cmdTranslations(append(args, "--strict")); code != 1 || !strings.Contains(buf.String(), "text(s) without en") {
		t.Fatalf("strict: %d %s", code, buf.String())
	}
	if code := cmdTranslations([]string{"missing", "--language", "fr"}); code != 2 {
		t.Fatalf("fr: %d", code)
	}
	if code := cmdTranslations(nil); code != 2 {
		t.Fatalf("no subcommand: %d", code)
	}
}
