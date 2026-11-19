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
	"bufio"
	"fmt"
	"strings"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
)

// ParseResults turns executor stdout into a recorded round.
//
// The operator validates the run id, source UID, config digest and record
// sequence rather than trusting arbitrary stdout: a truncated, reordered or
// foreign log must not be accepted as a verdict. Only the executor container's
// log is read, and the exit code never substitutes for the result protocol.
func ParseResults(logText string, cfg *protocol.RunConfig) (status nettestv1alpha1.RunStatus, err error) {
	status = nettestv1alpha1.RunStatus{
		RunID:        cfg.RunID,
		ConfigDigest: cfg.ConfigDigest,
	}

	var (
		seq           int
		caseSummaries []protocol.CaseSummary
		final         *protocol.RunSummary
		sawAny        bool
	)

	// Completed cases stay readable even when the round cannot be completed:
	// a crash after the last case but before the final record must not discard
	// what the executor already reported.
	defer func() {
		status.Cases = toCaseResults(caseSummaries)
	}()

	if strings.TrimSpace(logText) == "" {
		return status, fmt.Errorf("%w: no executor log was available", ErrResultsUnavailable)
	}

	scanner := bufio.NewScanner(strings.NewReader(logText))
	scanner.Buffer(make([]byte, 0, 64*1024), limits.MaxResultLineBytes+1)

	for scanner.Scan() {
		line := scanner.Text()
		if len(line) > limits.MaxResultLineBytes {
			return status, fmt.Errorf("%w: a result line exceeds %d bytes",
				ErrResultsTooLarge, limits.MaxResultLineBytes)
		}

		rec, ok, err := protocol.ParseRecord(line)
		if err != nil {
			return status, fmt.Errorf("%w: %v", ErrProtocolInvalid, err)
		}
		if !ok {
			// Ordinary diagnostic output shares the stream and is ignored, but
			// result-shaped lines are never trusted unless well formed.
			if strings.Contains(line, protocol.ResultPrefix) {
				return status, fmt.Errorf("%w: malformed result record", ErrProtocolInvalid)
			}
			continue
		}
		sawAny = true

		switch {
		case rec.Version != protocol.Version:
			return status, fmt.Errorf("%w: record version %q, want %q",
				ErrProtocolInvalid, rec.Version, protocol.Version)
		case rec.RunID != cfg.RunID:
			return status, fmt.Errorf("%w: record runID %q, want %q", ErrProtocolInvalid, rec.RunID, cfg.RunID)
		case rec.SourceUID != cfg.SourceUID:
			return status, fmt.Errorf("%w: record sourceUID %q, want %q",
				ErrProtocolInvalid, rec.SourceUID, cfg.SourceUID)
		case rec.ConfigDigest != cfg.ConfigDigest:
			return status, fmt.Errorf("%w: record config digest %q, want %q",
				ErrProtocolInvalid, rec.ConfigDigest, cfg.ConfigDigest)
		}

		if rec.Seq != seq+1 {
			return status, fmt.Errorf("%w: record sequence jumped from %d to %d",
				ErrProtocolInvalid, seq, rec.Seq)
		}
		seq = rec.Seq

		switch rec.Type {
		case protocol.RecordCaseCompleted:
			if rec.Case == nil {
				return status, fmt.Errorf("%w: caseCompleted record without a case", ErrProtocolInvalid)
			}
			caseSummaries = append(caseSummaries, *rec.Case)
		case protocol.RecordRunCompleted:
			if rec.Run == nil {
				return status, fmt.Errorf("%w: runCompleted record without a run", ErrProtocolInvalid)
			}
			if final != nil {
				return status, fmt.Errorf("%w: more than one runCompleted record", ErrProtocolInvalid)
			}
			run := *rec.Run
			final = &run
		default:
			return status, fmt.Errorf("%w: unknown record type %q", ErrProtocolInvalid, rec.Type)
		}
	}
	if err := scanner.Err(); err != nil {
		return status, fmt.Errorf("%w: %v", ErrResultsTooLarge, err)
	}

	if !sawAny {
		return status, fmt.Errorf("%w: the executor log holds no result record", ErrResultsUnavailable)
	}
	if final == nil {
		// Partial results are still worth reporting, but the round cannot be
		// called complete without the final record.
		return status, fmt.Errorf("%w: the final run record is missing (records seen: %d)", ErrProtocolInvalid, seq)
	}

	status.Phase = nettestv1alpha1.RunPhase(final.Phase)
	status.Message = final.Message
	// The final record carries the authoritative summaries, so it wins over the
	// per-case records collected along the way.
	if len(final.Cases) > 0 {
		caseSummaries = final.Cases
	}
	return status, nil
}

func toCaseResults(summaries []protocol.CaseSummary) []nettestv1alpha1.CaseResult {
	if len(summaries) == 0 {
		return nil
	}
	out := make([]nettestv1alpha1.CaseResult, 0, len(summaries))
	for _, c := range summaries {
		out = append(out, toCaseResult(c))
	}
	return out
}

func toCaseResult(c protocol.CaseSummary) nettestv1alpha1.CaseResult {
	return nettestv1alpha1.CaseResult{
		Name:                      c.Name,
		Phase:                     nettestv1alpha1.CasePhase(c.Phase),
		RequestCount:              c.RequestCount,
		StatusCounts:              c.StatusCounts,
		AssertionsPassed:          c.AssertionsPassed,
		AssertionsFailed:          c.AssertionsFailed,
		AggregateAssertionsPassed: c.AggregateAssertionsPassed,
		AggregateAssertionsFailed: c.AggregateAssertionsFailed,
		DurationMs:                c.DurationMs,
		ErrorKinds:                c.ErrorKinds,
		Message:                   c.Message,
	}
}
