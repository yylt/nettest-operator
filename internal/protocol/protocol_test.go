/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package protocol

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRecordRoundTrip(t *testing.T) {
	rec := ResultRecord{
		Version:      Version,
		RunID:        "run-abc",
		SourceUID:    "uid-1",
		ConfigDigest: "sha256:deadbeef",
		Seq:          2,
		Type:         RecordCaseCompleted,
		Case: &CaseSummary{
			Name:         "backend-routing",
			Phase:        "Succeeded",
			RequestCount: 10,
			StatusCounts: map[string]int{"200": 5, "429": 5},
			DurationMs:   42,
		},
	}

	line, err := MarshalRecord(rec)
	if err != nil {
		t.Fatalf("MarshalRecord: %v", err)
	}
	if !bytes.HasPrefix(line, []byte(ResultPrefix)) {
		t.Fatalf("line does not carry the prefix: %q", line)
	}
	if !bytes.HasSuffix(line, []byte("\n")) {
		t.Fatalf("line is not newline terminated: %q", line)
	}

	got, ok, err := ParseRecord(string(line))
	if err != nil {
		t.Fatalf("ParseRecord: %v", err)
	}
	if !ok {
		t.Fatalf("ParseRecord did not recognise the record")
	}
	if got.Seq != 2 || got.RunID != "run-abc" || got.Case == nil || got.Case.StatusCounts["429"] != 5 {
		t.Fatalf("round trip lost data: %+v", got)
	}
}

func TestParseRecordIgnoresDiagnostics(t *testing.T) {
	for _, line := range []string{
		"",
		"plain diagnostic output",
		`{"some":"json"}`,
	} {
		rec, ok, err := ParseRecord(line)
		if err != nil {
			t.Fatalf("ParseRecord(%q) returned an error: %v", line, err)
		}
		if ok {
			t.Fatalf("ParseRecord(%q) claimed a record: %+v", line, rec)
		}
	}
}

func TestParseRecordRejectsMalformedPayload(t *testing.T) {
	_, ok, err := ParseRecord(ResultPrefix + `{"version":`)
	if !ok {
		t.Fatalf("a prefixed line must be treated as a record attempt")
	}
	if err == nil {
		t.Fatalf("expected a parse error")
	}
}

func TestValidateRejectsBadConfigs(t *testing.T) {
	base := func() *RunConfig {
		return &RunConfig{
			Version: Version,
			RunID:   "run-1",
			Cases: []Case{{
				Name:        "ok",
				Request:     Request{URL: "http://example.test/", TimeoutMs: 1000},
				RepeatCount: 1,
				Assertions:  []string{"response.status == 200"},
			}},
		}
	}

	t.Run("accepts the baseline", func(t *testing.T) {
		if err := base().Validate(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	cases := map[string]func(*RunConfig){
		"wrong version":        func(c *RunConfig) { c.Version = "v2" },
		"missing runID":        func(c *RunConfig) { c.RunID = "" },
		"no cases":             func(c *RunConfig) { c.Cases = nil },
		"missing case name":    func(c *RunConfig) { c.Cases[0].Name = "" },
		"missing url":          func(c *RunConfig) { c.Cases[0].Request.URL = "" },
		"zero repeat":          func(c *RunConfig) { c.Cases[0].RepeatCount = 0 },
		"no assertions":        func(c *RunConfig) { c.Cases[0].Assertions = nil },
		"blank assertion":      func(c *RunConfig) { c.Cases[0].Assertions = []string{"  "} },
		"body and json":        func(c *RunConfig) { c.Cases[0].Request.Body = "x"; c.Cases[0].Request.JSON = json.RawMessage(`{}`) },
		"duplicate case names": func(c *RunConfig) { c.Cases = append(c.Cases, c.Cases[0]) },
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := base()
			mutate(cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected a validation error")
			}
		})
	}
}

func TestCaseSummaryJSONStaysBounded(t *testing.T) {
	// The status payload must not be able to carry response bodies: only counts
	// and bounded messages are part of the contract.
	rec := ResultRecord{
		Version: Version,
		RunID:   "run-1",
		Seq:     1,
		Type:    RecordRunCompleted,
		Run: &RunSummary{
			Phase: "Succeeded",
			Cases: []CaseSummary{{
				Name:         "c",
				Phase:        "Succeeded",
				RequestCount: 1,
				StatusCounts: map[string]int{"200": 1},
			}},
		},
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(b), "body") {
		t.Fatalf("the status payload unexpectedly carries a body field: %s", b)
	}
}
