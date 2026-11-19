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

import "errors"

// Result-parsing failures. Each maps to a distinct status reason so that an
// operator restart, a lost Pod and a malformed protocol are distinguishable.
var (
	// ErrResultsUnavailable means the executor produced no readable log at all.
	ErrResultsUnavailable = errors.New("execution results are unavailable")

	// ErrProtocolInvalid means the log exists but violates the result protocol.
	ErrProtocolInvalid = errors.New("execution result protocol is invalid")

	// ErrResultsTooLarge means a record or the accumulated log exceeded the cap.
	ErrResultsTooLarge = errors.New("execution results exceed the size limit")
)
