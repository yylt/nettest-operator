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

package limits

import (
	"testing"
	"time"
)

func TestParseTTL(t *testing.T) {
	cases := []struct {
		in        string
		want      time.Duration
		permanent bool
		wantErr   bool
	}{
		{in: "0s", permanent: true},
		{in: "24h", want: 24 * time.Hour},
		{in: "1h30m", want: 90 * time.Minute},
		// A negative value never reaches ParseTTL: the CRD pattern rejects it.
		// If it somehow does, it must be an error rather than "expire now".
		{in: "-5s", wantErr: true},
		{in: "garbage", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, permanent, err := ParseTTL(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error for %q", tc.in)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseTTL(%q): %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("ParseTTL(%q) = %v, want %v", tc.in, got, tc.want)
			}
			if permanent != tc.permanent {
				t.Fatalf("ParseTTL(%q) permanent = %v, want %v", tc.in, permanent, tc.permanent)
			}
		})
	}
}

func TestDefaultsAreWithinTheirCaps(t *testing.T) {
	if DefaultRequestTimeout > MaxRequestTimeout {
		t.Fatalf("the default request timeout exceeds its cap")
	}
	if DefaultHistoryLimit > MaxHistoryLimit {
		t.Fatalf("the default history limit exceeds its cap")
	}
	if DefaultExecutionTimeout > MaxExecutionTimeout {
		t.Fatalf("the default execution timeout exceeds its cap")
	}
}
