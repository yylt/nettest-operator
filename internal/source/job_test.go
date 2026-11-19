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
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
)

func TestBuildJobOwnsTheExecutorContainer(t *testing.T) {
	src := testSource(basicCase())
	src.Spec.Environment.JobTemplate = &nettestv1alpha1.JobTemplate{
		Metadata: nettestv1alpha1.MetadataTemplate{
			Labels:      map[string]string{"team": "net"},
			Annotations: map[string]string{"note": "x"},
		},
		Spec: nettestv1alpha1.JobTemplateSpec{
			Template: &nettestv1alpha1.PodTemplate{
				Metadata: nettestv1alpha1.MetadataTemplate{Labels: map[string]string{"pod": "y"}},
				Spec: nettestv1alpha1.PodSpecTemplate{
					HostNetwork:    true,
					DNSPolicy:      corev1.DNSClusterFirstWithHostNet,
					NodeSelector:   map[string]string{"kubernetes.io/os": "linux"},
					InitContainers: []corev1.Container{{Name: "wait", Image: "busybox:1.36"}},
					Volumes:        []corev1.Volume{{Name: "extra", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
				},
			},
		},
	}

	job := BuildJob(src, "nettest-src", "run-1", JobOptions{
		Image:            "registry.test/nettest-http-executor:1",
		ExecutionTimeout: 10 * time.Minute,
	})

	if job.Name != JobName(string(src.UID), "run-1") {
		t.Fatalf("job name = %q", job.Name)
	}
	if job.Labels["team"] != "net" || job.Labels["nettest.io/run-id"] != "run-1" {
		t.Fatalf("labels = %+v", job.Labels)
	}

	spec := job.Spec.Template.Spec
	if !spec.HostNetwork {
		t.Fatalf("hostNetwork was dropped")
	}
	if spec.DNSPolicy != corev1.DNSClusterFirstWithHostNet {
		t.Fatalf("dnsPolicy = %q", spec.DNSPolicy)
	}
	if spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatalf("restartPolicy = %q, want Never", spec.RestartPolicy)
	}
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
		t.Fatalf("backoffLimit must be 0 so a request is never replayed")
	}
	if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != 600 {
		t.Fatalf("activeDeadlineSeconds = %v", job.Spec.ActiveDeadlineSeconds)
	}

	// Exactly one executor container, appended last, with operator-owned
	// command and config mount.
	if len(spec.Containers) != 1 {
		t.Fatalf("got %d containers, want 1", len(spec.Containers))
	}
	exec := spec.Containers[0]
	if exec.Name != nettestv1alpha1.ExecutorContainerName {
		t.Fatalf("container name = %q", exec.Name)
	}
	if exec.Image != "registry.test/nettest-http-executor:1" {
		t.Fatalf("image = %q", exec.Image)
	}
	if len(exec.Command) != 1 || exec.Command[0] != "/http-executor" {
		t.Fatalf("command = %v", exec.Command)
	}
	if len(exec.Args) != 2 || exec.Args[0] != "--config" || exec.Args[1] != nettestv1alpha1.ExecutorConfigPath {
		t.Fatalf("args = %v", exec.Args)
	}
	if len(exec.VolumeMounts) != 1 || exec.VolumeMounts[0].Name != "nettest-run-config" {
		t.Fatalf("mounts = %+v", exec.VolumeMounts)
	}

	// The run config volume comes first so user volumes cannot shadow it.
	if len(spec.Volumes) != 2 || spec.Volumes[0].Name != "nettest-run-config" {
		t.Fatalf("volumes = %+v", spec.Volumes)
	}
	if spec.Volumes[0].ConfigMap == nil ||
		spec.Volumes[0].ConfigMap.Name != ConfigMapName(string(src.UID), "run-1") {
		t.Fatalf("run config volume does not reference the run config map")
	}
}

func TestBuildJobDefaults(t *testing.T) {
	src := testSource(basicCase())
	job := BuildJob(src, "ns", "run-2", JobOptions{Image: "img"})

	spec := job.Spec.Template.Spec
	if spec.HostNetwork || spec.DNSPolicy != "" {
		t.Fatalf("unexpected pod spec defaults: %+v", spec)
	}
	if len(spec.InitContainers) != 0 || len(spec.Volumes) != 1 {
		t.Fatalf("unexpected volumes/init containers: %+v", spec)
	}
	if job.Spec.Template.Spec.Containers[0].Resources.Limits != nil {
		t.Fatalf("executor resources should be unset by default")
	}
}

func TestBuildConfigMapRoundTripsTheRunConfig(t *testing.T) {
	cfg := &protocol.RunConfig{
		Version:      protocol.Version,
		RunID:        "run-3",
		SourceUID:    "uid-source",
		ConfigDigest: "digest",
		Cases: []protocol.Case{{
			Name:        "c",
			Request:     protocol.Request{URL: "http://example.test/", TimeoutMs: 1000},
			RepeatCount: 1,
			Assertions:  []string{"response.status == 200"},
		}},
	}

	cm, err := BuildConfigMap("ns", "uid-source", "run-3", cfg)
	if err != nil {
		t.Fatalf("BuildConfigMap: %v", err)
	}
	if cm.Name != ConfigMapName("uid-source", "run-3") {
		t.Fatalf("name = %q", cm.Name)
	}

	var back protocol.RunConfig
	if err := json.Unmarshal([]byte(cm.Data["run.json"]), &back); err != nil {
		t.Fatalf("run.json is not valid JSON: %v", err)
	}
	if back.RunID != cfg.RunID || back.Cases[0].Request.URL != cfg.Cases[0].Request.URL {
		t.Fatalf("round trip lost data: %+v", back)
	}
}

func TestEnsureConfigMapRejectsAForeignObject(t *testing.T) {
	cfg := &protocol.RunConfig{Version: protocol.Version, RunID: "run-4", SourceUID: "uid"}
	desired, err := BuildConfigMap("ns", "uid", "run-4", cfg)
	if err != nil {
		t.Fatalf("BuildConfigMap: %v", err)
	}

	if err := EnsureConfigMap(nil, desired, "uid", "run-4"); err != nil {
		t.Fatalf("a missing object must be acceptable: %v", err)
	}

	foreign := desired.DeepCopy()
	foreign.Labels["nettest.io/run-id"] = "other"
	if err := EnsureConfigMap(foreign, desired, "uid", "run-4"); err == nil {
		t.Fatalf("a foreign ConfigMap was accepted")
	}
}

func TestNamesAreDNSAndCollisionResistant(t *testing.T) {
	a := JobName("uid", "20261119T120000-abc123")
	b := JobName("uid", "20261119T120001-def456")
	if a == b {
		t.Fatalf("different runs produced the same Job name")
	}
	for _, n := range []string{a, b} {
		if len(n) > 63 {
			t.Fatalf("name %q exceeds 63 characters", n)
		}
		if strings.ContainsAny(n, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_.") {
			t.Fatalf("name %q is not DNS-safe", n)
		}
	}
}

func TestDeadlineClamping(t *testing.T) {
	if got := DeadlineFor(0); got != limits.DefaultExecutionTimeout {
		t.Fatalf("zero deadline = %v", got)
	}
	if got := DeadlineFor(100 * time.Hour); got != limits.MaxExecutionTimeout {
		t.Fatalf("over-cap deadline = %v", got)
	}
	if got := DeadlineFor(2 * time.Minute); got != 2*time.Minute {
		t.Fatalf("in-range deadline = %v", got)
	}
	if got := PrepareTimeoutFor(0); got != limits.DefaultPrepareTimeout {
		t.Fatalf("zero prepare timeout = %v", got)
	}
}
