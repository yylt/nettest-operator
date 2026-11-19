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
	"io"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/cond"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
	"github.com/yylt/nettest-operator/internal/provision"
	"github.com/yylt/nettest-operator/internal/remote"
	"github.com/yylt/nettest-operator/internal/source"
)

// SourceFinalizer guards cleanup of the execution resources this source owns.
const SourceFinalizer = "nettest.io/source-cleanup"

// HTTPSourceReconciler reconciles a HTTPSource object
type HTTPSourceReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// Pool caches clients per kubeconfig content hash.
	Pool *remote.Pool

	// CEL is the shared expression environment.
	CEL *cel.Env

	// ExecutorImage is the http-executor image used when the source does not
	// pin one.
	ExecutorImage string
}

// +kubebuilder:rbac:groups=nettest.io,resources=httpsources,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=nettest.io,resources=httpsources/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=nettest.io,resources=httpsources/finalizers,verbs=update
// +kubebuilder:rbac:groups=nettest.io,resources=testtargets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods/log,verbs=get

// Reconcile drives one HTTPSource through one round of execution.
func (r *HTTPSourceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	var src nettestv1alpha1.HTTPSource
	if err := r.Get(ctx, req.NamespacedName, &src); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !src.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, &src)
	}

	if !controllerutil.ContainsFinalizer(&src, SourceFinalizer) {
		controllerutil.AddFinalizer(&src, SourceFinalizer)
		if err := r.Update(ctx, &src); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	// environment is immutable. Like the target side, this is enforced at
	// reconciliation time because there is no admission webhook.
	envDigest, err := cond.Digest(source.EnvironmentDigestInput(&src))
	if err != nil {
		return ctrl.Result{}, err
	}
	if src.Status.EnvironmentDigest != "" && src.Status.EnvironmentDigest != envDigest {
		r.setCondition(&src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonEnvironmentConflict,
			"spec.environment is immutable; delete and recreate the HTTPSource to change it")
		return ctrl.Result{}, r.updateStatus(ctx, &src)
	}
	src.Status.EnvironmentDigest = envDigest

	res, recErr := r.reconcileOnce(ctx, &src)
	if recErr != nil {
		log.Error(recErr, "Reconcile failed", "name", src.Name)
	}
	if serr := r.updateStatus(ctx, &src); serr != nil {
		return ctrl.Result{}, serr
	}
	return res, recErr
}

func (r *HTTPSourceReconciler) reconcileOnce(ctx context.Context, src *nettestv1alpha1.HTTPSource) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	// TODO(step4): this scheduling is a deliberate placeholder for the
	// snapshot and queue semantics of design step 4. Until then a round is
	// dispatched only when nothing is in flight and the configuration digest
	// differs from the last dispatched one, which stops a reconcile loop from
	// starting a second Job for the same configuration.
	configDigest, err := cond.Digest(source.DigestInput(src))
	if err != nil {
		return ctrl.Result{}, err
	}

	kubeconfig, err := r.kubeconfigFor(ctx, src.Namespace, src.Spec.Environment.Connection)
	if err != nil {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonPrepareFailed, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}

	remoteClient, err := r.Pool.Acquire(kubeconfig)
	if err != nil {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonPrepareFailed, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}
	defer r.Pool.Release(remoteClient)

	ns := src.Spec.Environment.Namespace
	if ns.Name == "" {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonPrepareFailed, "spec.environment.namespace.name is required")
		return ctrl.Result{}, nil
	}
	// The recorded UID lives in the source's status rather than in a ledger:
	// the source owns no provisioned objects, only its own execution resources,
	// which are already tracked by deterministic name.
	_, nsUID, err := provision.EnsureNamespace(
		ctx, remoteClient, ns, string(src.UID), src.Status.NamespaceUID)
	if err != nil {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonPrepareFailed, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}
	src.Status.NamespaceUID = nsUID

	// Expired rounds are removed before anything else, so a long-lived source
	// does not accumulate Jobs forever.
	r.reapExpiredRuns(ctx, src, remoteClient)

	// A round already in flight is polled, never replaced.
	if src.Status.CurrentRun != nil && !isTerminal(src.Status.CurrentRun.Phase) {
		return r.advanceRun(ctx, src, remoteClient, configDigest)
	}

	if src.Status.DispatchedDigest == configDigest {
		// Nothing to do, but Ready must keep reporting the verdict of the last
		// round rather than becoming True just because this reconcile found no
		// work: a source whose assertions fail is not Ready.
		r.setReadyFromLatest(src)
		return ctrl.Result{}, nil
	}

	target, err := r.targetFor(ctx, src)
	if err != nil {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonPrepareFailed, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}

	// The target must be Ready before a Job exists, and its deletion must not
	// race a new round.
	if !target.DeletionTimestamp.IsZero() {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonTargetDeleting, "the referenced TestTarget is being deleted")
		return ctrl.Result{}, nil
	}
	if !cond.IsTrue(target.Status.Conditions, nettestv1alpha1.ConditionReady) {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonTargetNotReady, "the referenced TestTarget is not Ready yet")
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	runID := newRunID(src)
	cfg, err := source.BuildRunConfig(r.CEL, src, runID, configDigest, target.Status.Outputs)
	if err != nil {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonCasesInvalid, provision.SanitizeMessage(err))
		return ctrl.Result{}, nil
	}

	now := metav1.Now()
	src.Status.CurrentRun = &nettestv1alpha1.RunStatus{
		RunID:        runID,
		Generation:   src.Generation,
		ConfigDigest: configDigest,
		TargetUID:    string(target.UID),
		Outputs:      target.Status.Outputs,
		Phase:        nettestv1alpha1.RunPreparing,
		StartedAt:    &now,
	}
	// The digest is recorded before the Job is created, so a crash cannot
	// dispatch the same configuration twice on restart.
	src.Status.DispatchedDigest = configDigest

	log.Info("Prepared execution round", "name", src.Name, "runID", runID, "cases", len(cfg.Cases))

	return r.dispatch(ctx, src, remoteClient, cfg)
}

// dispatch creates the run configuration and the Job.
func (r *HTTPSourceReconciler) dispatch(
	ctx context.Context,
	src *nettestv1alpha1.HTTPSource,
	remoteClient *remote.Client,
	cfg *protocol.RunConfig,
) (ctrl.Result, error) {
	ns := src.Spec.Environment.Namespace.Name
	runID := cfg.RunID

	cm, err := source.BuildConfigMap(ns, string(src.UID), runID, cfg)
	if err != nil {
		return r.failRun(src, nettestv1alpha1.ReasonPrepareFailed, err)
	}

	existing, err := remoteClient.Typed.CoreV1().ConfigMaps(ns).Get(ctx, cm.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if _, cerr := remoteClient.Typed.CoreV1().ConfigMaps(ns).Create(ctx, cm, metav1.CreateOptions{}); cerr != nil &&
			!apierrors.IsAlreadyExists(cerr) {
			return r.failRun(src, nettestv1alpha1.ReasonPrepareFailed, cerr)
		}
	case err != nil:
		return r.failRun(src, nettestv1alpha1.ReasonPrepareFailed, err)
	default:
		// A deterministic name means a restart finds the same object instead of
		// creating a second one.
		if cerr := source.EnsureConfigMap(existing, cm, string(src.UID), runID); cerr != nil {
			return r.failRun(src, nettestv1alpha1.ReasonPrepareFailed, cerr)
		}
	}

	job := source.BuildJob(src, ns, runID, source.JobOptions{
		Image:            r.executorImage(),
		ExecutionTimeout: source.DeadlineFor(durationOf(src.Spec.Test.ExecutionTimeout)),
	})

	existingJob, err := remoteClient.Typed.BatchV1().Jobs(ns).Get(ctx, job.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if _, cerr := remoteClient.Typed.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{}); cerr != nil &&
			!apierrors.IsAlreadyExists(cerr) {
			return r.failRun(src, nettestv1alpha1.ReasonPrepareFailed, cerr)
		}
	case err != nil:
		return r.failRun(src, nettestv1alpha1.ReasonPrepareFailed, err)
	default:
		if existingJob.Labels["nettest.io/run-id"] != runID {
			return r.failRun(src, nettestv1alpha1.ReasonPrepareFailed,
				fmt.Errorf("Job %q exists but belongs to a different run", job.Name))
		}
	}

	src.Status.CurrentRun.Phase = nettestv1alpha1.RunRunning
	src.Status.ExecutionResources = append(src.Status.ExecutionResources,
		nettestv1alpha1.ExecutionResource{
			RunID:     runID,
			Kind:      "Job",
			Name:      job.Name,
			CreatedAt: &metav1.Time{Time: time.Now()},
		},
		nettestv1alpha1.ExecutionResource{
			RunID:     runID,
			Kind:      "ConfigMap",
			Name:      cm.Name,
			CreatedAt: &metav1.Time{Time: time.Now()},
		},
	)
	r.setCondition(src, nettestv1alpha1.ConditionRunInProgress, metav1.ConditionTrue,
		nettestv1alpha1.ReasonIdle, "the execution Job is running")

	return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
}

// advanceRun polls the Job and, once it is terminal, reads the executor log.
func (r *HTTPSourceReconciler) advanceRun(
	ctx context.Context,
	src *nettestv1alpha1.HTTPSource,
	remoteClient *remote.Client,
	configDigest string,
) (ctrl.Result, error) {
	ns := src.Spec.Environment.Namespace.Name
	run := src.Status.CurrentRun

	// Preparation is bounded independently of the Job.
	prepareTimeout := source.PrepareTimeoutFor(durationOf(src.Spec.Test.PrepareTimeout))
	if run.StartedAt != nil && run.Phase == nettestv1alpha1.RunPreparing &&
		time.Since(run.StartedAt.Time) > prepareTimeout {
		return r.finishRun(src, nettestv1alpha1.RunError, nettestv1alpha1.ReasonPrepareTimeout,
			"preparation did not finish within prepareTimeout")
	}

	job, err := remoteClient.Typed.BatchV1().Jobs(ns).Get(ctx, source.JobName(string(src.UID), run.RunID), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// The Job is gone: the round cannot be completed, and that is reported
		// rather than silently retried.
		return r.finishRun(src, nettestv1alpha1.RunError, nettestv1alpha1.ReasonResultsUnavailable,
			"the execution Job no longer exists")
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	if jobTerminalReason(job) == "" {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	// Only the executor container's log is read, and only once the Job is
	// terminal: an in-flight log is not an ordered record stream.
	logText, err := r.executorLog(ctx, remoteClient, ns, job.Name)
	if err != nil {
		return r.finishRun(src, nettestv1alpha1.RunError, nettestv1alpha1.ReasonResultsUnavailable,
			provision.SanitizeMessage(err))
	}

	cfg := &protocol.RunConfig{
		Version:      protocol.Version,
		RunID:        run.RunID,
		SourceUID:    string(src.UID),
		ConfigDigest: configDigest,
	}

	parsed, parseErr := source.ParseResults(logText, cfg)
	if parseErr != nil {
		reason := nettestv1alpha1.ReasonProtocolInvalid
		switch {
		case errors.Is(parseErr, source.ErrResultsUnavailable):
			reason = nettestv1alpha1.ReasonResultsUnavailable
		case errors.Is(parseErr, source.ErrResultsTooLarge):
			reason = nettestv1alpha1.ReasonResultsTooLarge
		}
		// Completed cases are still shown even when the round cannot be
		// completed; the verdict is Error, never a fabricated success.
		run.Cases = parsed.Cases
		return r.finishRun(src, nettestv1alpha1.RunError, reason, provision.SanitizeMessage(parseErr))
	}

	now := metav1.Now()
	run.Cases = parsed.Cases
	run.Phase = parsed.Phase
	run.Message = parsed.Message
	run.FinishedAt = &now
	src.Status.CurrentRun = nil

	r.appendHistory(src, *run)

	switch parsed.Phase {
	case nettestv1alpha1.RunSucceeded:
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionTrue,
			nettestv1alpha1.ReasonRunSucceeded, "the latest round passed every assertion")
	case nettestv1alpha1.RunFailed:
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonRunFailed, "at least one assertion was false")
	default:
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonRunError, "the round could not produce a verdict")
	}
	r.setCondition(src, nettestv1alpha1.ConditionRunInProgress, metav1.ConditionFalse,
		nettestv1alpha1.ReasonIdle, "no round is in flight")

	return ctrl.Result{}, nil
}

func (r *HTTPSourceReconciler) finishRun(
	src *nettestv1alpha1.HTTPSource,
	phase nettestv1alpha1.RunPhase,
	reason, message string,
) (ctrl.Result, error) {
	run := src.Status.CurrentRun
	now := metav1.Now()
	if run != nil {
		run.Phase = phase
		run.Message = message
		run.FinishedAt = &now
		r.appendHistory(src, *run)
		src.Status.CurrentRun = nil
	}
	r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse, reason, message)
	r.setCondition(src, nettestv1alpha1.ConditionRunInProgress, metav1.ConditionFalse,
		nettestv1alpha1.ReasonIdle, "no round is in flight")
	return ctrl.Result{}, nil
}

func (r *HTTPSourceReconciler) failRun(
	src *nettestv1alpha1.HTTPSource,
	reason string,
	err error,
) (ctrl.Result, error) {
	return r.finishRun(src, nettestv1alpha1.RunError, reason, provision.SanitizeMessage(err))
}

// reapExpiredRuns deletes the execution resources of rounds older than
// spec.retention.executionResourcesTTL.
//
// Only finished rounds are considered: an in-flight round owns a Job that is
// still producing results. The literal "0s" disables reaping entirely.
func (r *HTTPSourceReconciler) reapExpiredRuns(
	ctx context.Context,
	src *nettestv1alpha1.HTTPSource,
	remoteClient *remote.Client,
) {
	log := ctrl.LoggerFrom(ctx)

	ttl, permanent := limits.DefaultExecutionResourcesTTL, false
	if src.Spec.Retention != nil && src.Spec.Retention.ExecutionResourcesTTL != nil {
		parsed, isPermanent, err := limits.ParseTTL(string(*src.Spec.Retention.ExecutionResourcesTTL))
		switch {
		case err != nil:
			log.Error(err, "Could not parse executionResourcesTTL, keeping resources", "value",
				string(*src.Spec.Retention.ExecutionResourcesTTL))
			return
		default:
			ttl, permanent = parsed, isPermanent
		}
	}
	if permanent {
		return
	}

	ns := src.Spec.Environment.Namespace.Name
	cutoff := time.Now().Add(-ttl)
	keep := map[string]struct{}{}
	if src.Status.CurrentRun != nil {
		keep[src.Status.CurrentRun.RunID] = struct{}{}
	}

	// Rounds still listed in history are recent by construction, except when
	// historyLimit keeps a round alive past its TTL; the timestamp decides.
	for _, h := range src.Status.History {
		if h.FinishedAt == nil || h.FinishedAt.After(cutoff) {
			keep[h.RunID] = struct{}{}
		}
	}

	propagation := metav1.DeletePropagationBackground
	for _, entry := range src.Status.ExecutionResources {
		if _, pinned := keep[entry.RunID]; pinned {
			continue
		}
		if entry.CreatedAt != nil && entry.CreatedAt.After(cutoff) {
			continue
		}
		switch entry.Kind {
		case "Job":
			err := remoteClient.Typed.BatchV1().Jobs(ns).Delete(ctx, entry.Name, metav1.DeleteOptions{
				PropagationPolicy: &propagation,
			})
			if err != nil && !apierrors.IsNotFound(err) {
				log.Error(err, "Could not delete expired Job", "job", entry.Name)
			}
		case "ConfigMap":
			err := remoteClient.Typed.CoreV1().ConfigMaps(ns).Delete(ctx, entry.Name, metav1.DeleteOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				log.Error(err, "Could not delete expired run ConfigMap", "configMap", entry.Name)
			}
		}
	}

	// The index is bounded by the same rule, so it cannot grow without limit
	// when a source runs for weeks.
	kept := make([]nettestv1alpha1.ExecutionResource, 0, len(src.Status.ExecutionResources))
	for _, entry := range src.Status.ExecutionResources {
		if _, pinned := keep[entry.RunID]; pinned {
			kept = append(kept, entry)
			continue
		}
		if entry.CreatedAt != nil && entry.CreatedAt.After(cutoff) {
			kept = append(kept, entry)
		}
	}
	src.Status.ExecutionResources = kept
}

// executorLog reads the executor container log of the Job's Pod.
func (r *HTTPSourceReconciler) executorLog(
	ctx context.Context,
	remoteClient *remote.Client,
	namespace, jobName string,
) (string, error) {
	pods, err := remoteClient.Typed.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "job-name=" + jobName,
	})
	if err != nil {
		return "", err
	}
	if len(pods.Items) == 0 {
		return "", fmt.Errorf("no Pod exists for Job %q: its log is no longer retrievable", jobName)
	}

	// The newest Pod carries the verdict.
	pod := pods.Items[0]
	for _, p := range pods.Items[1:] {
		if p.CreationTimestamp.After(pod.CreationTimestamp.Time) {
			pod = p
		}
	}

	stream, err := remoteClient.Typed.CoreV1().Pods(namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
		Container: nettestv1alpha1.ExecutorContainerName,
		// Not following: the round is already terminal, so the stream is
		// complete.
		Follow: false,
	}).Stream(ctx)
	if err != nil {
		return "", fmt.Errorf("read executor log: %w", err)
	}
	defer func() { _ = stream.Close() }()

	buf := make([]byte, 0, 64*1024)
	chunk := make([]byte, 32*1024)
	for {
		n, readErr := stream.Read(chunk)
		if n > 0 {
			if len(buf)+n > limits.MaxExecutorLogBytes {
				return "", fmt.Errorf("%w: the executor log exceeds %d bytes",
					source.ErrResultsTooLarge, limits.MaxExecutorLogBytes)
			}
			buf = append(buf, chunk[:n]...)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			break
		}
	}
	return string(buf), nil
}

// jobTerminalReason reports why a Job is finished, or "" if it is not.
func jobTerminalReason(job *batchv1.Job) string {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return "Complete"
		case batchv1.JobFailed:
			return "Failed"
		}
	}
	return ""
}

func isTerminal(phase nettestv1alpha1.RunPhase) bool {
	switch phase {
	case nettestv1alpha1.RunSucceeded, nettestv1alpha1.RunFailed, nettestv1alpha1.RunError:
		return true
	}
	return false
}

// appendHistory stores a completed round, newest first, bounded by
// historyLimit.
func (r *HTTPSourceReconciler) appendHistory(src *nettestv1alpha1.HTTPSource, run nettestv1alpha1.RunStatus) {
	src.Status.History = append([]nettestv1alpha1.RunStatus{run}, src.Status.History...)

	limit := limits.DefaultHistoryLimit
	if src.Spec.HistoryLimit != nil && *src.Spec.HistoryLimit > 0 {
		limit = *src.Spec.HistoryLimit
	}
	if limit > limits.MaxHistoryLimit {
		limit = limits.MaxHistoryLimit
	}
	if len(src.Status.History) > limit {
		src.Status.History = src.Status.History[:limit]
	}
}

// setReadyFromLatest reports the verdict of the most recent completed round.
func (r *HTTPSourceReconciler) setReadyFromLatest(src *nettestv1alpha1.HTTPSource) {
	if len(src.Status.History) == 0 {
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonIdle, "no round has completed yet")
		return
	}
	latest := src.Status.History[0]
	switch latest.Phase {
	case nettestv1alpha1.RunSucceeded:
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionTrue,
			nettestv1alpha1.ReasonRunSucceeded, "the latest round passed every assertion")
	case nettestv1alpha1.RunFailed:
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonRunFailed, "the latest round had failing assertions")
	default:
		r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
			nettestv1alpha1.ReasonRunError, "the latest round could not produce a verdict")
	}
}

func (r *HTTPSourceReconciler) targetFor(ctx context.Context, src *nettestv1alpha1.HTTPSource) (*nettestv1alpha1.TestTarget, error) {
	name := src.Spec.Test.TargetRef.Name
	if name == "" {
		return nil, fmt.Errorf("spec.test.targetRef.name is required")
	}
	var target nettestv1alpha1.TestTarget
	if err := r.Get(ctx, types.NamespacedName{Namespace: src.Namespace, Name: name}, &target); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("TestTarget %q not found in namespace %q", name, src.Namespace)
		}
		return nil, err
	}
	return &target, nil
}

func (r *HTTPSourceReconciler) executorImage() string {
	if r.ExecutorImage != "" {
		return r.ExecutorImage
	}
	return "nettest-http-executor:latest"
}

func (r *HTTPSourceReconciler) kubeconfigFor(ctx context.Context, namespace string, ref nettestv1alpha1.ConnectionReference) ([]byte, error) {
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

func (r *HTTPSourceReconciler) setCondition(
	src *nettestv1alpha1.HTTPSource,
	condType string,
	status metav1.ConditionStatus,
	reason, message string,
) {
	src.Status.Conditions = cond.Set(src.Status.Conditions, src.Generation, condType, status, reason, message)
}

func (r *HTTPSourceReconciler) updateStatus(ctx context.Context, src *nettestv1alpha1.HTTPSource) error {
	src.Status.ObservedGeneration = src.Generation
	trimSourceStatus(src)
	return r.Status().Update(ctx, src)
}

// trimSourceStatus enforces the status size cap. Diagnostics are shortened
// first; executionResources survive so that cleanup responsibility is never
// lost to history trimming.
func trimSourceStatus(src *nettestv1alpha1.HTTPSource) {
	if src.Status.CurrentRun != nil {
		trimRun(src.Status.CurrentRun)
	}
	for i := range src.Status.History {
		trimRun(&src.Status.History[i])
	}
}

func trimRun(run *nettestv1alpha1.RunStatus) {
	if len(run.Message) > limits.MaxStatusMessageBytes {
		run.Message = run.Message[:limits.MaxStatusMessageBytes] + "..."
	}
	for i := range run.Cases {
		if len(run.Cases[i].Message) > limits.MaxStatusMessageBytes {
			run.Cases[i].Message = run.Cases[i].Message[:limits.MaxStatusMessageBytes] + "..."
		}
	}
}

// finalize stops the execution Job and removes the objects this source owns.
// An explicitly deleted source is not delayed by the retention period.
func (r *HTTPSourceReconciler) finalize(ctx context.Context, src *nettestv1alpha1.HTTPSource) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	if !controllerutil.ContainsFinalizer(src, SourceFinalizer) {
		return ctrl.Result{}, nil
	}

	kubeconfig, err := r.kubeconfigFor(ctx, src.Namespace, src.Spec.Environment.Connection)
	if err != nil {
		return r.blockSourceCleanup(ctx, src, err)
	}
	remoteClient, err := r.Pool.Acquire(kubeconfig)
	if err != nil {
		return r.blockSourceCleanup(ctx, src, err)
	}
	defer r.Pool.Release(remoteClient)

	ns := src.Spec.Environment.Namespace.Name

	// Stop any in-flight round first, otherwise it can recreate objects after
	// the cleanup pass.
	if src.Status.CurrentRun != nil {
		jobName := source.JobName(string(src.UID), src.Status.CurrentRun.RunID)
		propagation := metav1.DeletePropagationBackground
		delErr := remoteClient.Typed.BatchV1().Jobs(ns).Delete(ctx, jobName, metav1.DeleteOptions{
			PropagationPolicy: &propagation,
		})
		if delErr != nil && !apierrors.IsNotFound(delErr) {
			return r.blockSourceCleanup(ctx, src, delErr)
		}
	}

	// Deterministic names cover resources that never reached the index because
	// the operator crashed between create and record.
	if err := r.deleteRunResources(ctx, remoteClient, src, ns); err != nil {
		return r.blockSourceCleanup(ctx, src, err)
	}

	// Only a namespace the operator created, marked dedicated, and still the
	// same object is removed. A UID mismatch means someone else owns this
	// namespace now, so deleting it would destroy a stranger's workload.
	if src.Spec.Environment.Namespace.Mode == nettestv1alpha1.NamespaceCreate &&
		src.Spec.Environment.Namespace.Dedicated &&
		src.Status.NamespaceUID != "" {
		live, getErr := remoteClient.Typed.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(getErr):
			// Already gone.
		case getErr != nil:
			return r.blockSourceCleanup(ctx, src, getErr)
		case string(live.UID) != src.Status.NamespaceUID:
			return r.blockSourceCleanup(ctx, src, fmt.Errorf(
				"namespace %q now has uid %s but this source created %s: refusing to delete it",
				ns, live.UID, src.Status.NamespaceUID))
		default:
			propagation := metav1.DeletePropagationBackground
			delErr := remoteClient.Typed.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{
				PropagationPolicy: &propagation,
			})
			if delErr != nil && !apierrors.IsNotFound(delErr) {
				return r.blockSourceCleanup(ctx, src, delErr)
			}
		}
	}

	log.Info("Removed execution resources for HTTPSource", "name", src.Name)

	controllerutil.RemoveFinalizer(src, SourceFinalizer)
	return ctrl.Result{}, r.Update(ctx, src)
}

// deleteRunResources removes the Job and ConfigMap of every recorded run by
// deterministic name.
func (r *HTTPSourceReconciler) deleteRunResources(
	ctx context.Context,
	remoteClient *remote.Client,
	src *nettestv1alpha1.HTTPSource,
	namespace string,
) error {
	runIDs := map[string]struct{}{}
	if src.Status.CurrentRun != nil {
		runIDs[src.Status.CurrentRun.RunID] = struct{}{}
	}
	for _, h := range src.Status.History {
		runIDs[h.RunID] = struct{}{}
	}
	for _, e := range src.Status.ExecutionResources {
		runIDs[e.RunID] = struct{}{}
	}

	propagation := metav1.DeletePropagationBackground
	for runID := range runIDs {
		if runID == "" {
			continue
		}
		jobErr := remoteClient.Typed.BatchV1().Jobs(namespace).
			Delete(ctx, source.JobName(string(src.UID), runID), metav1.DeleteOptions{
				PropagationPolicy: &propagation,
			})
		if jobErr != nil && !apierrors.IsNotFound(jobErr) {
			return jobErr
		}
		cmErr := remoteClient.Typed.CoreV1().ConfigMaps(namespace).
			Delete(ctx, source.ConfigMapName(string(src.UID), runID), metav1.DeleteOptions{})
		if cmErr != nil && !apierrors.IsNotFound(cmErr) {
			return cmErr
		}
	}
	return nil
}

func (r *HTTPSourceReconciler) blockSourceCleanup(
	ctx context.Context,
	src *nettestv1alpha1.HTTPSource,
	err error,
) (ctrl.Result, error) {
	// The finalizer stays in place: an unreachable source cluster must not lead
	// to resources being silently orphaned.
	r.setCondition(src, nettestv1alpha1.ConditionSourceReady, metav1.ConditionFalse,
		nettestv1alpha1.ReasonResultsUnavailable, provision.SanitizeMessage(err))
	if uerr := r.updateStatus(ctx, src); uerr != nil {
		return ctrl.Result{}, uerr
	}
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *HTTPSourceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&nettestv1alpha1.HTTPSource{}).
		Named("httpsource").
		Complete(r)
}
