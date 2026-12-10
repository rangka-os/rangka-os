package jsrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// The 0108 parity corpus: validate cases with the shared calls only. The form's Worker (#365) runs the same file
// with the same .wasm and must write the same outputs, field for field and result text byte for byte. PARITY_OUT
// names a file to write this side's outputs to.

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
	outs := runCorpus(t)
	if path := os.Getenv("PARITY_OUT"); path != "" {
		b, _ := json.MarshalIndent(outs, "", " ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkWants(t, outs)
	checkServerOut(t, outs)
}

// testdata/validate_server_out.json is this side's outputs, committed: the web app's node tests and its Playwright run
// hold the form's Worker (#365) to it, field for field. It must never go stale, so it is compared here on every run
// (regenerate with UPDATE_WANT=1).
func checkServerOut(t *testing.T, outs []caseOut) {
	const path = "testdata/validate_server_out.json"
	b, _ := json.MarshalIndent(outs, "", " ")
	b = append(b, '\n')
	if os.Getenv("UPDATE_WANT") != "" {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(b) {
		t.Errorf("%s is stale: run the parity test with UPDATE_WANT=1 and review the change", path)
	}
}

// runCorpus runs every corpus case in the server realm.
func runCorpus(t *testing.T) []caseOut {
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
		h := testHost{
			Now: time.UnixMilli(c.NowMs),
			Log: func(_ context.Context, s string) { logs = append(logs, s) },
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
	return outs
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
	h testHost
	c *corpus
}

func (r rawHost) host() testHost {
	h := r.h
	h.Get = func(_ context.Context, model, name string) (any, error) {
		if v, ok := r.c.Fixtures.Get[model+"/"+name]; ok {
			return v, nil
		}
		return nil, fmt.Errorf("%s %q not found", model, name)
	}
	h.Find = func(_ context.Context, model, filter string, limit int) (any, error) {
		rows, ok := r.c.Fixtures.Find[model+"|"+filter]
		if !ok {
			return nil, fmt.Errorf("no fixture for find %s %q", model, filter)
		}
		if limit > 0 && limit < len(rows) {
			rows = rows[:limit]
		}
		b, err := json.Marshal(rows)
		return json.RawMessage(b), err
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

// Ambient authority guard: every name on the script realm's global object must be on the reviewed allow-list.
func TestRealmAllowList(t *testing.T) {
	outs := runCorpus(t)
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
