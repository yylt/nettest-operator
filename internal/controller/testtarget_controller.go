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

package controller

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/cond"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/plan"
	"github.com/yylt/nettest-operator/internal/provision"
	"github.com/yylt/nettest-operator/internal/remote"
)

// TargetFinalizer guards remote cleanup. Cross-cluster owner references do not
// work, so deletion has to be driven explicitly.
const TargetFinalizer = "nettest.io/target-cleanup"

// TestTargetReconciler reconciles a TestTarget object
type TestTargetReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// Pool caches clients per kubeconfig content hash.
	Pool *remote.Pool

	// CEL is the shared expression environment.
	CEL *cel.Env
}

// +kubebuilder:rbac:groups=nettest.io,resources=testtargets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=nettest.io,resources=testtargets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=nettest.io,resources=testtargets/finalizers,verbs=update
// +kubebuilder:rbac:groups=nettest.io,resources=httpsources,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete

// Reconcile drives one TestTarget towards its declared state.
func (r *TestTargetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	var target nettestv1alpha1.TestTarget
	if err := r.Get(ctx, req.NamespacedName, &target); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !target.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, &target)
	}

	if !controllerutil.ContainsFinalizer(&target, TargetFinalizer) {
		controllerutil.AddFinalizer(&target, TargetFinalizer)
		if err := r.Update(ctx, &target); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	// spec is immutable: the create-time digest is recorded once and any later
	// change is reported instead of applied. With no admission webhook, this
	// reconciliation-time check is the enforcement point.
	digest, err := cond.Digest(target.Spec)
	if err != nil {
		return ctrl.Result{}, err
	}
	if target.Status.EnvironmentDigest != "" && target.Status.EnvironmentDigest != digest {
		log.Info("TestTarget spec changed after creation; ignoring the new spec", "name", target.Name)
		r.setCondition(&target, nettestv1alpha1.ConditionReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonEnvironmentChanged,
			"spec is immutable; create a new TestTarget to revise the test resources")
		return ctrl.Result{}, r.updateStatus(ctx, &target)
	}
	target.Status.EnvironmentDigest = digest

	result, recErr := r.reconcileOnce(ctx, &target)
	if recErr != nil {
		log.Error(recErr, "Reconcile failed", "name", target.Name)
	}
	if serr := r.updateStatus(ctx, &target); serr != nil {
		return ctrl.Result{}, serr
	}
	return result, recErr
}

func (r *TestTargetReconciler) reconcileOnce(ctx context.Context, target *nettestv1alpha1.TestTarget) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	kubeconfig, err := r.kubeconfigFor(ctx, target.Namespace, target.Spec.Connection)
	if err != nil {
		r.setCondition(target, nettestv1alpha1.ConditionReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonInvalid, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}

	remoteClient, err := r.Pool.Acquire(kubeconfig)
	if err != nil {
		r.setCondition(target, nettestv1alpha1.ConditionReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonInvalid, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}
	defer r.Pool.Release(remoteClient)

	ledger, err := r.loadLedger(ctx, target)
	if err != nil {
		r.setCondition(target, nettestv1alpha1.ConditionReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonLedgerMissing, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}

	// The plan is validated before the cluster is touched, so an invalid target
	// never half-creates anything.
	p, err := plan.Build(r.CEL, target.Spec.Resources)
	if err != nil {
		r.setCondition(target, nettestv1alpha1.ConditionReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonInvalid, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}

	nsCreated, nsUID, err := provision.EnsureNamespace(
		ctx, remoteClient, target.Spec.Namespace, string(target.UID), provision.NamespaceUID(ledger))
	if err != nil {
		reason, msg := classifyProvisionError(err)
		r.setCondition(target, nettestv1alpha1.ConditionResourcesCreated, metav1.ConditionFalse, reason, msg)
		r.setCondition(target, nettestv1alpha1.ConditionReady, metav1.ConditionFalse, reason,
			"test namespace is not available")
		target.Status.NamespaceReady = false
		return ctrl.Result{}, r.saveLedger(ctx, target, ledger)
	}
	target.Status.NamespaceReady = true
	// Persist the namespace ownership facts: the UID is what proves on the next
	// reconcile that this is still the namespace we created, not a replacement.
	provision.RecordNamespace(ledger, target.Spec.Namespace, nsCreated, nsUID)

	applier := &provision.Applier{
		Client:    remoteClient,
		OwnerUID:  string(target.UID),
		Namespace: target.Spec.Namespace.Name,
		Ledger:    ledger,
		CEL:       r.CEL,
	}

	applyErr := applier.ApplySteps(ctx, p)
	// Re-read everything so drift and deletion are observed rather than assumed.
	applier.Refresh(ctx, p)

	// Observations are read-only; they never modify or delete what they match.
	observed, obsStates, obsErr := applier.Observe(ctx, target.Spec.Observations)
	target.Status.Resources = resourceStates(applier.States)
	target.Status.Observations = observationStates(obsStates)

	if applyErr != nil || obsErr != nil || !allResourcesUsable(applier.States) {
		reason, msg := nettestv1alpha1.ReasonProvisioning, "provisioning is not complete"
		switch {
		case applyErr != nil:
			reason, msg = classifyProvisionError(applyErr)
		case obsErr != nil:
			reason, msg = classifyProvisionError(obsErr)
		}
		r.setCondition(target, nettestv1alpha1.ConditionResourcesCreated, metav1.ConditionFalse, reason, msg)
		r.setCondition(target, nettestv1alpha1.ConditionReady, metav1.ConditionFalse, reason, msg)

		if err := r.saveLedger(ctx, target, ledger); err != nil {
			return ctrl.Result{}, err
		}
		// Readiness is level-triggered: keep polling instead of failing hard on
		// the first not-ready observation.
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	r.setCondition(target, nettestv1alpha1.ConditionResourcesCreated, metav1.ConditionTrue,
		nettestv1alpha1.ReasonProvisioned, fmt.Sprintf("%d resource(s) created", len(applier.Created)))

	outputs, err := r.resolveOutputs(target, applier, observed)
	if err != nil {
		r.setCondition(target, nettestv1alpha1.ConditionOutputsResolved, metav1.ConditionFalse,
			nettestv1alpha1.ReasonOutputsFailed, provision.SanitizeMessage(err))
		r.setCondition(target, nettestv1alpha1.ConditionReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonOutputsFailed, "outputs could not be resolved")
		target.Status.Outputs = nil
		return ctrl.Result{}, r.saveLedger(ctx, target, ledger)
	}

	target.Status.Outputs = outputs
	r.setCondition(target, nettestv1alpha1.ConditionOutputsResolved, metav1.ConditionTrue,
		nettestv1alpha1.ReasonOutputsResolved, fmt.Sprintf("%d output(s) resolved", len(outputs)))
	r.setCondition(target, nettestv1alpha1.ConditionReady, metav1.ConditionTrue,
		nettestv1alpha1.ReasonProvisioned, "all resources are ready and outputs are resolved")

	log.Info("TestTarget is ready", "name", target.Name, "resources", len(applier.Created))

	return ctrl.Result{}, r.saveLedger(ctx, target, ledger)
}

func classifyProvisionError(err error) (string, string) {
	msg := provision.SanitizeMessage(err)
	switch {
	case errors.Is(err, provision.ErrAlreadyExists):
		return nettestv1alpha1.ReasonAlreadyExists, msg
	case apierrors.IsForbidden(err):
		return nettestv1alpha1.ReasonForbidden, msg
	case apierrors.IsInvalid(err):
		return nettestv1alpha1.ReasonInvalid, msg
	default:
		return nettestv1alpha1.ReasonProvisionFailed, msg
	}
}

// resolveOutputs evaluates the declared outputs against the provisioned state.
// Outputs may be pure literals, so a target with no resources and no
// observations is ready immediately.
func (r *TestTargetReconciler) resolveOutputs(
	target *nettestv1alpha1.TestTarget,
	applier *provision.Applier,
	observed map[string][]*unstructured.Unstructured,
) (map[string]string, error) {
	if len(target.Spec.Outputs) == 0 {
		return nil, nil
	}

	vars := map[string]any{
		"resources":    applier.ResourceContext(),
		"observations": applier.ObservedContext(observed),
	}

	out := make(map[string]string, len(target.Spec.Outputs))
	for name, spec := range target.Spec.Outputs {
		val, err := r.CEL.Eval(spec.Expression, vars)
		if err != nil {
			return nil, fmt.Errorf("output %q: %w", name, err)
		}
		out[name] = stringifyOutput(val)
	}
	return out, nil
}

func stringifyOutput(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		return fmt.Sprintf("%v", t)
	}
}

// allResourcesUsable reports whether every declared resource is ready or at
// least created when no readiness check was declared.
func allResourcesUsable(states map[string]nettestv1alpha1.ResourceState) bool {
	for _, s := range states {
		switch s.Phase {
		case nettestv1alpha1.ResourceReady, nettestv1alpha1.ResourceCreated:
		default:
			return false
		}
	}
	return true
}

func resourceStates(states map[string]nettestv1alpha1.ResourceState) []nettestv1alpha1.ResourceState {
	if len(states) == 0 {
		return nil
	}
	out := make([]nettestv1alpha1.ResourceState, 0, len(states))
	for _, s := range states {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func observationStates(states map[string]nettestv1alpha1.ObservationState) []nettestv1alpha1.ObservationState {
	if len(states) == 0 {
		return nil
	}
	out := make([]nettestv1alpha1.ObservationState, 0, len(states))
	for _, s := range states {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *TestTargetReconciler) kubeconfigFor(ctx context.Context, namespace string, ref nettestv1alpha1.ConnectionReference) ([]byte, error) {
	key := ref.Key
	if key == "" {
		key = "kubeconfig"
	}
	var secret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("kubeconfig Secret %q not found", ref.Name)
		}
		return nil, err
	}
	data, ok := secret.Data[key]
	if !ok || len(data) == 0 {
		return nil, fmt.Errorf("kubeconfig Secret %q has no key %q", ref.Name, key)
	}
	return data, nil
}

func (r *TestTargetReconciler) loadLedger(ctx context.Context, target *nettestv1alpha1.TestTarget) (*remote.Ledger, error) {
	var cm corev1.ConfigMap
	name := remote.LedgerName(string(target.UID))
	err := r.Get(ctx, types.NamespacedName{Namespace: target.Namespace, Name: name}, &cm)

	switch {
	case apierrors.IsNotFound(err):
		// A brand-new target has no ledger yet. A target that already recorded
		// resources but lost its ledger must not silently rebuild them.
		if len(target.Status.Resources) > 0 {
			return nil, fmt.Errorf("ownership ledger %q is missing; refusing to rebuild resources that were already created", name)
		}
		return remote.NewLedger(), nil
	case err != nil:
		return nil, err
	}

	return remote.UnmarshalLedger(cm.Data[remote.LedgerKey])
}

func (r *TestTargetReconciler) saveLedger(ctx context.Context, target *nettestv1alpha1.TestTarget, ledger *remote.Ledger) error {
	data, err := ledger.Marshal()
	if err != nil {
		return err
	}

	name := remote.LedgerName(string(target.UID))
	desired := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: target.Namespace,
			Labels: map[string]string{
				remote.LedgerLabel:      "true",
				remote.LedgerOwnerLabel: string(target.UID),
			},
		},
		Data: map[string]string{remote.LedgerKey: data},
	}

	var existing corev1.ConfigMap
	err = r.Get(ctx, types.NamespacedName{Namespace: target.Namespace, Name: name}, &existing)
	if apierrors.IsNotFound(err) {
		if err := controllerutil.SetOwnerReference(target, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}

	if existing.Data[remote.LedgerKey] == data {
		return nil
	}
	existing.Data = desired.Data
	existing.Labels = desired.Labels
	return r.Update(ctx, &existing)
}

func (r *TestTargetReconciler) setCondition(
	target *nettestv1alpha1.TestTarget,
	condType string,
	status metav1.ConditionStatus,
	reason, message string,
) {
	target.Status.Conditions = cond.Set(target.Status.Conditions, target.Generation, condType, status, reason, message)
}

func (r *TestTargetReconciler) updateStatus(ctx context.Context, target *nettestv1alpha1.TestTarget) error {
	target.Status.ObservedGeneration = target.Generation
	trimTargetStatus(target)
	return r.Status().Update(ctx, target)
}

// trimTargetStatus enforces the status size cap by shortening diagnostics.
func trimTargetStatus(target *nettestv1alpha1.TestTarget) {
	for i := range target.Status.Resources {
		if len(target.Status.Resources[i].Message) > limits.MaxStatusMessageBytes {
			target.Status.Resources[i].Message = target.Status.Resources[i].Message[:limits.MaxStatusMessageBytes] + "..."
		}
	}
	for i := range target.Status.Observations {
		if len(target.Status.Observations[i].Message) > limits.MaxStatusMessageBytes {
			target.Status.Observations[i].Message = target.Status.Observations[i].Message[:limits.MaxStatusMessageBytes] + "..."
		}
	}
}

// finalize removes what this target created, verifying ownership by UID.
func (r *TestTargetReconciler) finalize(ctx context.Context, target *nettestv1alpha1.TestTarget) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	if !controllerutil.ContainsFinalizer(target, TargetFinalizer) {
		return ctrl.Result{}, nil
	}

	// A source still referencing this target keeps it alive: a run started
	// while the target is being torn down would otherwise race the cleanup.
	referencing, err := r.sourcesReferencing(ctx, target)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(referencing) > 0 {
		r.setCondition(target, nettestv1alpha1.ConditionDeleting, metav1.ConditionTrue,
			nettestv1alpha1.ReasonReferenced,
			fmt.Sprintf("waiting for %d HTTPSource(s) to stop referencing this target", len(referencing)))
		if err := r.updateStatus(ctx, target); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	kubeconfig, err := r.kubeconfigFor(ctx, target.Namespace, target.Spec.Connection)
	if err != nil {
		return r.blockCleanup(ctx, target, err)
	}

	remoteClient, err := r.Pool.Acquire(kubeconfig)
	if err != nil {
		return r.blockCleanup(ctx, target, err)
	}
	defer r.Pool.Release(remoteClient)

	ledger, err := r.loadLedger(ctx, target)
	if err != nil {
		return r.blockCleanup(ctx, target, err)
	}

	applier := &provision.Applier{
		Client:    remoteClient,
		OwnerUID:  string(target.UID),
		Namespace: target.Spec.Namespace.Name,
		Ledger:    ledger,
		CEL:       r.CEL,
	}

	if err := applier.DeleteOwned(ctx, nil, ledger.OrderedEntries()); err != nil {
		return r.retryCleanup(ctx, target, err)
	}

	// Only a namespace the operator created is deleted.
	if _, err := provision.DeleteNamespace(ctx, remoteClient, ledger); err != nil {
		return r.retryCleanup(ctx, target, err)
	}

	var cm corev1.ConfigMap
	if err := r.Get(ctx, types.NamespacedName{
		Namespace: target.Namespace,
		Name:      remote.LedgerName(string(target.UID)),
	}, &cm); err == nil {
		_ = r.Delete(ctx, &cm)
	}

	log.Info("Removed remote resources for TestTarget", "name", target.Name)

	controllerutil.RemoveFinalizer(target, TargetFinalizer)
	return ctrl.Result{}, r.Update(ctx, target)
}

// blockCleanup reports a cleanup that cannot proceed, without dropping the
// finalizer: a remote cluster that is unreachable must not lead to silent
// resource loss.
func (r *TestTargetReconciler) blockCleanup(ctx context.Context, target *nettestv1alpha1.TestTarget, err error) (ctrl.Result, error) {
	r.setCondition(target, nettestv1alpha1.ConditionDeleting, metav1.ConditionTrue,
		nettestv1alpha1.ReasonCleanupBlocked, provision.SanitizeMessage(err))
	if uerr := r.updateStatus(ctx, target); uerr != nil {
		return ctrl.Result{}, uerr
	}
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func (r *TestTargetReconciler) retryCleanup(ctx context.Context, target *nettestv1alpha1.TestTarget, err error) (ctrl.Result, error) {
	r.setCondition(target, nettestv1alpha1.ConditionDeleting, metav1.ConditionTrue,
		nettestv1alpha1.ReasonCleanupFailed, provision.SanitizeMessage(err))
	if uerr := r.updateStatus(ctx, target); uerr != nil {
		return ctrl.Result{}, uerr
	}
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

// sourcesReferencing lists HTTPSources in the same namespace that still point at
// this target.
func (r *TestTargetReconciler) sourcesReferencing(ctx context.Context, target *nettestv1alpha1.TestTarget) ([]string, error) {
	var list nettestv1alpha1.HTTPSourceList
	if err := r.List(ctx, &list, client.InNamespace(target.Namespace)); err != nil {
		return nil, err
	}
	var names []string
	for _, s := range list.Items {
		if s.Spec.Test.TargetRef.Name == target.Name {
			names = append(names, s.Name)
		}
	}
	return names, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *TestTargetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&nettestv1alpha1.TestTarget{}).
		Named("testtarget").
		Complete(r)
}
