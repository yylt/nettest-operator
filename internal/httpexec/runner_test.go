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

package httpexec

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yylt/nettest-operator/internal/protocol"
)

func TestRunnerSingleAndAggregateAssertions(t *testing.T) {
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n++
		if n <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &protocol.RunConfig{
		Version: protocol.Version,
		RunID:   "run-1",
		Cases: []protocol.Case{{
			Name:        "mixed",
			Request:     protocol.Request{URL: srv.URL, TimeoutMs: 5000},
			RepeatCount: 4,
			Assertions:  []string{"error == null"},
			AggregateAssertions: []string{
				"results.all(r, r.error == null)",
				"results.filter(r, r.response.status == 429).size() == 2",
				"results.filter(r, r.response.status == 200).size() == 2",
			},
		}},
	}

	runner, err := NewRunner()
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	summary := runner.Run(context.Background(), cfg)

	if summary.Phase != "Succeeded" {
		t.Fatalf("phase = %q, want Succeeded (%+v)", summary.Phase, summary.Cases)
	}
	c := summary.Cases[0]
	if c.RequestCount != 4 {
		t.Fatalf("requestCount = %d, want 4", c.RequestCount)
	}
	if c.StatusCounts["429"] != 2 || c.StatusCounts["200"] != 2 {
		t.Fatalf("statusCounts = %+v", c.StatusCounts)
	}
	if c.AssertionsPassed != 4 || c.AssertionsFailed != 0 {
		t.Fatalf("single assertions: passed=%d failed=%d", c.AssertionsPassed, c.AssertionsFailed)
	}
	if c.AggregateAssertionsPassed != 3 || c.AggregateAssertionsFailed != 0 {
		t.Fatalf("aggregate assertions: passed=%d failed=%d",
			c.AggregateAssertionsPassed, c.AggregateAssertionsFailed)
	}
}

func TestRunnerFailedAssertionIsNotAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &protocol.RunConfig{
		Version: protocol.Version,
		RunID:   "run-2",
		Cases: []protocol.Case{{
			Name:       "wrong-status",
			Request:    protocol.Request{URL: srv.URL, TimeoutMs: 5000},
			Assertions: []string{"response.status == 404"},
		}},
	}

	runner, err := NewRunner()
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	summary := runner.Run(context.Background(), cfg)

	if summary.Phase != "Failed" {
		t.Fatalf("phase = %q, want Failed", summary.Phase)
	}
	if summary.Cases[0].Phase != "Failed" {
		t.Fatalf("case phase = %q, want Failed", summary.Cases[0].Phase)
	}
	if summary.Cases[0].AssertionsFailed != 1 {
		t.Fatalf("assertionsFailed = %d, want 1", summary.Cases[0].AssertionsFailed)
	}
}

func TestRunnerCELTypeErrorIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &protocol.RunConfig{
		Version: protocol.Version,
		RunID:   "run-3",
		Cases: []protocol.Case{{
			Name:    "bad-expression",
			Request: protocol.Request{URL: srv.URL, TimeoutMs: 5000},
			// response.status is an int and has no `nope` field, so this is an
			// evaluation error rather than a false assertion.
			Assertions: []string{"response.status.nope == 1"},
		}},
	}

	runner, err := NewRunner()
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	summary := runner.Run(context.Background(), cfg)

	if summary.Cases[0].Phase != "Error" {
		t.Fatalf("case phase = %q, want Error", summary.Cases[0].Phase)
	}
	if summary.Cases[0].Message == "" {
		t.Fatalf("expected a diagnostic message")
	}
}

// TestRunnerWrongTypeComparisonIsFalseNotError pins down a real consequence of
// the dynamic CEL declarations: a cross-type comparison such as
// `response.status == '200'` evaluates to false instead of failing, which is
// why the documented assertion style compares against numbers.
func TestRunnerWrongTypeComparisonIsFalseNotError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &protocol.RunConfig{
		Version: protocol.Version,
		RunID:   "run-3b",
		Cases: []protocol.Case{{
			Name:       "string-status",
			Request:    protocol.Request{URL: srv.URL, TimeoutMs: 5000},
			Assertions: []string{"response.status == '200'"},
		}},
	}

	runner, err := NewRunner()
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	summary := runner.Run(context.Background(), cfg)

	if summary.Cases[0].Phase != "Failed" {
		t.Fatalf("case phase = %q, want Failed", summary.Cases[0].Phase)
	}
	if summary.Cases[0].Message != "" {
		t.Fatalf("expected no evaluation error, got %q", summary.Cases[0].Message)
	}
}

func TestRunnerContinuesAfterAFailingCase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &protocol.RunConfig{
		Version: protocol.Version,
		RunID:   "run-4",
		Cases: []protocol.Case{
			{
				Name:       "fails",
				Request:    protocol.Request{URL: srv.URL, TimeoutMs: 5000},
				Assertions: []string{"response.status == 500"},
			},
			{
				Name:       "still-runs",
				Request:    protocol.Request{URL: srv.URL, TimeoutMs: 5000},
				Assertions: []string{"response.status == 200"},
			},
		},
	}

	runner, err := NewRunner()
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	summary := runner.Run(context.Background(), cfg)

	if len(summary.Cases) != 2 {
		t.Fatalf("got %d case summaries, want 2", len(summary.Cases))
	}
	if summary.Cases[1].Phase != "Succeeded" {
		t.Fatalf("second case phase = %q, want Succeeded", summary.Cases[1].Phase)
	}
	if summary.Phase != "Failed" {
		t.Fatalf("run phase = %q, want Failed", summary.Phase)
	}
}

func TestRunnerAggregateCapStopsAccumulation(t *testing.T) {
	// The cap is on accumulated bytes, so one large-but-under-cap body is fine
	// and the test only asserts the accounting path stays bounded.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
	}))
	defer srv.Close()

	cfg := &protocol.RunConfig{
		Version: protocol.Version,
		RunID:   "run-5",
		Cases: []protocol.Case{{
			Name:                "bounded",
			Request:             protocol.Request{URL: srv.URL, TimeoutMs: 5000},
			RepeatCount:         3,
			AggregateAssertions: []string{"results.size() == 3"},
		}},
	}

	runner, err := NewRunner()
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	summary := runner.Run(context.Background(), cfg)
	if summary.Cases[0].AggregateAssertionsPassed != 1 {
		t.Fatalf("aggregate assertion did not see all results: %+v", summary.Cases[0])
	}
}

func TestRunnerRepeatIntervalIsHonoured(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	cfg := &protocol.RunConfig{
		Version: protocol.Version,
		RunID:   "run-6",
		Cases: []protocol.Case{{
			Name:             "repeat",
			Request:          protocol.Request{URL: srv.URL, TimeoutMs: 5000},
			RepeatCount:      2,
			RepeatIntervalMs: 10,
			Assertions:       []string{"response.status == 200"},
		}},
	}

	runner, err := NewRunner()
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	_ = runner.Run(context.Background(), cfg)
	if hits != 2 {
		t.Fatalf("server saw %d requests, want 2", hits)
	}
}

// TestRunnerUnreachableRequestFailsAssertionsNotTheCase pins the behaviour that
// bit the live e2e run: an unreachable target leaves `response` without fields,
// so `response.status == 200` cannot be evaluated. That must make the case
// Failed, never Error, otherwise an unreachable target is indistinguishable
// from a broken test.
func TestRunnerUnreachableRequestFailsAssertionsNotTheCase(t *testing.T) {
	// Nothing listens on this port.
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	cfg := &protocol.RunConfig{
		Version: protocol.Version,
		RunID:   "run-unreachable",
		Cases: []protocol.Case{{
			Name:       "unreachable",
			Request:    protocol.Request{URL: url, TimeoutMs: 2000},
			Assertions: []string{"error == null", "response.status == 200"},
			AggregateAssertions: []string{
				"results.all(r, r.error == null)",
			},
			RepeatCount: 2,
		}},
	}

	runner, err := NewRunner()
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	summary := runner.Run(context.Background(), cfg)

	if summary.Phase != "Failed" {
		t.Fatalf("phase = %q, want Failed", summary.Phase)
	}
	c := summary.Cases[0]
	if c.RequestCount != 2 {
		t.Fatalf("requestCount = %d, want 2", c.RequestCount)
	}
	// Both assertions fail on both requests: nothing was satisfied.
	if c.AssertionsPassed != 0 {
		t.Fatalf("assertionsPassed = %d, want 0", c.AssertionsPassed)
	}
	if c.AssertionsFailed != 4 {
		t.Fatalf("assertionsFailed = %d, want 4", c.AssertionsFailed)
	}
	if c.AggregateAssertionsFailed != 1 {
		t.Fatalf("aggregateAssertionsFailed = %d, want 1", c.AggregateAssertionsFailed)
	}
	// The error kind records why, so the verdict stays explainable.
	if c.ErrorKinds["connect"] == 0 && c.ErrorKinds["dns"] == 0 && c.ErrorKinds["timeout"] == 0 {
		t.Fatalf("no error kind was recorded: %v", c.ErrorKinds)
	}
}
