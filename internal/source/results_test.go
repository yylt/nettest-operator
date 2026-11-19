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

package source

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
)

func newCfg() *protocol.RunConfig {
	return &protocol.RunConfig{
		Version:      protocol.Version,
		RunID:        "run-1",
		SourceUID:    "uid-source",
		ConfigDigest: "digest-1",
	}
}

func record(t *testing.T, seq int, typ string, mutate func(*protocol.ResultRecord)) string {
	t.Helper()
	rec := protocol.ResultRecord{
		Version:      protocol.Version,
		RunID:        "run-1",
		SourceUID:    "uid-source",
		ConfigDigest: "digest-1",
		Seq:          seq,
		Type:         typ,
	}
	if mutate != nil {
		mutate(&rec)
	}
	line, err := protocol.MarshalRecord(rec)
	if err != nil {
		t.Fatalf("MarshalRecord: %v", err)
	}
	return string(line)
}

func TestParseResultsAcceptsAValidStream(t *testing.T) {
	var b strings.Builder
	b.WriteString("starting executor\n")
	b.WriteString(record(t, 1, protocol.RecordCaseCompleted, func(r *protocol.ResultRecord) {
		r.Case = &protocol.CaseSummary{
			Name:         "backend",
			Phase:        "Succeeded",
			RequestCount: 1,
			StatusCounts: map[string]int{"200": 1},
			DurationMs:   12,
		}
	}))
	b.WriteString("some diagnostic in between\n")
	b.WriteString(record(t, 2, protocol.RecordRunCompleted, func(r *protocol.ResultRecord) {
		r.Run = &protocol.RunSummary{
			Phase: "Succeeded",
			Cases: []protocol.CaseSummary{{
				Name:         "backend",
				Phase:        "Succeeded",
				RequestCount: 1,
				StatusCounts: map[string]int{"200": 1},
			}},
		}
	}))

	status, err := ParseResults(b.String(), newCfg())
	if err != nil {
		t.Fatalf("ParseResults: %v", err)
	}
	if status.Phase != nettestv1alpha1.RunSucceeded {
		t.Fatalf("phase = %q", status.Phase)
	}
	if len(status.Cases) != 1 || status.Cases[0].StatusCounts["200"] != 1 {
		t.Fatalf("cases = %+v", status.Cases)
	}
	// The status payload must not carry response bodies.
	if strings.Contains(fmt.Sprint(status.Cases), "body") {
		t.Fatalf("case summary leaked a body field")
	}
}

func TestParseResultsRejects(t *testing.T) {
	valid := record(t, 1, protocol.RecordRunCompleted, func(r *protocol.ResultRecord) {
		r.Run = &protocol.RunSummary{Phase: "Succeeded"}
	})

	cases := map[string]struct {
		log  string
		want error
	}{
		"empty log": {
			log:  "",
			want: ErrResultsUnavailable,
		},
		"only diagnostics": {
			log:  "hello\nworld\n",
			want: ErrResultsUnavailable,
		},
		"missing final record": {
			log: record(t, 1, protocol.RecordCaseCompleted, func(r *protocol.ResultRecord) {
				r.Case = &protocol.CaseSummary{Name: "c", Phase: "Succeeded"}
			}),
			want: ErrProtocolInvalid,
		},
		"wrong runID": {
			log: record(t, 1, protocol.RecordRunCompleted, func(r *protocol.ResultRecord) {
				r.RunID = "other"
				r.Run = &protocol.RunSummary{Phase: "Succeeded"}
			}),
			want: ErrProtocolInvalid,
		},
		"wrong sourceUID": {
			log: record(t, 1, protocol.RecordRunCompleted, func(r *protocol.ResultRecord) {
				r.SourceUID = "other"
				r.Run = &protocol.RunSummary{Phase: "Succeeded"}
			}),
			want: ErrProtocolInvalid,
		},
		"wrong digest": {
			log: record(t, 1, protocol.RecordRunCompleted, func(r *protocol.ResultRecord) {
				r.ConfigDigest = "other"
				r.Run = &protocol.RunSummary{Phase: "Succeeded"}
			}),
			want: ErrProtocolInvalid,
		},
		"wrong version": {
			log: record(t, 1, protocol.RecordRunCompleted, func(r *protocol.ResultRecord) {
				r.Version = "v2"
				r.Run = &protocol.RunSummary{Phase: "Succeeded"}
			}),
			want: ErrProtocolInvalid,
		},
		"sequence gap": {
			log: valid + record(t, 3, protocol.RecordRunCompleted, func(r *protocol.ResultRecord) {
				r.Run = &protocol.RunSummary{Phase: "Succeeded"}
			}),
			want: ErrProtocolInvalid,
		},
		"duplicate final record": {
			log:  valid + valid,
			want: ErrProtocolInvalid,
		},
		"unknown record type": {
			log:  record(t, 1, "mystery", nil),
			want: ErrProtocolInvalid,
		},
		"malformed record": {
			log:  protocol.ResultPrefix + `{"version":`,
			want: ErrProtocolInvalid,
		},
		"oversized line": {
			log:  protocol.ResultPrefix + strings.Repeat("x", limits.MaxResultLineBytes+10),
			want: ErrResultsTooLarge,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseResults(tc.log, newCfg())
			if err == nil {
				t.Fatalf("expected an error")
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want kind %v", err, tc.want)
			}
		})
	}
}

func TestParseResultsKeepsPartialCasesOnProtocolFailure(t *testing.T) {
	// A crash after the last case but before the final record must still leave
	// the completed cases readable.
	log := record(t, 1, protocol.RecordCaseCompleted, func(r *protocol.ResultRecord) {
		r.Case = &protocol.CaseSummary{Name: "done", Phase: "Succeeded", RequestCount: 1}
	})

	status, err := ParseResults(log, newCfg())
	if err == nil {
		t.Fatalf("expected an error for a missing final record")
	}
	if len(status.Cases) != 1 || status.Cases[0].Name != "done" {
		t.Fatalf("completed cases were lost: %+v", status.Cases)
	}
}

func TestParseResultsPropagatesFailedPhase(t *testing.T) {
	log := record(t, 1, protocol.RecordRunCompleted, func(r *protocol.ResultRecord) {
		r.Run = &protocol.RunSummary{
			Phase: "Failed",
			Cases: []protocol.CaseSummary{{
				Name:             "c",
				Phase:            "Failed",
				RequestCount:     2,
				AssertionsFailed: 2,
			}},
		}
	})

	status, err := ParseResults(log, newCfg())
	if err != nil {
		t.Fatalf("ParseResults: %v", err)
	}
	if status.Phase != nettestv1alpha1.RunFailed {
		t.Fatalf("phase = %q, want Failed", status.Phase)
	}
	if status.Cases[0].AssertionsFailed != 2 {
		t.Fatalf("assertionsFailed = %d", status.Cases[0].AssertionsFailed)
	}
}
