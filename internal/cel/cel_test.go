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

package cel

import (
	"testing"
)

func newEnv(t *testing.T) *Env {
	t.Helper()
	env, err := NewEnv()
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	return env
}

func TestEvalBoolOnObjects(t *testing.T) {
	env := newEnv(t)

	pods := []any{
		map[string]any{
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True"},
				},
			},
		},
	}

	expr := `objects.all(p,
	  has(p.status.conditions) &&
	  p.status.conditions.exists(c, c.type == 'Ready' && c.status == 'True'))`

	ok, err := env.EvalBool(expr, map[string]any{"objects": pods})
	if err != nil {
		t.Fatalf("EvalBool: %v", err)
	}
	if !ok {
		t.Fatalf("readiness expression should be true")
	}
}

func TestEvalOnResourcesAndIndexing(t *testing.T) {
	env := newEnv(t)

	resources := map[string]any{
		"service": map[string]any{
			"spec": map[string]any{
				"ports": []any{map[string]any{"port": 80, "nodePort": 30080}},
			},
		},
	}

	got, err := env.Eval("string(resources.service.spec.ports[0].nodePort)",
		map[string]any{"resources": resources})
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	if got != "30080" {
		t.Fatalf("got %#v, want %q", got, "30080")
	}
}

func TestEvalFilterAndSize(t *testing.T) {
	env := newEnv(t)

	results := []any{
		map[string]any{"response": map[string]any{"status": 200}, "error": nil},
		map[string]any{"response": map[string]any{"status": 429}, "error": nil},
		map[string]any{"response": map[string]any{"status": 429}, "error": nil},
	}

	ok, err := env.EvalBool("results.filter(r, r.response.status == 429).size() == 2",
		map[string]any{"results": results})
	if err != nil {
		t.Fatalf("EvalBool: %v", err)
	}
	if !ok {
		t.Fatalf("filter/size expression should be true")
	}
}

func TestCompileRejectsUnknownVariables(t *testing.T) {
	env := newEnv(t)

	if err := env.Compile("resources.a == 1"); err != nil {
		t.Fatalf("declared variable was rejected: %v", err)
	}
	if err := env.Compile("undeclaredVar.field == 1"); err == nil {
		t.Fatalf("an undeclared variable was accepted")
	}
	if err := env.Compile("((("); err == nil {
		t.Fatalf("a syntax error was accepted")
	}
}

func TestEvalBoolRequiresABoolean(t *testing.T) {
	env := newEnv(t)

	if _, err := env.EvalBool("'a string'", map[string]any{}); err == nil {
		t.Fatalf("a non-boolean result was accepted")
	}
}

func TestEvalResultIsJSONFriendly(t *testing.T) {
	env := newEnv(t)

	got, err := env.Eval("resources.deploy.spec.replicas",
		map[string]any{"resources": map[string]any{
			"deploy": map[string]any{"spec": map[string]any{"replicas": 3}},
		}})
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	if got != int64(3) {
		t.Fatalf("got %#v (%T), want int64(3)", got, got)
	}
}

func TestConcurrentEvalIsSafe(t *testing.T) {
	env := newEnv(t)
	done := make(chan struct{})

	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 50; j++ {
				if _, err := env.EvalBool("response.status == 200",
					map[string]any{"response": map[string]any{"status": 200}}); err != nil {
					t.Errorf("EvalBool: %v", err)
					return
				}
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}
