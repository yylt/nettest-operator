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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/remote"
)

// NamespaceResourceID is the ledger id reserved for the test namespace.
const NamespaceResourceID = "namespace"

// corev1Namespace renders the namespace object for Create mode.
//
// The ownership marker is what lets a later reconciliation tell "the namespace I
// created last time" from "a namespace that was already there": without it the
// operator could only choose between adopting everything and failing every
// second reconcile.
func corev1Namespace(spec nettestv1alpha1.NamespaceSpec, ownerUID string) *corev1.Namespace {
	annotations := map[string]string{}
	for k, v := range spec.Annotations {
		annotations[k] = v
	}
	annotations[remote.ManagedByAnnotation] = ownerUID
	annotations[remote.ResourceIDAnnotation] = NamespaceResourceID

	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:        spec.Name,
			Labels:      spec.Labels,
			Annotations: annotations,
		},
	}
}
