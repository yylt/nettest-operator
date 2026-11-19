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
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/cel"
)

// Observe reads the declared observations.
//
// Observation is strictly read-only: matching objects are never modified,
// relabelled or deleted, and nothing outside the test namespace is visible. An
// empty match is not "everything is ready": minMatches defaults to 1 and an
// empty list fails the default.
func (a *Applier) Observe(
	ctx context.Context,
	specs []nettestv1alpha1.ObservationSpec,
) (map[string][]*unstructured.Unstructured, map[string]nettestv1alpha1.ObservationState, error) {
	observed := make(map[string][]*unstructured.Unstructured, len(specs))
	states := make(map[string]nettestv1alpha1.ObservationState, len(specs))
	var firstErr error

	for _, spec := range specs {
		state := nettestv1alpha1.ObservationState{ID: spec.ID}

		objs, err := a.observeOne(ctx, spec)
		if err != nil {
			state.Message = SanitizeMessage(err)
			states[spec.ID] = state
			if firstErr == nil {
				firstErr = fmt.Errorf("observation %q: %w", spec.ID, err)
			}
			continue
		}

		observed[spec.ID] = objs
		state.Matched = len(objs)

		min := spec.MinMatches
		if min < 1 {
			min = 1
		}
		if len(objs) < min {
			state.Message = fmt.Sprintf("matched %d object(s), need at least %d", len(objs), min)
			states[spec.ID] = state
			if firstErr == nil {
				firstErr = fmt.Errorf("observation %q: %s", spec.ID, state.Message)
			}
			continue
		}

		if spec.ReadyWhen != "" {
			ok, err := a.CEL.EvalBool(spec.ReadyWhen, map[string]any{"objects": objectsContext(objs)})
			switch {
			case err != nil:
				state.Message = SanitizeMessage(fmt.Errorf("readyWhen: %w", err))
				states[spec.ID] = state
				if firstErr == nil {
					firstErr = fmt.Errorf("observation %q: %s", spec.ID, state.Message)
				}
				continue
			case !ok:
				state.Message = "readiness check has not passed yet"
				states[spec.ID] = state
				if firstErr == nil {
					firstErr = fmt.Errorf("observation %q: readiness check has not passed yet", spec.ID)
				}
				continue
			}
		}

		state.Ready = true
		states[spec.ID] = state
	}

	return observed, states, firstErr
}

func (a *Applier) observeOne(ctx context.Context, spec nettestv1alpha1.ObservationSpec) ([]*unstructured.Unstructured, error) {
	gvk, err := parseGroupVersionKind(spec.APIVersion, spec.Kind)
	if err != nil {
		return nil, err
	}
	mapping, err := a.Client.MappingFor(gvk)
	if err != nil {
		return nil, err
	}
	if mapping.Scope.Name() != "namespace" {
		return nil, fmt.Errorf("kind %s is cluster-scoped; observations are limited to the test namespace", spec.Kind)
	}

	// Secrets are never readable through observations: their contents must not
	// be able to reach outputs or error messages.
	if spec.Kind == "Secret" {
		return nil, fmt.Errorf("observing Secrets is not supported")
	}

	ri := a.Client.Dynamic.Resource(mapping.Resource).Namespace(a.Namespace)

	if spec.Name != "" {
		obj, err := ri.Get(ctx, spec.Name, metav1.GetOptions{})
		if err != nil {
			if isNotFound(err) {
				return nil, nil
			}
			return nil, err
		}
		return []*unstructured.Unstructured{obj}, nil
	}

	opts := metav1.ListOptions{}
	if spec.Selector != nil {
		sel, err := metav1.LabelSelectorAsSelector(spec.Selector)
		if err != nil {
			return nil, fmt.Errorf("invalid selector: %w", err)
		}
		if !sel.Empty() {
			opts.LabelSelector = sel.String()
		}
	}

	list, err := ri.List(ctx, opts)
	if err != nil {
		return nil, err
	}

	// Filter locally as well, so an empty selector is not silently "match all"
	// when the user meant a specific label.
	var out []*unstructured.Unstructured
	for i := range list.Items {
		item := &list.Items[i]
		if spec.Selector != nil {
			sel, err := metav1.LabelSelectorAsSelector(spec.Selector)
			if err != nil {
				return nil, err
			}
			if !sel.Matches(labels.Set(item.GetLabels())) {
				continue
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// ResourceContext builds the `resources` variable for bindings and outputs.
func (a *Applier) ResourceContext() map[string]any {
	out := make(map[string]any, len(a.Created))
	for id, obj := range a.Created {
		out[id] = obj.Object
	}
	return out
}

// ObservedContext builds the `observations` variable for bindings and outputs.
func (a *Applier) ObservedContext(observed map[string][]*unstructured.Unstructured) map[string]any {
	out := make(map[string]any, len(observed))
	for id, objs := range observed {
		out[id] = objectsContext(objs)
	}
	return out
}

func objectsContext(objs []*unstructured.Unstructured) []any {
	out := make([]any, 0, len(objs))
	for _, o := range objs {
		out = append(out, o.Object)
	}
	return out
}

var _ = cel.VarObjects
