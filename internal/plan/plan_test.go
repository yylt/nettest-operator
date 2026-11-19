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

package plan

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/cel"
)

func manifest(t *testing.T, yaml string) runtime.RawExtension {
	t.Helper()
	// The API stores manifests as JSON; raw YAML is converted by the API server
	// before it reaches the type, so tests use JSON directly.
	return runtime.RawExtension{Raw: []byte(yaml)}
}

func deployment(id string, dependsOn ...string) nettestv1alpha1.ResourceTemplate {
	return nettestv1alpha1.ResourceTemplate{
		ID:        id,
		DependsOn: dependsOn,
		Manifest: runtime.RawExtension{Raw: []byte(
			`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"` + id + `"},"spec":{"replicas":1}}`)},
	}
}

func newEnv(t *testing.T) *cel.Env {
	t.Helper()
	env, err := cel.NewEnv()
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	return env
}

func TestBuildOrdersDependenciesFirst(t *testing.T) {
	// Declaration order deliberately puts the dependent first.
	resources := []nettestv1alpha1.ResourceTemplate{
		deployment("service", "backend"),
		deployment("backend"),
		deployment("config", "service"),
	}

	p, err := Build(newEnv(t), resources)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	got := p.IDSet()
	want := []string{"backend", "service", "config"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestBuildIsDeterministicForIndependentResources(t *testing.T) {
	resources := []nettestv1alpha1.ResourceTemplate{
		deployment("a"),
		deployment("b"),
		deployment("c"),
	}

	first, err := Build(newEnv(t), resources)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for i := 0; i < 5; i++ {
		again, err := Build(newEnv(t), resources)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if strings.Join(again.IDSet(), ",") != strings.Join(first.IDSet(), ",") {
			t.Fatalf("order is not stable: %v vs %v", again.IDSet(), first.IDSet())
		}
	}
}

func TestBuildRejects(t *testing.T) {
	withManifest := func(id string, raw string) nettestv1alpha1.ResourceTemplate {
		return nettestv1alpha1.ResourceTemplate{ID: id, Manifest: manifest(t, raw)}
	}

	cases := map[string][]nettestv1alpha1.ResourceTemplate{
		"duplicate id": {
			deployment("dup"),
			deployment("dup"),
		},
		"dependency cycle": {
			deployment("a", "b"),
			deployment("b", "a"),
		},
		"self dependency": {
			deployment("a", "a"),
		},
		"unknown dependency": {
			deployment("a", "nope"),
		},
		"namespace as a resource": {
			withManifest("ns", `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"x"}}`),
		},
		"cluster scoped kind": {
			withManifest("crd", `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"x.example.io"}}`),
		},
		"gatewayclass": {
			withManifest("gc", `{"apiVersion":"gateway.networking.k8s.io/v1","kind":"GatewayClass","metadata":{"name":"x"}}`),
		},
		"missing name": {
			withManifest("noname", `{"apiVersion":"v1","kind":"ConfigMap"}`),
		},
		"explicit namespace": {
			withManifest("ns", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"c","namespace":"other"}}`),
		},
		"missing kind": {
			withManifest("nokind", `{"apiVersion":"v1","metadata":{"name":"c"}}`),
		},
		"reserved annotation": {
			withManifest("res", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"c","annotations":{"nettest.io/managed-by":"someone"}}}`),
		},
		"binding to identity field": {
			{
				ID:       "b",
				Manifest: manifest(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"c"}}`),
				Bindings: []nettestv1alpha1.Binding{{Path: "/metadata/name", Expression: "'x'"}},
			},
		},
		"binding path is not a pointer": {
			{
				ID:       "b",
				Manifest: manifest(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"c"}}`),
				Bindings: []nettestv1alpha1.Binding{{Path: "data/x", Expression: "'x'"}},
			},
		},
		"binding expression does not compile": {
			{
				ID:       "b",
				Manifest: manifest(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"c"}}`),
				Bindings: []nettestv1alpha1.Binding{{Path: "/data/x", Expression: "this is not cel"}},
			},
		},
		"binding references an unknown variable": {
			{
				ID:       "b",
				Manifest: manifest(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"c"}}`),
				Bindings: []nettestv1alpha1.Binding{{Path: "/data/x", Expression: "nope.field"}},
			},
		},
		"readyWhen does not compile": {
			{
				ID:        "b",
				Manifest:  manifest(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"c"}}`),
				ReadyWhen: "(((",
			},
		},
		"empty manifest": {
			{ID: "b"},
		},
	}

	for name, resources := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Build(newEnv(t), resources); err == nil {
				t.Fatalf("expected an error")
			}
		})
	}
}

func TestBuildAcceptsValidBindingAndReadiness(t *testing.T) {
	resources := []nettestv1alpha1.ResourceTemplate{
		{
			ID:        "svc",
			Manifest:  manifest(t, `{"apiVersion":"v1","kind":"Service","metadata":{"name":"backend"},"spec":{"type":"NodePort","ports":[{"port":80,"nodePort":30080}]}}`),
			ReadyWhen: "has(object.spec.ports) && object.spec.ports.size() > 0",
		},
		{
			ID:        "cm",
			DependsOn: []string{"svc"},
			Manifest:  manifest(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"discovered"},"data":{"nodePort":""}}`),
			Bindings: []nettestv1alpha1.Binding{{
				Path:       "/data/nodePort",
				Expression: "string(resources.svc.spec.ports[0].nodePort)",
			}},
		},
	}

	p, err := Build(newEnv(t), resources)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(p.Steps) != 2 {
		t.Fatalf("got %d steps, want 2", len(p.Steps))
	}
	if p.Steps[0].GVK.Kind != "Service" || p.Steps[0].GVK.Version != "v1" || p.Steps[0].GVK.Group != "" {
		t.Fatalf("unexpected GVK for a core object: %+v", p.Steps[0].GVK)
	}
	if _, ok := p.ByID["cm"]; !ok {
		t.Fatalf("ByID is missing the config map")
	}
}

func TestBuildOnEmptyResources(t *testing.T) {
	p, err := Build(newEnv(t), nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(p.Steps) != 0 {
		t.Fatalf("got %d steps, want 0", len(p.Steps))
	}
}

func TestParseAPIVersion(t *testing.T) {
	if gv, err := parseAPIVersion("v1"); err != nil || gv.Group != "" || gv.Version != "v1" {
		t.Fatalf("core: %+v %v", gv, err)
	}
	if gv, err := parseAPIVersion("gateway.networking.k8s.io/v1"); err != nil ||
		gv.Group != "gateway.networking.k8s.io" || gv.Version != "v1" {
		t.Fatalf("grouped: %+v %v", gv, err)
	}
	for _, bad := range []string{"", "/v1", "a/", "a/b/c"} {
		if _, err := parseAPIVersion(bad); err == nil {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
}

var _ = metav1.Now
