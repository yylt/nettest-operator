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

// Package source turns an HTTPSource into a concrete execution round: the run
// configuration, the Job that carries it, and the parsed results.
package source

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
	"github.com/yylt/nettest-operator/internal/provision"
)

// BuildRunConfig validates the cases and resolves every request binding against
// the frozen target outputs.
//
// Bindings are resolved here, once, so that the addresses of a round are fixed
// when the Job is created and cannot move underneath a running test.
func BuildRunConfig(
	celEnv *cel.Env,
	src *nettestv1alpha1.HTTPSource,
	runID, configDigest string,
	outputs map[string]string,
) (*protocol.RunConfig, error) {
	if len(src.Spec.Test.Cases) == 0 {
		return nil, fmt.Errorf("spec.test.cases is empty")
	}
	if len(src.Spec.Test.Cases) > limits.MaxCases {
		return nil, fmt.Errorf("spec.test.cases has %d entries, the maximum is %d",
			len(src.Spec.Test.Cases), limits.MaxCases)
	}

	cfg := &protocol.RunConfig{
		Version:      protocol.Version,
		RunID:        runID,
		SourceUID:    string(src.UID),
		ConfigDigest: configDigest,
		Cases:        make([]protocol.Case, 0, len(src.Spec.Test.Cases)),
	}

	seen := map[string]struct{}{}
	for i, c := range src.Spec.Test.Cases {
		if c.Name == "" {
			return nil, fmt.Errorf("case %d has no name", i)
		}
		if _, dup := seen[c.Name]; dup {
			return nil, fmt.Errorf("duplicate case name %q", c.Name)
		}
		seen[c.Name] = struct{}{}

		if len(c.Assertions) == 0 && len(c.AggregateAssertions) == 0 {
			return nil, fmt.Errorf("case %q declares neither assertions nor aggregateAssertions", c.Name)
		}
		for _, expr := range append(append([]string{}, c.Assertions...), c.AggregateAssertions...) {
			if err := celEnv.Compile(expr); err != nil {
				return nil, fmt.Errorf("case %q: %w", c.Name, err)
			}
		}

		req, err := buildRequest(celEnv, c, outputs)
		if err != nil {
			return nil, fmt.Errorf("case %q: %w", c.Name, err)
		}

		repeat := 1
		var intervalMs int64
		if c.Repeat != nil {
			if c.Repeat.Count > 0 {
				repeat = c.Repeat.Count
			}
			if c.Repeat.Count > limits.MaxRepeatCount {
				return nil, fmt.Errorf("case %q: repeat.count %d exceeds the maximum %d",
					c.Name, c.Repeat.Count, limits.MaxRepeatCount)
			}
			if c.Repeat.Interval != nil {
				intervalMs = c.Repeat.Interval.Milliseconds()
			}
		}

		cfg.Cases = append(cfg.Cases, protocol.Case{
			Name:                c.Name,
			Request:             req,
			RepeatCount:         repeat,
			RepeatIntervalMs:    intervalMs,
			Assertions:          c.Assertions,
			AggregateAssertions: c.AggregateAssertions,
		})
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func buildRequest(celEnv *cel.Env, c nettestv1alpha1.HTTPCase, outputs map[string]string) (protocol.Request, error) {
	req := protocol.Request{
		Method:             strings.ToUpper(strings.TrimSpace(c.Request.Method)),
		URL:                c.Request.URL,
		Headers:            c.Request.Headers,
		Body:               c.Request.Body,
		InsecureSkipVerify: c.Request.InsecureSkipVerify,
		FollowRedirects:    c.Request.FollowRedirects,
		ParseJSON:          c.Request.ParseJSON,
		TimeoutMs:          limits.DefaultRequestTimeout.Milliseconds(),
	}
	if req.Method == "" {
		req.Method = "GET"
	}

	if c.Request.JSON != nil && len(c.Request.JSON.Raw) > 0 {
		if req.Body != "" {
			return protocol.Request{}, fmt.Errorf("request sets both body and json")
		}
		req.JSON = c.Request.JSON.Raw
	}
	if len(req.Body) > limits.MaxRequestBodyBytes {
		return protocol.Request{}, fmt.Errorf("request body exceeds %d bytes", limits.MaxRequestBodyBytes)
	}

	if c.Request.Timeout != nil {
		d := c.Request.Timeout.Duration
		if d <= 0 || d > limits.MaxRequestTimeout {
			return protocol.Request{}, fmt.Errorf("request.timeout must be positive and at most %s", limits.MaxRequestTimeout)
		}
		req.TimeoutMs = d.Milliseconds()
	}

	if c.Request.ConnectTo != nil {
		req.ConnectToHost = c.Request.ConnectTo.Host
		req.ConnectToPort = c.Request.ConnectTo.Port
	}

	if len(c.Request.Query) > 0 {
		u, err := url.Parse(req.URL)
		if err != nil {
			return protocol.Request{}, fmt.Errorf("parse url: %w", err)
		}
		q := u.Query()
		for k, vs := range c.Request.Query {
			for _, v := range vs {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
		req.URL = u.String()
	}

	// Bindings are evaluated against the target outputs snapshot only: an
	// expression cannot reach into a cluster from here.
	if len(c.Request.Bindings) > 0 {
		decoded, err := bindingsIntoRequest(celEnv, c.Request, outputs)
		if err != nil {
			return protocol.Request{}, err
		}
		req = decoded
	}

	return req, nil
}

// bindingsIntoRequest applies the case bindings to a generic JSON view of the
// request and decodes the result back into the executor request type.
//
// Going through JSON keeps one implementation of JSON Pointer typing rather than
// a second, hand-written set of per-field assignees.
func bindingsIntoRequest(celEnv *cel.Env, spec nettestv1alpha1.HTTPRequest, outputs map[string]string) (protocol.Request, error) {
	base := map[string]any{
		"method":             spec.Method,
		"url":                spec.URL,
		"headers":            headerMap(spec.Headers),
		"body":               spec.Body,
		"timeoutMs":          limits.DefaultRequestTimeout.Milliseconds(),
		"insecureSkipVerify": spec.InsecureSkipVerify,
		"followRedirects":    spec.FollowRedirects,
		"parseJSON":          spec.ParseJSON,
	}
	if spec.ConnectTo != nil {
		base["connectTo"] = map[string]any{"host": spec.ConnectTo.Host, "port": spec.ConnectTo.Port}
	}
	if spec.Timeout != nil {
		base["timeoutMs"] = spec.Timeout.Duration.Milliseconds()
	}

	outputsCtx := map[string]any{}
	for k, v := range outputs {
		outputsCtx[k] = v
	}
	vars := map[string]any{
		"target":  map[string]any{"outputs": outputsCtx},
		"outputs": outputsCtx,
	}

	for _, b := range spec.Bindings {
		val, err := celEnv.Eval(b.Expression, vars)
		if err != nil {
			return protocol.Request{}, fmt.Errorf("binding %s: %w", b.Path, err)
		}
		norm, err := provision.NormalizeJSON(val)
		if err != nil {
			return protocol.Request{}, fmt.Errorf("binding %s: %w", b.Path, err)
		}
		if err := provision.SetPointer(base, b.Path, norm); err != nil {
			return protocol.Request{}, fmt.Errorf("binding %s: %w", b.Path, err)
		}
	}

	raw, err := json.Marshal(base)
	if err != nil {
		return protocol.Request{}, err
	}
	var out struct {
		Method             string              `json:"method"`
		URL                string              `json:"url"`
		Headers            map[string][]string `json:"headers"`
		Body               string              `json:"body"`
		TimeoutMs          int64               `json:"timeoutMs"`
		InsecureSkipVerify bool                `json:"insecureSkipVerify"`
		FollowRedirects    bool                `json:"followRedirects"`
		ParseJSON          bool                `json:"parseJSON"`
		ConnectTo          *struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		} `json:"connectTo"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return protocol.Request{}, fmt.Errorf("bindings produced an invalid request: %w", err)
	}

	req := protocol.Request{
		Method:             strings.ToUpper(strings.TrimSpace(out.Method)),
		URL:                out.URL,
		Headers:            out.Headers,
		Body:               out.Body,
		TimeoutMs:          out.TimeoutMs,
		InsecureSkipVerify: out.InsecureSkipVerify,
		FollowRedirects:    out.FollowRedirects,
		ParseJSON:          out.ParseJSON,
	}
	if req.Method == "" {
		req.Method = "GET"
	}
	if out.ConnectTo != nil {
		req.ConnectToHost = out.ConnectTo.Host
		req.ConnectToPort = out.ConnectTo.Port
	}
	return req, nil
}

func headerMap(in map[string][]string) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		vals := make([]any, 0, len(v))
		for _, vv := range v {
			vals = append(vals, vv)
		}
		out[k] = vals
	}
	return out
}

// DigestInput is the part of a source that decides whether a run is warranted.
//
// historyLimit and retention are deliberately excluded: changing them must not
// start a test.
func DigestInput(src *nettestv1alpha1.HTTPSource) any {
	return struct {
		Test     nettestv1alpha1.HTTPTestSpec `json:"test"`
		RunToken string                       `json:"runToken"`
	}{
		Test:     src.Spec.Test,
		RunToken: src.Spec.RunToken,
	}
}

// EnvironmentDigestInput is the immutable part of a source.
func EnvironmentDigestInput(src *nettestv1alpha1.HTTPSource) any {
	return src.Spec.Environment
}

var _ = metav1.Now
