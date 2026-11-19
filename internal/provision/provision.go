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
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/plan"
	"github.com/yylt/nettest-operator/internal/remote"
)

// Applier creates the objects of one plan on a target cluster.
//
// Every object is created with its ownership markers already set, and its UID
// is recorded in the ledger immediately afterwards. A crash between those two
// steps is recovered by adoption: the next reconciliation finds the object,
// verifies the markers, and records the UID itself.
type Applier struct {
	// Client talks to the target cluster.
	Client *remote.Client

	// OwnerUID identifies the owning TestTarget.
	OwnerUID string

	// Namespace is the test namespace every object is placed in.
	Namespace string

	// Ledger is the record of what this owner created.
	Ledger *remote.Ledger

	// CEL evaluates field bindings and readiness checks.
	CEL *cel.Env

	// Created accumulates the objects that exist, keyed by resource id. It is
	// the context for later bindings and for outputs.
	Created map[string]*unstructured.Unstructured

	// Observed accumulates observed object lists keyed by observation id.
	Observed map[string][]*unstructured.Unstructured

	// States records the per-resource outcome for status.
	States map[string]nettestv1alpha1.ResourceState
}

// ErrAlreadyExists marks a name conflict with an object this owner did not
// create. Such an object is never adopted and never deleted.
var ErrAlreadyExists = errors.New("object already exists and is not owned by this target")

// ApplySteps creates the objects in plan order, stopping the propagation of
// failures down the dependency graph.
func (a *Applier) ApplySteps(ctx context.Context, p *plan.Plan) error {
	if a.Created == nil {
		a.Created = map[string]*unstructured.Unstructured{}
	}
	if a.States == nil {
		a.States = map[string]nettestv1alpha1.ResourceState{}
	}

	blocked := map[string]string{}
	var firstErr error

	for _, step := range p.Steps {
		id := step.Template.ID

		state := nettestv1alpha1.ResourceState{
			ID:         id,
			APIVersion: step.GVK.GroupVersion().String(),
			Kind:       step.GVK.Kind,
			Namespace:  a.Namespace,
		}

		if reason, ok := a.blockedBy(step, blocked); ok {
			state.Phase = nettestv1alpha1.ResourceBlocked
			state.Message = reason
			a.States[id] = state
			blocked[id] = reason
			continue
		}

		obj, err := a.applyOne(ctx, step)
		if err != nil {
			state.Phase = nettestv1alpha1.ResourceBlocked
			state.Message = SanitizeMessage(err)
			state.Name, _ = objectName(step)
			a.States[id] = state
			blocked[id] = state.Message
			if firstErr == nil {
				firstErr = fmt.Errorf("resource %q: %w", id, err)
			}
			continue
		}

		state.Name = obj.GetName()
		state.UID = string(obj.GetUID())
		a.Created[id] = obj
		a.States[id] = state
	}

	return firstErr
}

func (a *Applier) blockedBy(step plan.Step, blocked map[string]string) (string, bool) {
	if len(blocked) == 0 {
		return "", false
	}
	for _, dep := range step.Template.DependsOn {
		if msg, ok := blocked[dep]; ok {
			return fmt.Sprintf("dependency %q is not ready: %s", dep, msg), true
		}
	}
	return "", false
}

// applyOne creates or adopts a single object.
func (a *Applier) applyOne(ctx context.Context, step plan.Step) (*unstructured.Unstructured, error) {
	obj, err := a.buildObject(step)
	if err != nil {
		return nil, err
	}

	mapping, err := a.Client.MappingFor(step.GVK)
	if err != nil {
		if remote.APINotFound(err) {
			return nil, fmt.Errorf("API %s is not available on the target cluster", step.GVK.GroupVersion())
		}
		return nil, err
	}
	if mapping.Scope.Name() != "namespace" {
		return nil, fmt.Errorf("kind %s is cluster-scoped; only namespace-scoped resources are allowed", step.GVK.Kind)
	}

	gvr := mapping.Resource
	existing, err := a.Client.Dynamic.Resource(gvr).Namespace(a.Namespace).Get(ctx, obj.GetName(), metav1.GetOptions{})
	switch {
	case err == nil:
		return a.reconcileExisting(step, existing)
	case apierrors.IsNotFound(err):
		created, err := a.Client.Dynamic.Resource(gvr).Namespace(a.Namespace).Create(ctx, obj, metav1.CreateOptions{})
		if err != nil {
			if apierrors.IsAlreadyExists(err) {
				// The create raced with something else; read it back and treat
				// it exactly like a pre-existing object.
				again, getErr := a.Client.Dynamic.Resource(gvr).Namespace(a.Namespace).Get(ctx, obj.GetName(), metav1.GetOptions{})
				if getErr != nil {
					return nil, fmt.Errorf("create raced and could not be read back: %w", getErr)
				}
				return a.reconcileExisting(step, again)
			}
			return nil, err
		}
		a.record(created, step)
		return created, nil
	default:
		return nil, err
	}
}

// reconcileExisting decides what to do when an object with the same name is
// already present.
func (a *Applier) reconcileExisting(step plan.Step, existing *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	entry, recorded := a.Ledger.Get(step.Template.ID)

	if !recorded {
		// No ledger entry yet. The object may be ours from a reconciliation
		// that crashed after the create but before the ledger write: adopt it
		// only when both markers match. Anything else is a genuine conflict.
		if remote.OwnedBy(existing, a.OwnerUID) && remote.ResourceIDOf(existing) == step.Template.ID {
			a.record(existing, step)
			return existing, nil
		}
		return nil, fmt.Errorf("%w: %s/%s", ErrAlreadyExists, a.Namespace, existing.GetName())
	}

	if string(existing.GetUID()) != entry.UID {
		// The recorded object is gone and a different object now holds the
		// name; the ledger can no longer vouch for it.
		return nil, fmt.Errorf("%w: %s/%s was replaced (uid %s, recorded %s)",
			ErrAlreadyExists, a.Namespace, existing.GetName(), existing.GetUID(), entry.UID)
	}

	// Same object as recorded. Drift is reported, never repaired.
	return existing, nil
}

// record writes the ledger entry for a created or adopted object.
func (a *Applier) record(obj *unstructured.Unstructured, step plan.Step) {
	a.Ledger.Set(remote.LedgerEntry{
		ID:         step.Template.ID,
		APIVersion: obj.GetAPIVersion(),
		Kind:       obj.GetKind(),
		Namespace:  obj.GetNamespace(),
		Name:       obj.GetName(),
		UID:        string(obj.GetUID()),
		Phase:      string(nettestv1alpha1.ResourceCreated),
	})
}

// buildObject renders the manifest with its bindings applied and its ownership
// markers stamped on.
func (a *Applier) buildObject(step plan.Step) (*unstructured.Unstructured, error) {
	// Deep copy so repeated reconciles start from the declaration again.
	raw, err := NormalizeJSON(step.Object)
	if err != nil {
		return nil, err
	}
	objMap, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("manifest did not decode to an object")
	}

	meta, _ := objMap["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		objMap["metadata"] = meta
	}
	meta["namespace"] = a.Namespace

	vars := map[string]any{
		"resources":    resourceContext(a.Created),
		"observations": observedContext(a.Observed),
	}

	for _, b := range step.Template.Bindings {
		val, err := a.CEL.Eval(b.Expression, vars)
		if err != nil {
			return nil, fmt.Errorf("binding %s: %w", b.Path, err)
		}
		norm, err := NormalizeJSON(val)
		if err != nil {
			return nil, fmt.Errorf("binding %s: %w", b.Path, err)
		}
		if err := SetPointer(objMap, b.Path, norm); err != nil {
			return nil, fmt.Errorf("binding %s: %w", b.Path, err)
		}
	}

	obj := &unstructured.Unstructured{Object: objMap}
	remote.MarkOwnership(obj, a.OwnerUID, step.Template.ID)
	return obj, nil
}

func objectName(step plan.Step) (string, bool) {
	meta, _ := step.Object["metadata"].(map[string]any)
	name, ok := meta["name"].(string)
	return name, ok
}

// resourceContext builds the `resources` variable: created objects keyed by
// resource id.
func resourceContext(created map[string]*unstructured.Unstructured) map[string]any {
	out := make(map[string]any, len(created))
	for id, obj := range created {
		out[id] = obj.Object
	}
	return out
}

// observedContext builds the `observations` variable: observed object lists
// keyed by observation id.
func observedContext(observed map[string][]*unstructured.Unstructured) map[string]any {
	out := make(map[string]any, len(observed))
	for id, objs := range observed {
		list := make([]any, 0, len(objs))
		for _, o := range objs {
			list = append(list, o.Object)
		}
		out[id] = list
	}
	return out
}

// SanitizeMessage bounds an error message so that it is safe to place in
// status.
func SanitizeMessage(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	msg = replaceNewlines(msg)
	if len(msg) > limits.MaxStatusMessageBytes {
		msg = msg[:limits.MaxStatusMessageBytes] + "..."
	}
	return msg
}

func replaceNewlines(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r == '\n' || r == '\r' {
			r = ' '
		}
		out = append(out, r)
	}
	return string(out)
}

// CheckReady evaluates a resource's readiness check against its current state,
// and reports whether an object that the operator created has since vanished.
func (a *Applier) CheckReady(ctx context.Context, step plan.Step, obj *unstructured.Unstructured) (nettestv1alpha1.ResourcePhase, string) {
	if step.Template.ReadyWhen == "" {
		return nettestv1alpha1.ResourceCreated, ""
	}
	ok, err := a.CEL.EvalBool(step.Template.ReadyWhen, map[string]any{"object": obj.Object})
	if err != nil {
		return nettestv1alpha1.ResourceBlocked, SanitizeMessage(fmt.Errorf("readyWhen: %w", err))
	}
	if !ok {
		return nettestv1alpha1.ResourceCreated, "readiness check has not passed yet"
	}
	return nettestv1alpha1.ResourceReady, ""
}

// Refresh re-reads every object recorded for this owner, so that drift and
// deletion are observed rather than assumed.
func (a *Applier) Refresh(ctx context.Context, p *plan.Plan) {
	for _, step := range p.Steps {
		entry, ok := a.Ledger.Get(step.Template.ID)
		if !ok {
			continue
		}
		state := a.States[step.Template.ID]
		state.Namespace = entry.Namespace
		state.Name = entry.Name
		state.UID = entry.UID

		mapping, err := a.Client.MappingFor(step.GVK)
		if err != nil {
			state.Phase = nettestv1alpha1.ResourceBlocked
			state.Message = SanitizeMessage(err)
			a.States[step.Template.ID] = state
			continue
		}

		live, err := a.Client.Dynamic.Resource(mapping.Resource).Namespace(entry.Namespace).
			Get(ctx, entry.Name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			// A vanished object is reported, never recreated: automatic repair
			// of remote drift is explicitly out of scope.
			state.Phase = nettestv1alpha1.ResourceMissing
			state.Message = "object no longer exists on the target cluster"
			a.States[step.Template.ID] = state
		case err != nil:
			state.Phase = nettestv1alpha1.ResourceBlocked
			state.Message = SanitizeMessage(err)
			a.States[step.Template.ID] = state
		default:
			phase, msg := a.CheckReady(ctx, step, live)
			state.Phase = phase
			state.Message = msg
			a.Created[step.Template.ID] = live
			a.States[step.Template.ID] = state
		}
	}
}

// EnsureNamespace makes sure the test namespace exists.
//
// In Create mode an existing namespace is a hard error rather than an adoption:
// deleting a namespace removes everything inside it, so the operator must be
// certain it created the one it later deletes.
func EnsureNamespace(
	ctx context.Context,
	c *remote.Client,
	spec nettestv1alpha1.NamespaceSpec,
	ownerUID, recordedUID string,
) (created bool, uid string, err error) {
	existing, err := c.Typed.CoreV1().Namespaces().Get(ctx, spec.Name, metav1.GetOptions{})

	switch spec.Mode {
	case nettestv1alpha1.NamespaceCreate:
		if err == nil {
			// Create mode must be idempotent across reconciles, but it must
			// never adopt a namespace it did not create. Ownership is proven by
			// two independent facts: the live marker, and the UID this object
			// recorded earlier. The marker alone could come from a forged
			// object; the UID alone could survive a namespace that was deleted
			// and recreated underneath us.
			if existing.Annotations[remote.ManagedByAnnotation] != ownerUID {
				return false, "", fmt.Errorf(
					"namespace %q already exists and is not managed by this owner; Create mode never adopts an existing namespace",
					spec.Name)
			}
			if recordedUID == "" {
				return false, "", fmt.Errorf(
					"namespace %q carries this owner's marker but no recorded UID; refusing to adopt it",
					spec.Name)
			}
			if recordedUID != string(existing.UID) {
				return false, "", fmt.Errorf(
					"namespace %q has uid %s but this owner recorded %s; it was recreated underneath us, refusing to adopt it",
					spec.Name, existing.UID, recordedUID)
			}
			if existing.DeletionTimestamp != nil {
				return false, "", fmt.Errorf("namespace %q is being deleted", spec.Name)
			}
			return false, string(existing.UID), nil
		}
		if !apierrors.IsNotFound(err) {
			return false, "", err
		}
		obj := corev1Namespace(spec, ownerUID)
		crt, err := c.Typed.CoreV1().Namespaces().Create(ctx, obj, metav1.CreateOptions{})
		if err != nil {
			return false, "", err
		}
		return true, string(crt.UID), nil

	case nettestv1alpha1.NamespaceExisting, "":
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, "", fmt.Errorf("namespace %q does not exist", spec.Name)
			}
			return false, "", err
		}
		// An existing namespace is never relabelled, never annotated and never
		// deleted. The empty UID marks it as not ours, so nothing downstream
		// can mistake it for an owned object.
		return false, "", nil

	default:
		return false, "", fmt.Errorf("unknown namespace mode %q", spec.Mode)
	}
}

// NamespaceUID returns the UID recorded for the test namespace, or "" when the
// namespace is not owned (Existing mode) or was never recorded.
func NamespaceUID(ledger *remote.Ledger) string {
	entry, ok := ledger.Get(NamespaceResourceID)
	if !ok {
		return ""
	}
	return entry.UID
}

// RecordNamespace stores the namespace ownership facts in the ledger.
//
// An empty uid is the signal that the namespace is not ours. That is true for
// Existing mode, and false for Create mode whether this reconcile created the
// namespace or merely recognised one it had created earlier: keying the decision
// off "did I create it just now" would make the very next reconcile forget that
// it owns the namespace, and the finalizer would then skip deleting it.
func RecordNamespace(ledger *remote.Ledger, spec nettestv1alpha1.NamespaceSpec, created bool, uid string) {
	message := ""
	if spec.Mode != nettestv1alpha1.NamespaceCreate || uid == "" {
		message = "existing namespace; not owned, will not be deleted"
		uid = ""
	}
	ledger.Set(remote.LedgerEntry{
		ID:         NamespaceResourceID,
		APIVersion: "v1",
		Kind:       "Namespace",
		Name:       spec.Name,
		UID:        uid,
		Phase:      string(nettestv1alpha1.ResourceCreated),
		Message:    message,
	})
}

// DeleteNamespace removes a namespace the operator created, after verifying its
// UID against the ledger.
func DeleteNamespace(ctx context.Context, c *remote.Client, ledger *remote.Ledger) (bool, error) {
	entry, ok := ledger.Get("namespace")
	if !ok {
		return false, nil
	}
	if entry.Message != "" {
		// Recorded as pre-existing: never ours to delete.
		return false, nil
	}

	live, err := c.Typed.CoreV1().Namespaces().Get(ctx, entry.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if string(live.UID) != entry.UID {
		return false, fmt.Errorf("namespace %q now has uid %s, recorded %s: refusing to delete",
			entry.Name, live.UID, entry.UID)
	}
	if err := c.Typed.CoreV1().Namespaces().Delete(ctx, entry.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	return true, nil
}

// DeleteOwned removes every recorded namespace-scoped object that still matches
// its recorded UID, in reverse creation order.
func (a *Applier) DeleteOwned(ctx context.Context, p *plan.Plan, entries []remote.LedgerEntry) error {
	var firstErr error

	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if entry.ID == "namespace" {
			continue
		}
		gvk, err := parseGroupVersionKind(entry.APIVersion, entry.Kind)
		if err != nil {
			continue
		}
		mapping, err := a.Client.MappingFor(gvk)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("resource %q: %w", entry.ID, err)
			}
			continue
		}

		live, err := a.Client.Dynamic.Resource(mapping.Resource).Namespace(entry.Namespace).
			Get(ctx, entry.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("resource %q: %w", entry.ID, err)
			}
			continue
		}
		if string(live.GetUID()) != entry.UID {
			// A different object now holds the name: leave it alone.
			if firstErr == nil {
				firstErr = fmt.Errorf("resource %q: uid changed, refusing to delete %s/%s",
					entry.ID, entry.Namespace, entry.Name)
			}
			continue
		}

		uid := live.GetUID()
		if err := a.Client.Dynamic.Resource(mapping.Resource).Namespace(entry.Namespace).
			Delete(ctx, entry.Name, metav1.DeleteOptions{
				Preconditions: &metav1.Preconditions{UID: (*types.UID)(&uid)},
			}); err != nil && !apierrors.IsNotFound(err) {
			if firstErr == nil {
				firstErr = fmt.Errorf("resource %q: %w", entry.ID, err)
			}
		}
	}

	return firstErr
}
