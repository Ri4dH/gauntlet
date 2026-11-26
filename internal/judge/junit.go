package judge

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"sort"
	"strings"
)

// Outcome of one test case.
type Outcome string

// Outcomes.
const (
	Passed  Outcome = "passed"
	Failed  Outcome = "failed"
	Errored Outcome = "error"
	Skipped Outcome = "skipped"
)

// TestCase is one test from a JUnit XML report.
type TestCase struct {
	// ID is "<file>::<name>" (or "<file>::<Class>::<name>") when the report
	// carries file attributes (pytest junit_family=xunit1), otherwise
	// "<classname>::<name>".
	ID      string
	File    string
	Name    string
	Outcome Outcome
	Message string
	Text    string
}

// Report is a parsed JUnit XML report.
type Report struct {
	Cases []TestCase
}

type xmlCase struct {
	Classname string  `xml:"classname,attr"`
	Name      string  `xml:"name,attr"`
	File      string  `xml:"file,attr"`
	Failure   *xmlMsg `xml:"failure"`
	Error     *xmlMsg `xml:"error"`
	Skipped   *xmlMsg `xml:"skipped"`
}

type xmlMsg struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

type xmlSuite struct {
	Cases  []xmlCase  `xml:"testcase"`
	Suites []xmlSuite `xml:"testsuite"`
}

// ParseJUnit parses a JUnit XML report (a <testsuites> or <testsuite> root).
// Results are sorted by ID so they never depend on execution order.
func ParseJUnit(data []byte) (Report, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return Report{}, fmt.Errorf("empty JUnit report")
	}
	var root xmlSuite
	if err := xml.Unmarshal(data, &root); err != nil {
		return Report{}, fmt.Errorf("parse JUnit report: %w", err)
	}
	var r Report
	var walk func(s xmlSuite)
	walk = func(s xmlSuite) {
		for _, c := range s.Cases {
			r.Cases = append(r.Cases, toCase(c))
		}
		for _, child := range s.Suites {
			walk(child)
		}
	}
	walk(root)
	sort.SliceStable(r.Cases, func(i, j int) bool { return r.Cases[i].ID < r.Cases[j].ID })
	return r, nil
}

func toCase(c xmlCase) TestCase {
	tc := TestCase{Name: c.Name, File: c.File, Outcome: Passed}
	switch {
	case c.Error != nil:
		tc.Outcome, tc.Message, tc.Text = Errored, c.Error.Message, c.Error.Text
	case c.Failure != nil:
		tc.Outcome, tc.Message, tc.Text = Failed, c.Failure.Message, c.Failure.Text
	case c.Skipped != nil:
		tc.Outcome, tc.Message = Skipped, c.Skipped.Message
	}
	if c.File != "" {
		tc.ID = c.File + "::"
		// A class-based test has the class as the last classname segment.
		if i := strings.LastIndex(c.Classname, "."); i >= 0 {
			if cls := c.Classname[i+1:]; strings.HasPrefix(cls, "Test") {
				tc.ID += cls + "::"
			}
		}
		tc.ID += c.Name
	} else {
		tc.ID = c.Classname + "::" + c.Name
	}
	return tc
}

// Counts returns passed and failed counts. Errors always count as failures;
// skips count as failures when strict (hidden tests must never skip).
func (r Report) Counts(strict bool) (passed, failed int) {
	for _, c := range r.Cases {
		if c.ok(strict) {
			passed++
		} else {
			failed++
		}
	}
	return passed, failed
}

func (c TestCase) ok(strict bool) bool {
	return c.Outcome == Passed || (c.Outcome == Skipped && !strict)
}

// Failing returns the IDs of failing tests, sorted.
func (r Report) Failing(strict bool) []string {
	var out []string
	for _, c := range r.Cases {
		if !c.ok(strict) {
			out = append(out, c.ID)
		}
	}
	return out
}
