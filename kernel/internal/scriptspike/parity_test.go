package scriptspike

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The 0108 §9 parity corpus. The same JSON file drives the browser Worker
// (web/spike/test_scripts_spike.py), which writes its outputs in the same shape;
// the two output files must match field for field, result text byte for byte.

type corpus struct {
	NowMs    int64 `json:"nowMs"`
	Fixtures struct {
		Get  map[string]json.RawMessage   `json:"get"`
		Find map[string][]json.RawMessage `json:"find"`
	} `json:"fixtures"`
	Cases []struct {
		ID  string          `json:"id"`
		Fn  string          `json:"fn"`
		Src string          `json:"src"`
		Doc json.RawMessage `json:"doc"`
	} `json:"cases"`
}

type caseOut struct {
	ID     string   `json:"id"`
	OK     bool     `json:"ok"`
	Result *string  `json:"result"`
	Logs   []string `json:"logs"`
	Error  *struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
		Line    int    `json:"line"`
	} `json:"error"`
}

func TestParityCorpus(t *testing.T) {
	raw, err := os.ReadFile("testdata/validate_corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var c corpus
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Cases) < 20 {
		t.Fatalf("corpus has %d cases, want at least 20", len(c.Cases))
	}
	r := rt(t)
	outs := []caseOut{}
	for _, tc := range c.Cases {
		var logs []string
		h := Host{
			Now: time.UnixMilli(c.NowMs),
			Log: func(s string) { logs = append(logs, s) },
		}
		// Fixtures stay raw JSON so key order matches the browser side.
		hh := rawHost{h: h, c: &c}
		res, err := r.CallRaw(context.Background(), tc.Src, tc.Fn, tc.Doc, hh.host(), defaultLimits)
		o := caseOut{ID: tc.ID, Logs: logs}
		if o.Logs == nil {
			o.Logs = []string{}
		}
		if err != nil {
			o.Error = &struct {
				Kind    string `json:"kind"`
				Message string `json:"message"`
				Line    int    `json:"line"`
			}{Kind: "other", Message: err.Error()}
			var se *ScriptError
			switch {
			case errors.As(err, &se):
				o.Error.Kind, o.Error.Message, o.Error.Line = "script", se.Message, se.Line
			case errors.Is(err, ErrCPULimit):
				o.Error.Kind, o.Error.Message = "limit", "cpu"
			case errors.Is(err, ErrMemoryLimit):
				o.Error.Kind, o.Error.Message = "limit", "memory"
			}
		} else {
			o.OK, o.Result = true, res
		}
		outs = append(outs, o)
		t.Logf("%-20s %s", tc.ID, summary(o))
	}
	b, _ := json.MarshalIndent(outs, "", " ")
	path := os.Getenv("PARITY_OUT")
	if path == "" {
		path = "testdata/out_go.json"
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	checkWants(t, outs)
}

func summary(o caseOut) string {
	if o.Error != nil {
		return fmt.Sprintf("ERR %s %q line=%d logs=%v", o.Error.Kind, o.Error.Message, o.Error.Line, o.Logs)
	}
	if o.Result == nil {
		return fmt.Sprintf("undefined logs=%v", o.Logs)
	}
	return fmt.Sprintf("%s logs=%v", *o.Result, o.Logs)
}

type rawHost struct {
	h Host
	c *corpus
}

func (r rawHost) host() Host {
	h := r.h
	h.GetRaw = func(model, name string) (json.RawMessage, error) {
		if v, ok := r.c.Fixtures.Get[model+"/"+name]; ok {
			return v, nil
		}
		return nil, fmt.Errorf("%s %q not found", model, name)
	}
	h.FindRaw = func(model, filter string, limit int) (json.RawMessage, error) {
		rows, ok := r.c.Fixtures.Find[model+"|"+filter]
		if !ok {
			return nil, fmt.Errorf("no fixture for find %s %q", model, filter)
		}
		if limit > 0 && limit < len(rows) {
			rows = rows[:limit]
		}
		return json.Marshal(rows)
	}
	return h
}

// testdata/validate_want.json pins what each case must return (reviewed by hand
// once; regenerate with UPDATE_WANT=1), so the corpus means something on its own
// and the browser is held to the same answers as the server.
func checkWants(t *testing.T, outs []caseOut) {
	const path = "testdata/validate_want.json"
	got := map[string]string{}
	for _, o := range outs {
		got[o.ID] = summary(o)
	}
	if os.Getenv("UPDATE_WANT") != "" {
		b, _ := json.MarshalIndent(got, "", " ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for id, g := range got {
		if want[id] != g {
			t.Errorf("%s:\n got  %s\n want %s", id, g, want[id])
		}
	}
}

// The browser Worker carries a copy of the prelude; it must not drift from the Go one.
func TestWorkerPreludeMatchesGo(t *testing.T) {
	b, err := os.ReadFile("../../../web/spike/worker.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "const PRELUDE = `"+prelude+"`;") {
		t.Fatal("web/spike/worker.js PRELUDE differs from prelude in runtime.go")
	}
}

// Ambient authority guard: every name on the script realm's global object must be on the reviewed allow-list.
func TestRealmAllowList(t *testing.T) {
	raw, err := os.ReadFile("testdata/out_go.json")
	if err != nil {
		t.Fatal(err)
	}
	var outs []caseOut
	if err := json.Unmarshal(raw, &outs); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, o := range outs {
		if o.ID == "realm-names" && o.Result != nil {
			_ = json.Unmarshal([]byte(*o.Result), &names)
		}
	}
	al, err := os.ReadFile("testdata/realm_allowlist.json")
	if err != nil {
		t.Fatal(err)
	}
	var a struct {
		Names []string `json:"names"`
	}
	if err := json.Unmarshal(al, &a); err != nil {
		t.Fatal(err)
	}
	ok := map[string]bool{}
	for _, n := range a.Names {
		ok[n] = true
	}
	if len(names) == 0 {
		t.Fatal("no realm-names output")
	}
	for _, n := range names {
		if !ok[n] {
			t.Errorf("unlisted global %q in the script realm", n)
		}
	}
}
