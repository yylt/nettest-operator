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

// Package plan turns a TestTarget's resource templates into a creation order
// and validates everything that can be checked before touching a cluster.
package plan

import (
	"fmt"
	"sort"
	"strings"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/remote"
)

// IdentityFields are the paths a binding may not write: changing an object's
// identity after creation is never meaningful.
var reservedBindingPrefixes = []string{
	"/apiVersion",
	"/kind",
	"/metadata/name",
	"/metadata/namespace",
	"/metadata/uid",
}

// Step is one resource template together with its decoded object.
type Step struct {
	// Template is the original declaration.
	Template nettestv1alpha1.ResourceTemplate

	// Object is the decoded manifest, before bindings are applied.
	Object map[string]any

	// GVK is the declared kind.
	GVK remote.GroupVersionKind
}

// Plan is the validated, ordered set of steps.
type Plan struct {
	// Steps are in a valid creation order: every dependency comes first.
	Steps []Step

	// ByID indexes steps for binding lookups.
	ByID map[string]Step
}

// IDSet returns the ids in creation order.
func (p *Plan) IDSet() []string {
	out := make([]string, 0, len(p.Steps))
	for _, s := range p.Steps {
		out = append(out, s.Template.ID)
	}
	return out
}

// Build validates the resource templates and produces a creation order.
//
// It rejects duplicate ids, non-namespace-scoped kinds, missing identity fields,
// dependency cycles and unknown dependencies. Cross-resource references are
// never inferred: they must be declared with dependsOn.
func Build(celEnv *cel.Env, resources []nettestv1alpha1.ResourceTemplate) (*Plan, error) {
	if len(resources) == 0 {
		return &Plan{ByID: map[string]Step{}}, nil
	}

	byID := make(map[string]Step, len(resources))
	for i, tmpl := range resources {
		if tmpl.ID == "" {
			return nil, fmt.Errorf("resource %d has no id", i)
		}
		if _, dup := byID[tmpl.ID]; dup {
			return nil, fmt.Errorf("duplicate resource id %q", tmpl.ID)
		}

		obj, err := decodeManifest(tmpl)
		if err != nil {
			return nil, fmt.Errorf("resource %q: %w", tmpl.ID, err)
		}

		apiVersion, _ := obj["apiVersion"].(string)
		kind, _ := obj["kind"].(string)
		if apiVersion == "" || kind == "" {
			return nil, fmt.Errorf("resource %q: manifest must set apiVersion and kind", tmpl.ID)
		}
		gv, err := parseAPIVersion(apiVersion)
		if err != nil {
			return nil, fmt.Errorf("resource %q: %w", tmpl.ID, err)
		}
		if kind == "Namespace" {
			// The namespace has exactly one owner: spec.namespace. Accepting a
			// Namespace manifest as well would create two ownership entries for
			// the same object.
			return nil, fmt.Errorf("resource %q: Namespace must be declared with spec.namespace, not as a resource", tmpl.ID)
		}
		if err := rejectClusterScoped(kind); err != nil {
			return nil, fmt.Errorf("resource %q: %w", tmpl.ID, err)
		}

		meta, _ := obj["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		if name == "" {
			return nil, fmt.Errorf("resource %q: manifest must set metadata.name", tmpl.ID)
		}
		if ns, _ := meta["namespace"].(string); ns != "" {
			// The reconciler injects the test namespace; an explicit different
			// one would escape it.
			return nil, fmt.Errorf("resource %q: manifest must not set metadata.namespace", tmpl.ID)
		}

		if conflicts := reservedConflicts(meta); len(conflicts) > 0 {
			return nil, fmt.Errorf("resource %q: manifest must not set reserved annotation(s) %s",
				tmpl.ID, strings.Join(conflicts, ", "))
		}

		for _, b := range tmpl.Bindings {
			if !strings.HasPrefix(b.Path, "/") {
				return nil, fmt.Errorf("resource %q: binding path %q must be a JSON Pointer", tmpl.ID, b.Path)
			}
			for _, p := range reservedBindingPrefixes {
				if b.Path == p || strings.HasPrefix(b.Path, p+"/") {
					return nil, fmt.Errorf("resource %q: binding may not write identity field %q", tmpl.ID, b.Path)
				}
			}
			if err := celEnv.Compile(b.Expression); err != nil {
				return nil, fmt.Errorf("resource %q: binding %q: %w", tmpl.ID, b.Path, err)
			}
		}
		if tmpl.ReadyWhen != "" {
			if err := celEnv.Compile(tmpl.ReadyWhen); err != nil {
				return nil, fmt.Errorf("resource %q: readyWhen: %w", tmpl.ID, err)
			}
		}

		byID[tmpl.ID] = Step{
			Template: tmpl,
			Object:   obj,
			GVK:      remote.GroupVersionKind{Group: gv.Group, Version: gv.Version, Kind: kind},
		}
	}

	order, err := topoSort(resources, byID)
	if err != nil {
		return nil, err
	}

	steps := make([]Step, 0, len(order))
	for _, id := range order {
		steps = append(steps, byID[id])
	}
	return &Plan{Steps: steps, ByID: byID}, nil
}

// topoSort returns a deterministic creation order. Ties are broken by the
// declaration order so that a target reconciles identically every time.
func topoSort(resources []nettestv1alpha1.ResourceTemplate, byID map[string]Step) ([]string, error) {
	declIndex := make(map[string]int, len(resources))
	for i, r := range resources {
		declIndex[r.ID] = i
	}

	indegree := make(map[string]int, len(resources))
	dependents := make(map[string][]string, len(resources))
	for _, r := range resources {
		if _, ok := indegree[r.ID]; !ok {
			indegree[r.ID] = 0
		}
		seen := map[string]struct{}{}
		for _, dep := range r.DependsOn {
			if dep == r.ID {
				return nil, fmt.Errorf("resource %q depends on itself", r.ID)
			}
			if _, ok := byID[dep]; !ok {
				return nil, fmt.Errorf("resource %q depends on unknown resource %q", r.ID, dep)
			}
			if _, dup := seen[dep]; dup {
				continue
			}
			seen[dep] = struct{}{}
			indegree[r.ID]++
			dependents[dep] = append(dependents[dep], r.ID)
		}
	}

	ready := make([]string, 0, len(indegree))
	for id, d := range indegree {
		if d == 0 {
			ready = append(ready, id)
		}
	}
	sort.Slice(ready, func(i, j int) bool { return declIndex[ready[i]] < declIndex[ready[j]] })

	order := make([]string, 0, len(indegree))
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		order = append(order, id)

		next := dependents[id]
		sort.Slice(next, func(i, j int) bool { return declIndex[next[i]] < declIndex[next[j]] })
		for _, dep := range next {
			indegree[dep]--
			if indegree[dep] == 0 {
				ready = append(ready, dep)
			}
		}
		sort.Slice(ready, func(i, j int) bool { return declIndex[ready[i]] < declIndex[ready[j]] })
	}

	if len(order) != len(indegree) {
		cycle := findCycle(indegree, dependents)
		return nil, fmt.Errorf("dependency cycle involving %s", strings.Join(cycle, ", "))
	}
	return order, nil
}

// findCycle reports the ids that never reached an in-degree of zero.
func findCycle(indegree map[string]int, dependents map[string][]string) []string {
	var stuck []string
	for id, d := range indegree {
		if d > 0 {
			stuck = append(stuck, id)
		}
	}
	sort.Strings(stuck)
	return stuck
}
