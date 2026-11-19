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

// Package cel evaluates the user-supplied CEL expressions used for field
// bindings, readiness checks, target outputs and response assertions.
//
// It depends only on cel-go so that the HTTP executor can use it without
// pulling in controller-runtime.
package cel

import (
	"fmt"
	"reflect"
	"sync"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
)

// Declared variables, one per expression context described in the design
// document. All are dynamic: the operator does not statically know the shape of
// arbitrary cluster objects, so type errors surface at evaluation time with a
// message naming the failing expression.
const (
	VarResources    = "resources"
	VarObservations = "observations"
	VarObjects      = "objects"
	VarObject       = "object"
	VarOutputs      = "outputs"
	VarTarget       = "target"
	VarResponse     = "response"
	VarError        = "error"
	VarDurationMs   = "durationMs"
	VarResults      = "results"
	VarRequest      = "request"
)

var declaredVars = []string{
	VarResources,
	VarObservations,
	VarObjects,
	VarObject,
	VarOutputs,
	VarTarget,
	VarResponse,
	VarError,
	VarDurationMs,
	VarResults,
	VarRequest,
}

// Env compiles and evaluates CEL expressions against a shared environment.
// A single Env is safe for concurrent use.
type Env struct {
	env *cel.Env

	mu    sync.Mutex
	cache map[string]cel.Program
}

// NewEnv builds the expression environment.
func NewEnv() (*Env, error) {
	opts := make([]cel.EnvOption, 0, len(declaredVars))
	for _, v := range declaredVars {
		opts = append(opts, cel.Variable(v, cel.DynType))
	}
	env, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, fmt.Errorf("build CEL environment: %w", err)
	}
	return &Env{env: env, cache: map[string]cel.Program{}}, nil
}

// Compile reports whether expr is syntactically valid and only references
// declared variables. It is used to reject bad expressions when a template is
// admitted, instead of only failing during reconciliation.
func (e *Env) Compile(expr string) error {
	_, err := e.program(expr)
	return err
}

func (e *Env) program(expr string) (cel.Program, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if p, ok := e.cache[expr]; ok {
		return p, nil
	}
	ast, issues := e.env.Compile(expr)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("compile %q: %w", expr, issues.Err())
	}
	prg, err := e.env.Program(ast)
	if err != nil {
		return nil, fmt.Errorf("build program for %q: %w", expr, err)
	}
	e.cache[expr] = prg
	return prg, nil
}

// Eval evaluates expr with vars as the activation.
func (e *Env) Eval(expr string, vars map[string]any) (any, error) {
	prg, err := e.program(expr)
	if err != nil {
		return nil, err
	}
	out, _, err := prg.Eval(vars)
	if err != nil {
		return nil, fmt.Errorf("evaluate %q: %w", expr, err)
	}
	return toGo(out)
}

// EvalBool evaluates expr and requires a boolean result.
func (e *Env) EvalBool(expr string, vars map[string]any) (bool, error) {
	v, err := e.Eval(expr, vars)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("expression %q returned %T, want bool", expr, v)
	}
	return b, nil
}

// toGo converts a CEL value into plain Go JSON-compatible values so that
// results can be written into a Kubernetes status or a JSON config file.
func toGo(v ref.Val) (any, error) {
	switch t := v.(type) {
	case types.Bool, types.String, types.Bytes, types.Double, types.Int, types.Uint:
		return t.Value(), nil
	case types.Null:
		return nil, nil
	case types.Duration:
		return t.Value(), nil
	case types.Timestamp:
		return t.Value(), nil
	}

	native, err := v.ConvertToNative(anyType)
	if err != nil {
		return nil, fmt.Errorf("convert CEL value %v: %w", v.Type(), err)
	}
	return normalize(native), nil
}

// anyType lets ConvertToNative produce plain Go maps, slices and scalars.
var anyType = reflect.TypeOf((*any)(nil)).Elem()

func normalize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = normalize(vv)
		}
		return out
	case map[ref.Val]ref.Val:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[fmt.Sprint(k.Value())] = normalize(vv.Value())
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			out[i] = normalize(vv)
		}
		return out
	default:
		return v
	}
}
