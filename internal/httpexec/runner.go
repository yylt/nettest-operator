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
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
)

// Runner executes test cases. It holds only the compiled CEL environment, so a
// single Runner can serve a whole run.
type Runner struct {
	cel *cel.Env
}

// NewRunner builds a runner with a fresh CEL environment.
func NewRunner() (*Runner, error) {
	env, err := cel.NewEnv()
	if err != nil {
		return nil, err
	}
	return &Runner{cel: env}, nil
}

// Run executes every case in order and returns the per-case summaries plus the
// overall run summary. A failing case never stops the following ones.
func (r *Runner) Run(ctx context.Context, cfg *protocol.RunConfig) protocol.RunSummary {
	summaries := make([]protocol.CaseSummary, 0, len(cfg.Cases))
	for _, c := range cfg.Cases {
		summaries = append(summaries, r.runCase(ctx, c))
	}

	runPhase := "Succeeded"
	for _, s := range summaries {
		switch s.Phase {
		case "Failed":
			if runPhase != "Error" {
				runPhase = "Failed"
			}
		case "Error":
			runPhase = "Error"
		}
	}

	return protocol.RunSummary{Phase: runPhase, Cases: summaries}
}

// runCase sends the repeated requests of one case, evaluates both assertion
// kinds and summarises the outcome.
func (r *Runner) runCase(ctx context.Context, c protocol.Case) protocol.CaseSummary {
	start := time.Now()
	summary := protocol.CaseSummary{
		Name:         c.Name,
		Phase:        "Succeeded",
		StatusCounts: map[string]int{},
		ErrorKinds:   map[string]int{},
	}

	client, err := NewClient(c.Request)
	if err != nil {
		summary.Phase = "Error"
		summary.Message = sanitize(err.Error())
		summary.DurationMs = time.Since(start).Milliseconds()
		return summary
	}
	defer closeIdle(client)

	repeat := c.RepeatCount
	if repeat < 1 {
		repeat = 1
	}

	var (
		results      []protocol.Result
		resultsBytes int
		sawError     bool
		assertFail   int
		assertPass   int
	)

	for i := 0; i < repeat; i++ {
		if i > 0 && c.RepeatIntervalMs > 0 {
			select {
			case <-ctx.Done():
				summary.Phase = "Error"
				summary.Message = "run deadline exceeded before all repeats completed"
				summary.RequestCount = len(results)
				summary.DurationMs = time.Since(start).Milliseconds()
				return summary
			case <-time.After(time.Duration(c.RepeatIntervalMs) * time.Millisecond):
			}
		}

		res := Do(ctx, client, c.Request)
		summary.RequestCount++
		recordResult(&summary, res)

		for _, expr := range c.Assertions {
			ok, err := r.cel.EvalBool(expr, singleContext(res))
			switch {
			case err != nil && res.Error != nil:
				// The request itself failed, so `response` has no fields to
				// read. That is what the `error` field is for: the assertion is
				// not satisfied, and the case is Failed rather than Error. A
				// test that errors because the thing under test is unreachable
				// cannot distinguish unreachable from a broken test.
				assertFail++
				summary.Message = joinMessage(summary.Message,
					fmt.Sprintf("assertion %q was not evaluated because the request failed: %v", expr, err))
			case err != nil:
				sawError = true
				summary.Message = joinMessage(summary.Message, fmt.Sprintf("assertion %q: %v", expr, err))
			case !ok:
				assertFail++
			default:
				assertPass++
			}
		}

		// Aggregate assertions only see fully collected results. Once the
		// accumulation cap is reached the case is an error rather than a
		// silent partial view.
		if resultsBytes+resultSize(res) > maxAggregateBytes {
			sawError = true
			summary.Message = joinMessage(summary.Message,
				fmt.Sprintf("accumulated results exceed %d bytes; aggregate assertions are not evaluated", maxAggregateBytes))
			break
		}
		results = append(results, res)
		resultsBytes += resultSize(res)
	}

	// Aggregate assertions only see results that were actually collected.
	aggCtx := map[string]any{"results": resultsContext(results)}
	anyRequestFailed := false
	for _, res := range results {
		if res.Error != nil {
			anyRequestFailed = true
			break
		}
	}
	for _, expr := range c.AggregateAssertions {
		ok, err := r.cel.EvalBool(expr, aggCtx)
		switch {
		case err != nil && anyRequestFailed:
			// Same rule as single assertions: a failed request explains the
			// missing fields, so the aggregate is unsatisfied, not broken.
			summary.AggregateAssertionsFailed++
			summary.Message = joinMessage(summary.Message,
				fmt.Sprintf("aggregate assertion %q was not evaluated because a request failed: %v", expr, err))
		case err != nil:
			sawError = true
			summary.Message = joinMessage(summary.Message, fmt.Sprintf("aggregate assertion %q: %v", expr, err))
		case !ok:
			summary.AggregateAssertionsFailed++
		default:
			summary.AggregateAssertionsPassed++
		}
	}

	summary.AssertionsPassed = assertPass
	summary.AssertionsFailed = assertFail
	summary.DurationMs = time.Since(start).Milliseconds()

	switch {
	case sawError:
		summary.Phase = "Error"
	case assertFail > 0 || summary.AggregateAssertionsFailed > 0:
		summary.Phase = "Failed"
	default:
		summary.Phase = "Succeeded"
	}

	return summary
}

func recordResult(summary *protocol.CaseSummary, res protocol.Result) {
	status := -1
	if res.Response != nil {
		status = res.Response.Status
	}
	summary.StatusCounts[fmt.Sprint(status)]++

	if res.Error != nil {
		summary.ErrorKinds[res.Error.Kind]++
	}
}

// resultSize estimates the retained size of one result, used to enforce the
// aggregate accumulation cap.
func resultSize(res protocol.Result) int {
	size := 64
	if res.Response != nil {
		size += len(res.Response.Body) + len(res.Response.JSON)
		for k, v := range res.Response.Headers {
			size += len(k)
			for _, vv := range v {
				size += len(vv)
			}
		}
	}
	if res.Error != nil {
		size += len(res.Error.Message)
	}
	return size
}

// closeIdle releases the idle connections a case's client is holding. The type
// assertion is required: http.Client.Transport may hold a typed nil pointer
// even when it is non-nil as an interface.
func closeIdle(client *http.Client) {
	if client == nil {
		return
	}
	if tr, ok := client.Transport.(*http.Transport); ok && tr != nil {
		tr.CloseIdleConnections()
	}
}

// singleContext is the assertion context for one request. Field names mirror
// the documented shape: response, error, durationMs.
func singleContext(res protocol.Result) map[string]any {
	ctx := map[string]any{
		"durationMs": res.DurationMs,
		"error":      nil,
		"response":   nil,
	}
	if res.Response != nil {
		ctx["response"] = responseContext(res.Response)
	}
	if res.Error != nil {
		ctx["error"] = map[string]any{
			"kind":    res.Error.Kind,
			"message": res.Error.Message,
		}
	}
	return ctx
}

func resultsContext(results []protocol.Result) []any {
	out := make([]any, 0, len(results))
	for _, res := range results {
		out = append(out, singleContext(res))
	}
	return out
}

func responseContext(r *protocol.Response) map[string]any {
	ctx := map[string]any{
		"status":  r.Status,
		"headers": r.Headers,
		"body":    r.Body,
		"json":    nil,
	}
	if len(r.JSON) > 0 {
		var v any
		if err := json.Unmarshal(r.JSON, &v); err == nil {
			ctx["json"] = v
		}
	}
	return ctx
}

func joinMessage(existing, add string) string {
	if existing == "" {
		return truncate(add, 1024)
	}
	return truncate(existing+"; "+add, 1024)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// maxAggregateBytes is the point at which a single case stops accumulating
// per-request results, so aggregate assertions cannot exhaust memory.
const maxAggregateBytes = limits.MaxAggregateResultBytes
