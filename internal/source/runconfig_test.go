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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/protocol"
)

func testSource(cases ...nettestv1alpha1.HTTPCase) *nettestv1alpha1.HTTPSource {
	historyLimit := 3
	return &nettestv1alpha1.HTTPSource{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "src",
			Namespace: "network-tests",
			UID:       types.UID("uid-source"),
		},
		Spec: nettestv1alpha1.HTTPSourceSpec{
			Environment: nettestv1alpha1.HTTPSourceEnvironment{
				Connection: nettestv1alpha1.ConnectionReference{Name: "source-kubeconfig"},
				Namespace:  nettestv1alpha1.NamespaceSpec{Name: "nettest-src", Mode: nettestv1alpha1.NamespaceCreate},
			},
			Test: nettestv1alpha1.HTTPTestSpec{
				TargetRef: nettestv1alpha1.LocalObjectReference{Name: "target"},
				Cases:     cases,
			},
			HistoryLimit: &historyLimit,
		},
	}
}

func basicCase() nettestv1alpha1.HTTPCase {
	return nettestv1alpha1.HTTPCase{
		Name: "basic",
		Request: nettestv1alpha1.HTTPRequest{
			URL: "https://placeholder.invalid/backend",
			Bindings: []nettestv1alpha1.Binding{
				{Path: "/url", Expression: "'https://' + target.outputs.hostname + '/backend'"},
				{Path: "/connectTo/host", Expression: "target.outputs.vip"},
				{Path: "/connectTo/port", Expression: "int(target.outputs.port)"},
			},
		},
		Assertions: []string{"error == null && response.status == 200"},
	}
}

func TestBuildRunConfigResolvesBindings(t *testing.T) {
	env, err := cel.NewEnv()
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}

	src := testSource(basicCase())
	outputs := map[string]string{"hostname": "api.example.test", "vip": "192.0.2.10", "port": "443"}

	cfg, err := BuildRunConfig(env, src, "run-1", "digest-1", outputs)
	if err != nil {
		t.Fatalf("BuildRunConfig: %v", err)
	}

	req := cfg.Cases[0].Request
	if req.URL != "https://api.example.test/backend" {
		t.Fatalf("url = %q", req.URL)
	}
	if req.ConnectToHost != "192.0.2.10" {
		t.Fatalf("connectToHost = %q", req.ConnectToHost)
	}
	if req.ConnectToPort != 443 {
		t.Fatalf("connectToPort = %d", req.ConnectToPort)
	}
	if req.Method != "GET" {
		t.Fatalf("method = %q, want GET", req.Method)
	}
	if cfg.Version != protocol.Version || cfg.RunID != "run-1" || cfg.SourceUID != "uid-source" {
		t.Fatalf("unexpected header fields: %+v", cfg)
	}
}

func TestBuildRunConfigRejects(t *testing.T) {
	env, err := cel.NewEnv()
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	outputs := map[string]string{"hostname": "h", "vip": "10.0.0.1", "port": "443"}

	cases := map[string]func(*nettestv1alpha1.HTTPSource){
		"no cases": func(s *nettestv1alpha1.HTTPSource) { s.Spec.Test.Cases = nil },
		"missing name": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase()}
			s.Spec.Test.Cases[0].Name = ""
		},
		"duplicate name": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase(), basicCase()}
		},
		"no assertions": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase()}
			s.Spec.Test.Cases[0].Assertions = nil
		},
		"bad assertion expression": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase()}
			s.Spec.Test.Cases[0].Assertions = []string{"((("}
		},
		"repeat over the cap": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase()}
			s.Spec.Test.Cases[0].Repeat = &nettestv1alpha1.RepeatSpec{Count: 1000}
		},
		"request timeout over the cap": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase()}
			s.Spec.Test.Cases[0].Request.Timeout = &metav1.Duration{Duration: 10 * minutes}
		},
		"body and json together": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase()}
			s.Spec.Test.Cases[0].Request.Body = "x"
			raw := runtimeRaw(`{"a":1}`)
			s.Spec.Test.Cases[0].Request.JSON = &raw
		},
		"binding to an unknown output": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase()}
			s.Spec.Test.Cases[0].Request.Bindings = []nettestv1alpha1.Binding{
				{Path: "/url", Expression: "target.outputs.nope"},
			}
		},
		"binding to an identity field": func(s *nettestv1alpha1.HTTPSource) {
			s.Spec.Test.Cases = []nettestv1alpha1.HTTPCase{basicCase()}
			s.Spec.Test.Cases[0].Request.Bindings = []nettestv1alpha1.Binding{
				{Path: "/method", Expression: "nope()"},
			}
		},
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			src := testSource(basicCase())
			mutate(src)
			if _, err := BuildRunConfig(env, src, "run-1", "d", outputs); err == nil {
				t.Fatalf("expected an error")
			}
		})
	}
}

func TestBuildRunConfigRejectsMoreThanMaxCases(t *testing.T) {
	env, err := cel.NewEnv()
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	var cases []nettestv1alpha1.HTTPCase
	for i := 0; i < 51; i++ {
		c := basicCase()
		c.Name = "case-" + strings.Repeat("x", 1) + string(rune('a'+i%26)) + string(rune('0'+i/26))
		cases = append(cases, c)
	}
	src := testSource(cases...)
	if _, err := BuildRunConfig(env, src, "run-1", "d", nil); err == nil {
		t.Fatalf("expected an error for more than 50 cases")
	}
}

func TestDigestInputIgnoresHistoryAndRetention(t *testing.T) {
	src := testSource(basicCase())
	before := DigestInput(src)

	// Changing historyLimit or retention must not start a run.
	src.Spec.HistoryLimit = ptr(7)
	ttl := nettestv1alpha1.TTLDuration("48h")
	src.Spec.Retention = &nettestv1alpha1.HTTPSourceRetention{ExecutionResourcesTTL: &ttl}
	after := DigestInput(src)

	if !equalJSON(t, before, after) {
		t.Fatalf("digest input changed when only history/retention changed")
	}

	// Changing runToken must start a run.
	src.Spec.RunToken = "2"
	if equalJSON(t, before, DigestInput(src)) {
		t.Fatalf("digest input did not change when runToken changed")
	}
}

func ptr[T any](v T) *T { return &v }
