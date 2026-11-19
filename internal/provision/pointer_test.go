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

package provision

import (
	"encoding/json"
	"testing"
)

func TestSetPointerPreservesJSONTypes(t *testing.T) {
	obj := map[string]any{
		"data": map[string]any{"nodePort": ""},
		"spec": map[string]any{
			"ports": []any{map[string]any{"port": 80}},
		},
	}

	if err := SetPointer(obj, "/data/nodePort", "30080"); err != nil {
		t.Fatalf("SetPointer: %v", err)
	}
	if err := SetPointer(obj, "/spec/ports/0/nodePort", json.Number("30081")); err != nil {
		t.Fatalf("SetPointer: %v", err)
	}
	if err := SetPointer(obj, "/spec/replicas", json.Number("3")); err != nil {
		t.Fatalf("SetPointer: %v", err)
	}
	if err := SetPointer(obj, "/spec/enabled", true); err != nil {
		t.Fatalf("SetPointer: %v", err)
	}

	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var round map[string]any
	if err := json.Unmarshal(b, &round); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	spec := round["spec"].(map[string]any)
	if spec["replicas"].(float64) != 3 {
		t.Fatalf("replicas lost its numeric type: %#v", spec["replicas"])
	}
	if spec["enabled"].(bool) != true {
		t.Fatalf("enabled lost its boolean type: %#v", spec["enabled"])
	}
	port := spec["ports"].([]any)[0].(map[string]any)
	if port["nodePort"].(float64) != 30081 {
		t.Fatalf("array element binding failed: %#v", port)
	}
}

func TestSetPointerCreatesIntermediateMaps(t *testing.T) {
	obj := map[string]any{}
	if err := SetPointer(obj, "/a/b/c", "v"); err != nil {
		t.Fatalf("SetPointer: %v", err)
	}
	got, ok := GetPointer(obj, "/a/b/c")
	if !ok || got != "v" {
		t.Fatalf("GetPointer = %v, %v", got, ok)
	}
}

func TestSetPointerRejects(t *testing.T) {
	obj := map[string]any{"spec": map[string]any{"ports": []any{}}}

	cases := map[string]struct {
		path  string
		value any
	}{
		"not a pointer":      {path: "data/x", value: "v"},
		"document root":      {path: "", value: "v"},
		"index out of range": {path: "/spec/ports/5/x", value: "v"},
		"non-numeric index":  {path: "/spec/ports/first", value: "v"},
		"traverse a scalar":  {path: "/spec/scalar/deep", value: "v"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			target := map[string]any{
				"spec": map[string]any{
					"ports":  []any{map[string]any{"port": 80}},
					"scalar": "text",
				},
			}
			if err := SetPointer(target, tc.path, tc.value); err == nil {
				t.Fatalf("expected an error for path %q", tc.path)
			}
		})
	}
	_ = obj
}

func TestPointerEscapes(t *testing.T) {
	obj := map[string]any{}
	if err := SetPointer(obj, "/a~1b", "slash"); err != nil {
		t.Fatalf("SetPointer: %v", err)
	}
	if err := SetPointer(obj, "/c~0d", "tilde"); err != nil {
		t.Fatalf("SetPointer: %v", err)
	}
	if got, _ := GetPointer(obj, "/a~1b"); got != "slash" {
		t.Fatalf("~1 escape lost: %v", got)
	}
	if got, _ := GetPointer(obj, "/c~0d"); got != "tilde" {
		t.Fatalf("~0 escape lost: %v", got)
	}
}

func TestNormalizeJSONRejectsUnserialisable(t *testing.T) {
	if _, err := NormalizeJSON(func() {}); err == nil {
		t.Fatalf("expected an error for a function value")
	}
	v, err := NormalizeJSON(map[string]any{"n": 1})
	if err != nil {
		t.Fatalf("NormalizeJSON: %v", err)
	}
	m := v.(map[string]any)
	if _, ok := m["n"].(json.Number); !ok {
		t.Fatalf("numbers must stay json.Number, got %T", m["n"])
	}
}

func TestSanitizeMessage(t *testing.T) {
	long := ""
	for i := 0; i < 3000; i++ {
		long += "x"
	}
	got := SanitizeMessage(errString(long + "\nsecond line"))
	if len(got) > 2100 {
		t.Fatalf("message was not bounded: %d bytes", len(got))
	}
	if contains(got, "\n") {
		t.Fatalf("message still contains a newline")
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
