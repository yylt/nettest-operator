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
	"encoding/json"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/remote"
)

// clusterScopedKinds is a deny list of well-known cluster-scoped kinds. The
// authoritative scope check happens at reconciliation time against the target
// cluster's discovery data; this list catches the obvious mistakes when the
// template is admitted, before any cluster is contacted.
var clusterScopedKinds = map[string]string{
	"CustomResourceDefinition":       "cluster-scoped",
	"ClusterRole":                    "cluster-scoped",
	"ClusterRoleBinding":             "cluster-scoped",
	"GatewayClass":                   "cluster-scoped",
	"PriorityClass":                  "cluster-scoped",
	"StorageClass":                   "cluster-scoped",
	"PersistentVolume":               "cluster-scoped",
	"Namespace":                      "cluster-scoped",
	"Node":                           "cluster-scoped",
	"APIService":                     "cluster-scoped",
	"ValidatingWebhookConfiguration": "cluster-scoped",
	"MutatingWebhookConfiguration":   "cluster-scoped",
	"IngressClass":                   "cluster-scoped",
	"RuntimeClass":                   "cluster-scoped",
	"CSIDriver":                      "cluster-scoped",
	"CSINode":                        "cluster-scoped",
	"VolumeAttachment":               "cluster-scoped",
	"PodSecurityPolicy":              "cluster-scoped",
	"CertificateSigningRequest":      "cluster-scoped",
	"TokenReview":                    "cluster-scoped",
	"SubjectAccessReview":            "cluster-scoped",
	"SelfSubjectAccessReview":        "cluster-scoped",
	"SelfSubjectRulesReview":         "cluster-scoped",
	"ComponentStatus":                "cluster-scoped",
}

func rejectClusterScoped(kind string) error {
	if reason, ok := clusterScopedKinds[kind]; ok {
		return fmt.Errorf("kind %s is %s and is not allowed in a test namespace", kind, reason)
	}
	return nil
}

// decodeManifest turns a RawExtension into a generic map, preserving unknown
// fields exactly as the user wrote them.
func decodeManifest(tmpl nettestv1alpha1.ResourceTemplate) (map[string]any, error) {
	raw := tmpl.Manifest.Raw
	if len(raw) == 0 {
		return nil, fmt.Errorf("manifest is empty")
	}
	obj := map[string]any{}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	return obj, nil
}

// parseAPIVersion splits a manifest's apiVersion into group and version. The
// group may be empty, as it is for core/v1 objects.
func parseAPIVersion(apiVersion string) (schema.GroupVersion, error) {
	parts := strings.Split(apiVersion, "/")
	switch len(parts) {
	case 1:
		if parts[0] == "" {
			return schema.GroupVersion{}, fmt.Errorf("invalid apiVersion %q", apiVersion)
		}
		return schema.GroupVersion{Version: parts[0]}, nil
	case 2:
		if parts[0] == "" || parts[1] == "" {
			return schema.GroupVersion{}, fmt.Errorf("invalid apiVersion %q", apiVersion)
		}
		return schema.GroupVersion{Group: parts[0], Version: parts[1]}, nil
	default:
		return schema.GroupVersion{}, fmt.Errorf("invalid apiVersion %q", apiVersion)
	}
}

// reservedConflicts reports reserved annotation keys the manifest sets itself.
func reservedConflicts(meta map[string]any) []string {
	ann, _ := meta["annotations"].(map[string]any)
	if len(ann) == 0 {
		return nil
	}
	var found []string
	for _, k := range []string{remote.ManagedByAnnotation, remote.ResourceIDAnnotation} {
		if _, ok := ann[k]; ok {
			found = append(found, k)
		}
	}
	return found
}
