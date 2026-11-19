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

// Package limits holds every hard cap and default used by the operator and the
// HTTP executor. Keeping them in one place is deliberate: the design document
// left these values open for review, so they must be auditable as a single set.
package limits

import "time"

const (
	// MaxResponseBodyBytes caps how much of a single HTTP response body is read.
	// A body over the cap fails the request with error.kind=responseTooLarge; the
	// body is never truncated and then asserted on.
	MaxResponseBodyBytes = 1 << 20 // 1 MiB

	// MaxRepeatCount caps spec.test.cases[].repeat.count.
	MaxRepeatCount = 100

	// MaxCases caps len(spec.test.cases).
	MaxCases = 50

	// MaxAggregateResultBytes caps the accumulated per-request result memory a
	// single case may hold before its aggregate assertions run.
	MaxAggregateResultBytes = 16 << 20 // 16 MiB

	// MaxResultLineBytes caps one NETTEST_RESULT line read from executor logs.
	// An over-long line is rejected, never truncated.
	MaxResultLineBytes = 64 << 10 // 64 KiB

	// MaxStatusBytes caps the serialized size of an object's status. The
	// operator trims the oldest history entries first, then reports a condition.
	MaxStatusBytes = 256 << 10 // 256 KiB

	// MaxHistoryLimit caps spec.historyLimit.
	MaxHistoryLimit = 20

	// MaxRequestBodyBytes caps a request body configured in a test case.
	MaxRequestBodyBytes = 1 << 20 // 1 MiB

	// MaxStatusMessageBytes caps a single diagnostic message copied into
	// status.
	MaxStatusMessageBytes = 2 << 10 // 2 KiB
)

const (
	// DefaultHistoryLimit is the default spec.historyLimit.
	DefaultHistoryLimit = 3

	// DefaultRequestTimeout is the default per-request timeout.
	DefaultRequestTimeout = 10 * time.Second

	// MaxRequestTimeout caps spec.test.cases[].request.timeout.
	MaxRequestTimeout = 60 * time.Second

	// DefaultConnectTimeout is the dial timeout used independently of the
	// per-request timeout so that connect failures are distinguishable from
	// overall request timeouts.
	DefaultConnectTimeout = 10 * time.Second

	// DefaultPrepareTimeout is the default spec.test.prepareTimeout.
	DefaultPrepareTimeout = 5 * time.Minute

	// DefaultExecutionTimeout is the default spec.test.executionTimeout.
	DefaultExecutionTimeout = 10 * time.Minute

	// MaxExecutionTimeout caps spec.test.executionTimeout.
	MaxExecutionTimeout = time.Hour

	// DefaultExecutionResourcesTTL is the default
	// spec.retention.executionResourcesTTL.
	DefaultExecutionResourcesTTL = 24 * time.Hour
)

// RedirectLimit is the maximum number of redirects followed when
// followRedirects is enabled. Exceeding it yields error.kind=tooManyRedirects.
const RedirectLimit = 5

// TTLPermanent is the literal spec.retention.executionResourcesTTL value that
// means "keep execution resources forever". The zero duration cannot express
// this because an omitted field already means DefaultExecutionResourcesTTL.
const TTLPermanent = "0s"

// ParseTTL interprets a spec.retention.executionResourcesTTL value.
//
// It returns permanent=true for TTLPermanent. A negative value never reaches
// here: the CRD schema pattern rejects it at admission, so this function only
// has to handle well-formed input.
func ParseTTL(s string) (d time.Duration, permanent bool, err error) {
	if s == TTLPermanent {
		return 0, true, nil
	}
	d, err = time.ParseDuration(s)
	if err != nil {
		return 0, false, err
	}
	if d < 0 {
		return 0, false, errNegativeTTL{s}
	}
	return d, false, nil
}

type errNegativeTTL struct{ s string }

func (e errNegativeTTL) Error() string {
	return "executionResourcesTTL must not be negative: " + e.s
}

// MaxExecutorLogBytes caps the total executor log read from a Pod. The log is
// read once at the terminal state, so the cap is on the whole stream rather
// than a single line.
const MaxExecutorLogBytes = 8 << 20 // 8 MiB
