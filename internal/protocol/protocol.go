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

// Package protocol is the contract between the operator and the HTTP executor.
//
// It is the only package imported by both binaries, and the executor imports
// nothing else from this repository apart from internal/limits and internal/cel.
// That keeps the executor image free of controller-runtime.
//
// Two surfaces are defined here:
//
//   - RunConfig, serialised to /etc/nettest/run.json by the operator and read by
//     the executor.
//   - ResultRecord, written by the executor as one NETTEST_RESULT<json> line per
//     event on stdout and parsed back by the operator.
package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Version is the protocol version. Both sides reject records with a different
// version instead of guessing at compatibility.
const Version = "v1"

// ResultPrefix introduces every result record on stdout.
const ResultPrefix = "NETTEST_RESULT "

// Record types.
const (
	// RecordCaseCompleted is emitted once per finished case.
	RecordCaseCompleted = "caseCompleted"
	// RecordRunCompleted is emitted exactly once, as the final record.
	RecordRunCompleted = "runCompleted"
)

// Error kinds. These form a stable enum so that assertions can rely on them;
// the accompanying message is diagnostic only and may change.
const (
	ErrKindDNS              = "dns"
	ErrKindConnect          = "connect"
	ErrKindTLS              = "tls"
	ErrKindTimeout          = "timeout"
	ErrKindTooManyRedirect  = "tooManyRedirects"
	ErrKindResponseTooLarge = "responseTooLarge"
	ErrKindInvalidJSON      = "invalidJSON"
	ErrKindInvalidRequest   = "invalidRequest"
	ErrKindAssertion        = "assertion"
	ErrKindInternal         = "internal"
)

// RunConfig is the whole input of one execution round.
type RunConfig struct {
	// Version must equal Version.
	Version string `json:"version"`

	// RunID identifies this round.
	RunID string `json:"runID"`

	// SourceUID is the UID of the HTTPSource, checked against the status the
	// operator writes, so a stale ConfigMap cannot be executed.
	SourceUID string `json:"sourceUID"`

	// ConfigDigest is the digest of the executed configuration.
	ConfigDigest string `json:"configDigest"`

	// Cases run sequentially.
	Cases []Case `json:"cases"`
}

// Case is one request plus its assertions, with request bindings already
// resolved: the executor never sees CEL over target outputs.
type Case struct {
	// Name identifies the case in results.
	Name string `json:"name"`

	// Request is the concrete request to send.
	Request Request `json:"request"`

	// RepeatCount is how many times to send the request.
	RepeatCount int `json:"repeatCount"`

	// RepeatIntervalMs is the delay between repeated requests.
	RepeatIntervalMs int64 `json:"repeatIntervalMs"`

	// Assertions are evaluated after every request; all must hold.
	Assertions []string `json:"assertions,omitempty"`

	// AggregateAssertions are evaluated once per case over `results`.
	AggregateAssertions []string `json:"aggregateAssertions,omitempty"`
}

// Request is one resolved HTTP request.
type Request struct {
	// Method is the HTTP method, defaulting to GET.
	Method string `json:"method,omitempty"`

	// URL is the full request URL including any query parameters.
	URL string `json:"url"`

	// Headers are sent with every request of the case.
	Headers map[string][]string `json:"headers,omitempty"`

	// Body is a text body, mutually exclusive with JSON.
	Body string `json:"body,omitempty"`

	// JSON is a JSON body, mutually exclusive with Body.
	JSON json.RawMessage `json:"json,omitempty"`

	// ConnectToHost and ConnectToPort override the dialled address for the whole
	// request lifetime while the URL keeps deciding Host, SNI and certificate
	// verification.
	ConnectToHost string `json:"connectToHost,omitempty"`
	ConnectToPort int    `json:"connectToPort,omitempty"`

	// TimeoutMs is the total per-request timeout.
	TimeoutMs int64 `json:"timeoutMs"`

	// InsecureSkipVerify disables server certificate verification.
	InsecureSkipVerify bool `json:"insecureSkipVerify,omitempty"`

	// FollowRedirects follows at most limits.RedirectLimit redirects.
	FollowRedirects bool `json:"followRedirects,omitempty"`

	// ParseJSON populates Response.JSON.
	ParseJSON bool `json:"parseJSON,omitempty"`
}

// Response is the observable part of an HTTP response.
type Response struct {
	// Status is the HTTP status code, or 0 when there was no response.
	Status int `json:"status"`

	// Headers maps lowercase header names to their values.
	Headers map[string][]string `json:"headers,omitempty"`

	// Body is the response body, or empty if it exceeded the size cap.
	Body string `json:"body,omitempty"`

	// JSON is the parsed body when ParseJSON was requested and parsing
	// succeeded.
	JSON json.RawMessage `json:"json,omitempty"`
}

// RequestError describes why a request produced no usable response.
type RequestError struct {
	// Kind is one of the ErrKind constants.
	Kind string `json:"kind"`

	// Message is sanitized diagnostic text.
	Message string `json:"message"`
}

// Result is the assertion context for a single request.
type Result struct {
	// Response is the HTTP response, or null when there was none.
	Response *Response `json:"response"`

	// Error is null for a request that got a response, whatever its status.
	Error *RequestError `json:"error"`

	// DurationMs is the wall-clock duration of the request.
	DurationMs int64 `json:"durationMs"`
}

// CaseSummary is the bounded per-case payload carried into status.
type CaseSummary struct {
	// Name matches Case.Name.
	Name string `json:"name"`

	// Phase is one of the api/v1alpha1.CasePhase values, kept as a string here
	// so that the executor does not depend on the API types.
	Phase string `json:"phase"`

	// RequestCount is how many requests were actually sent.
	RequestCount int `json:"requestCount"`

	// StatusCounts maps status codes to counts. A request without a response is
	// counted under "-1".
	StatusCounts map[string]int `json:"statusCounts,omitempty"`

	// AssertionsPassed and AssertionsFailed count single-request assertions.
	AssertionsPassed int `json:"assertionsPassed"`
	AssertionsFailed int `json:"assertionsFailed"`

	// AggregateAssertionsPassed and AggregateAssertionsFailed count aggregate
	// assertions.
	AggregateAssertionsPassed int `json:"aggregateAssertionsPassed"`
	AggregateAssertionsFailed int `json:"aggregateAssertionsFailed"`

	// DurationMs is the wall-clock duration of the case.
	DurationMs int64 `json:"durationMs"`

	// ErrorKinds counts RequestError kinds seen in the case.
	ErrorKinds map[string]int `json:"errorKinds,omitempty"`

	// Message is a bounded, sanitized error summary.
	Message string `json:"message,omitempty"`
}

// RunSummary is the bounded whole-run payload carried into status.
type RunSummary struct {
	// Phase is one of the api/v1alpha1.RunPhase values.
	Phase string `json:"phase"`

	// Cases holds one summary per case, in execution order.
	Cases []CaseSummary `json:"cases"`

	// Message is a bounded, sanitized summary.
	Message string `json:"message,omitempty"`
}

// ResultRecord is one NETTEST_RESULT line.
type ResultRecord struct {
	// Version must equal Version.
	Version string `json:"version"`

	// RunID must match the RunConfig.
	RunID string `json:"runID"`

	// SourceUID must match the RunConfig.
	SourceUID string `json:"sourceUID"`

	// ConfigDigest must match the RunConfig.
	ConfigDigest string `json:"configDigest"`

	// Seq is a monotonically increasing record number starting at 1. The
	// operator rejects out-of-order records, which is how a partially lost log
	// is detected.
	Seq int `json:"seq"`

	// Type is one of the Record* constants.
	Type string `json:"type"`

	// Case is present for RecordCaseCompleted.
	Case *CaseSummary `json:"case,omitempty"`

	// Run is present for RecordRunCompleted.
	Run *RunSummary `json:"run,omitempty"`
}

// MarshalRecord renders one stdout line, including the trailing newline.
func MarshalRecord(r ResultRecord) ([]byte, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("marshal result record: %w", err)
	}
	out := make([]byte, 0, len(ResultPrefix)+len(b)+1)
	out = append(out, ResultPrefix...)
	out = append(out, b...)
	out = append(out, '\n')
	return out, nil
}

// ParseRecord parses a single stdout line. Lines that are not result records
// return ok=false with no error, so diagnostic output can share the container
// log stream.
func ParseRecord(line string) (rec ResultRecord, ok bool, err error) {
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, ResultPrefix) {
		return ResultRecord{}, false, nil
	}
	payload := strings.TrimPrefix(line, ResultPrefix)
	if err := json.Unmarshal([]byte(payload), &rec); err != nil {
		return ResultRecord{}, true, fmt.Errorf("parse result record: %w", err)
	}
	return rec, true, nil
}

// Validate checks a RunConfig before the executor runs it.
func (c *RunConfig) Validate() error {
	if c.Version != Version {
		return fmt.Errorf("run config version %q, want %q", c.Version, Version)
	}
	if c.RunID == "" {
		return fmt.Errorf("run config has no runID")
	}
	if err := validateCases(c.Cases); err != nil {
		return err
	}
	return nil
}

func validateCases(cases []Case) error {
	if len(cases) == 0 {
		return fmt.Errorf("run config has no cases")
	}
	seen := make(map[string]struct{}, len(cases))
	for i, c := range cases {
		if c.Name == "" {
			return fmt.Errorf("case %d has no name", i)
		}
		if _, dup := seen[c.Name]; dup {
			return fmt.Errorf("duplicate case name %q", c.Name)
		}
		seen[c.Name] = struct{}{}
		if c.Request.URL == "" {
			return fmt.Errorf("case %q has no url", c.Name)
		}
		if c.Request.Body != "" && len(c.Request.JSON) > 0 {
			return fmt.Errorf("case %q sets both body and json", c.Name)
		}
		if c.RepeatCount < 1 {
			return fmt.Errorf("case %q has repeatCount %d", c.Name, c.RepeatCount)
		}
		if len(c.Assertions) == 0 && len(c.AggregateAssertions) == 0 {
			return fmt.Errorf("case %q has neither assertions nor aggregateAssertions", c.Name)
		}
		for _, e := range append(append([]string{}, c.Assertions...), c.AggregateAssertions...) {
			if strings.TrimSpace(e) == "" {
				return fmt.Errorf("case %q has an empty assertion expression", c.Name)
			}
		}
	}
	return nil
}
