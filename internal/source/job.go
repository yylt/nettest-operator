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
	"encoding/json"
	"fmt"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
)

// ConfigMapName is the deterministic name of a round's configuration object, so
// a restarted operator looks for the same object instead of creating a second
// one.
func ConfigMapName(ownerUID, runID string) string {
	return "nettest-run-" + shortID(runID)
}

// JobName is the deterministic name of a round's Job.
func JobName(ownerUID, runID string) string {
	return "nettest-run-" + shortID(runID)
}

// shortID derives a DNS-safe, stable suffix from a run id.
func shortID(runID string) string {
	const maxLen = 40
	out := make([]rune, 0, len(runID))
	for _, r := range runID {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			out = append(out, r)
		case r >= 'A' && r <= 'Z':
			out = append(out, r+('a'-'A'))
		case r == '-':
			out = append(out, r)
		default:
			out = append(out, '-')
		}
	}
	s := string(out)
	if len(s) > maxLen {
		s = s[len(s)-maxLen:]
	}
	return s
}

// BuildConfigMap renders the per-run configuration object.
func BuildConfigMap(namespace, ownerUID, runID string, cfg *protocol.RunConfig) (*corev1.ConfigMap, error) {
	payload, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal run config: %w", err)
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName(ownerUID, runID),
			Namespace: namespace,
			Labels: map[string]string{
				"nettest.io/run-id":    runID,
				"nettest.io/owner-uid": ownerUID,
			},
			Annotations: map[string]string{
				"nettest.io/config-digest": cfg.ConfigDigest,
			},
		},
		Data: map[string]string{"run.json": string(payload)},
	}, nil
}

// JobOptions carries what the operator decides about the execution Job.
type JobOptions struct {
	// Image is the http-executor image.
	Image string

	// ExecutionTimeout bounds the whole Job.
	ExecutionTimeout time.Duration
}

// BuildJob renders the execution Job.
//
// The executor container's command, args, config volume and mount are owned by
// the operator. Job retry behaviour is fixed: a request is never replayed
// automatically.
func BuildJob(src *nettestv1alpha1.HTTPSource, namespace, runID string, opts JobOptions) *batchv1.Job {
	tmpl := src.Spec.Environment.JobTemplate

	var jobLabels, jobAnn, podLabels, podAnn map[string]string
	var podSpec nettestv1alpha1.PodSpecTemplate
	if tmpl != nil {
		jobLabels = tmpl.Metadata.Labels
		jobAnn = tmpl.Metadata.Annotations
		if tmpl.Spec.Template != nil {
			podLabels = tmpl.Spec.Template.Metadata.Labels
			podAnn = tmpl.Spec.Template.Metadata.Annotations
			podSpec = tmpl.Spec.Template.Spec
		}
	}

	labels := map[string]string{
		"nettest.io/run-id":    runID,
		"nettest.io/owner-uid": string(src.UID),
	}
	for k, v := range jobLabels {
		labels[k] = v
	}

	podLabelsMerged := map[string]string{
		"nettest.io/run-id":    runID,
		"nettest.io/owner-uid": string(src.UID),
	}
	for k, v := range podLabels {
		podLabelsMerged[k] = v
	}

	executor := corev1.Container{
		Name:    nettestv1alpha1.ExecutorContainerName,
		Image:   opts.Image,
		Command: []string{"/http-executor"},
		Args:    []string{"--config", nettestv1alpha1.ExecutorConfigPath},
		VolumeMounts: []corev1.VolumeMount{{
			Name:      "nettest-run-config",
			MountPath: "/etc/nettest",
			ReadOnly:  true,
		}},
	}
	if podSpec.ExecutorResources != nil {
		executor.Resources = *podSpec.ExecutorResources
	}

	volumes := append([]corev1.Volume{{
		Name: "nettest-run-config",
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: ConfigMapName(string(src.UID), runID),
				},
			},
		},
	}}, podSpec.Volumes...)

	deadline := int64(opts.ExecutionTimeout.Seconds())
	backoff := int32(0)

	podTemplate := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      podLabelsMerged,
			Annotations: podAnn,
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			HostNetwork:                   podSpec.HostNetwork,
			DNSPolicy:                     podSpec.DNSPolicy,
			DNSConfig:                     podSpec.DNSConfig,
			NodeSelector:                  podSpec.NodeSelector,
			Affinity:                      podSpec.Affinity,
			Tolerations:                   podSpec.Tolerations,
			ServiceAccountName:            podSpec.ServiceAccountName,
			SecurityContext:               podSpec.SecurityContext,
			PriorityClassName:             podSpec.PriorityClassName,
			TerminationGracePeriodSeconds: podSpec.TerminationGracePeriodSeconds,
			InitContainers:                podSpec.InitContainers,
			// The executor container is appended last so that a user's init
			// containers still gate it.
			Containers: []corev1.Container{executor},
			Volumes:    volumes,
		},
	}

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        JobName(string(src.UID), runID),
			Namespace:   namespace,
			Labels:      labels,
			Annotations: jobAnn,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:          &backoff,
			ActiveDeadlineSeconds: &deadline,
			Template:              podTemplate,
		},
	}
}

// EnsureConfigMap creates the run configuration if it is absent, and otherwise
// verifies that the existing object belongs to the same round.
func EnsureConfigMap(existing *corev1.ConfigMap, desired *corev1.ConfigMap, ownerUID, runID string) error {
	if existing == nil {
		return nil
	}
	if existing.Labels["nettest.io/run-id"] != runID || existing.Labels["nettest.io/owner-uid"] != ownerUID {
		return fmt.Errorf("object %q exists but belongs to a different run", desired.Name)
	}
	return nil
}

// IsAlreadyExists reports a create conflict.
func IsAlreadyExists(err error) bool {
	return apierrors.IsAlreadyExists(err)
}

// DeadlineFor converts an execution timeout into the Job deadline, clamping it
// to the documented maximum.
func DeadlineFor(d time.Duration) time.Duration {
	if d <= 0 {
		return limits.DefaultExecutionTimeout
	}
	if d > limits.MaxExecutionTimeout {
		return limits.MaxExecutionTimeout
	}
	return d
}

// PrepareTimeoutFor converts a prepare timeout, defaulting and bounding it.
func PrepareTimeoutFor(d time.Duration) time.Duration {
	if d <= 0 {
		return limits.DefaultPrepareTimeout
	}
	return d
}
