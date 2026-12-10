package apptest

import (
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"
)

// JUnit XML for CI (contract 0137 §3): a testsuite per file, a testcase per case.

type junitSuites struct {
	XMLName  xml.Name     `xml:"testsuites"`
	Name     string       `xml:"name,attr"`
	Tests    int          `xml:"tests,attr"`
	Failures int          `xml:"failures,attr"`
	Errors   int          `xml:"errors,attr"`
	Skipped  int          `xml:"skipped,attr"`
	Time     string       `xml:"time,attr"`
	Suites   []junitSuite `xml:"testsuite"`
}

type junitSuite struct {
	Name     string      `xml:"name,attr"`
	Tests    int         `xml:"tests,attr"`
	Failures int         `xml:"failures,attr"`
	Errors   int         `xml:"errors,attr"`
	Skipped  int         `xml:"skipped,attr"`
	Time     string      `xml:"time,attr"`
	Cases    []junitCase `xml:"testcase"`
}

type junitCase struct {
	Name      string        `xml:"name,attr"`
	Classname string        `xml:"classname,attr"`
	Time      string        `xml:"time,attr"`
	Failure   *junitMessage `xml:"failure,omitempty"`
	Error     *junitMessage `xml:"error,omitempty"`
	Skipped   *junitMessage `xml:"skipped,omitempty"`
}

type junitMessage struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

func secs(d time.Duration) string { return fmt.Sprintf("%.3f", d.Seconds()) }

// classname is the file path as dotted words: modules/buku/tests/posting.rk → modules.buku.tests.posting.
func classname(file string) string {
	return strings.ReplaceAll(strings.TrimSuffix(file, ".rk"), "/", ".")
}

// WriteJUnit writes the run as JUnit XML.
func WriteJUnit(w io.Writer, r *Result) error {
	out := junitSuites{Name: "rangka test", Time: secs(r.Elapse)}
	for _, f := range r.Files {
		s := junitSuite{Name: f.File, Time: secs(f.Time)}
		for _, c := range f.Cases {
			jc := junitCase{Name: c.Name, Classname: classname(f.File), Time: secs(c.Time)}
			switch c.Status {
			case StatusFail:
				jc.Failure = &junitMessage{Message: c.Message, Text: c.Message}
				s.Failures++
			case StatusError:
				jc.Error = &junitMessage{Message: c.Message, Text: c.Message}
				s.Errors++
			case StatusSkip:
				jc.Skipped = &junitMessage{Message: c.Message}
				s.Skipped++
			}
			s.Tests++
			s.Cases = append(s.Cases, jc)
		}
		out.Tests += s.Tests
		out.Failures += s.Failures
		out.Errors += s.Errors
		out.Skipped += s.Skipped
		out.Suites = append(out.Suites, s)
	}
	if _, err := io.WriteString(w, xml.Header); err != nil {
		return err
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(out); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}
