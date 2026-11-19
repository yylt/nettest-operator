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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	"github.com/yylt/nettest-operator/internal/remote"
)

// fakeClient seeds namespaces with explicit UIDs so ownership can be compared.
//
// The fake clientset leaves metadata.uid empty on create, unlike a real API
// server, so a reactor fills it in: without a UID the ownership check could not
// be exercised at all.
func fakeClient(namespaces ...*corev1.Namespace) *remote.Client {
	typed := fake.NewSimpleClientset()
	seq := 0
	typed.PrependReactor("create", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		obj := action.(k8stesting.CreateAction).GetObject().(*corev1.Namespace)
		seq++
		obj.UID = types.UID(fmt.Sprintf("created-uid-%d", seq))
		return false, obj, nil
	})
	for _, ns := range namespaces {
		_, _ = typed.CoreV1().Namespaces().Create(context.Background(), ns, metav1.CreateOptions{})
	}
	return &remote.Client{Typed: typed}
}

func createSpec() nettestv1alpha1.NamespaceSpec {
	return nettestv1alpha1.NamespaceSpec{Name: "nettest-target", Mode: nettestv1alpha1.NamespaceCreate}
}

// TestEnsureNamespaceCreateIsIdempotent pins the defect found on a live cluster:
// the operator created the namespace, then rejected its own namespace on the
// next reconcile and reported ProvisionFailed forever. The recorded UID is the
// fact that makes the second reconcile recognise its own work.
func TestEnsureNamespaceCreateIsIdempotent(t *testing.T) {
	c := fakeClient()
	ctx := context.Background()

	created, uid, err := EnsureNamespace(ctx, c, createSpec(), "uid-owner", "")
	if err != nil {
		t.Fatalf("first EnsureNamespace: %v", err)
	}
	if !created {
		t.Fatalf("first call must report creation")
	}
	if uid == "" {
		t.Fatalf("first call must return the created namespace UID")
	}

	for i := 0; i < 3; i++ {
		created, again, err := EnsureNamespace(ctx, c, createSpec(), "uid-owner", uid)
		if err != nil {
			t.Fatalf("reconcile %d must succeed: %v", i+2, err)
		}
		if created {
			t.Fatalf("reconcile %d must not report creation", i+2)
		}
		if again != uid {
			t.Fatalf("reconcile %d returned uid %q, want %q", i+2, again, uid)
		}
	}
}

func TestEnsureNamespaceCreateRefusesAForeignNamespace(t *testing.T) {
	foreign := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "nettest-target", UID: types.UID("foreign-uid"),
	}}
	c := fakeClient(foreign)

	if _, _, err := EnsureNamespace(context.Background(), c, createSpec(), "uid-owner", "foreign-uid"); err == nil {
		t.Fatalf("Create mode adopted a namespace it does not own")
	}
}

func TestEnsureNamespaceCreateRefusesAnUnrecordedNamespace(t *testing.T) {
	// The marker is present but nothing recorded a UID, which is what a
	// half-finished first apply looks like.
	marked := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:        "nettest-target",
		UID:         types.UID("live-uid"),
		Annotations: map[string]string{remote.ManagedByAnnotation: "uid-owner"},
	}}
	c := fakeClient(marked)

	if _, _, err := EnsureNamespace(context.Background(), c, createSpec(), "uid-owner", ""); err == nil {
		t.Fatalf("a marked namespace with no recorded UID was adopted")
	}
}

func TestEnsureNamespaceCreateRefusesARecreatedNamespace(t *testing.T) {
	// Same name and same marker, different UID: the namespace was deleted and
	// recreated by someone else. Adopting it would mean deleting a stranger's
	// namespace later.
	recreated := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:        "nettest-target",
		UID:         types.UID("new-uid"),
		Annotations: map[string]string{remote.ManagedByAnnotation: "uid-owner"},
	}}
	c := fakeClient(recreated)

	if _, _, err := EnsureNamespace(context.Background(), c, createSpec(), "uid-owner", "old-uid"); err == nil {
		t.Fatalf("a namespace whose UID changed was adopted")
	}
}

func TestEnsureNamespaceCreateRefusesATerminatingNamespace(t *testing.T) {
	c := fakeClient()
	ctx := context.Background()

	_, uid, err := EnsureNamespace(ctx, c, createSpec(), "uid-owner", "")
	if err != nil {
		t.Fatalf("EnsureNamespace: %v", err)
	}

	live, err := c.Typed.CoreV1().Namespaces().Get(ctx, "nettest-target", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	now := metav1.NewTime(time.Now())
	live.DeletionTimestamp = &now
	live.Finalizers = []string{"kubernetes"}
	if _, err := c.Typed.CoreV1().Namespaces().Update(ctx, live, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	if _, _, err := EnsureNamespace(ctx, c, createSpec(), "uid-owner", uid); err == nil {
		t.Fatalf("a terminating namespace was accepted")
	}
}

func TestEnsureNamespaceCreateMarksOwnership(t *testing.T) {
	c := fakeClient()
	ctx := context.Background()
	spec := createSpec()
	spec.Labels = map[string]string{"team": "net"}
	spec.Annotations = map[string]string{"note": "x"}

	if _, _, err := EnsureNamespace(ctx, c, spec, "uid-owner", ""); err != nil {
		t.Fatalf("EnsureNamespace: %v", err)
	}

	live, err := c.Typed.CoreV1().Namespaces().Get(ctx, "nettest-target", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if live.Annotations[remote.ManagedByAnnotation] != "uid-owner" {
		t.Fatalf("the namespace is not marked as owned: %v", live.Annotations)
	}
	if live.Annotations[remote.ResourceIDAnnotation] != NamespaceResourceID {
		t.Fatalf("the namespace has no resource id marker: %v", live.Annotations)
	}
	// User labels and annotations survive.
	if live.Labels["team"] != "net" || live.Annotations["note"] != "x" {
		t.Fatalf("user metadata was dropped: %v %v", live.Labels, live.Annotations)
	}
}

func TestEnsureNamespaceExistingIsNeverOwned(t *testing.T) {
	preexisting := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "nettest-workload", UID: types.UID("live-uid"),
	}}
	c := fakeClient(preexisting)

	spec := nettestv1alpha1.NamespaceSpec{Name: "nettest-workload", Mode: nettestv1alpha1.NamespaceExisting}
	created, uid, err := EnsureNamespace(context.Background(), c, spec, "uid-owner", "")
	if err != nil {
		t.Fatalf("EnsureNamespace: %v", err)
	}
	if created {
		t.Fatalf("Existing mode must never create")
	}
	// The empty UID is what marks the namespace as not ours, so the finalizer
	// path cannot delete it.
	if uid != "" {
		t.Fatalf("Existing mode returned uid %q, want empty", uid)
	}
}

func TestEnsureNamespaceExistingMustExist(t *testing.T) {
	c := fakeClient()
	spec := nettestv1alpha1.NamespaceSpec{Name: "missing", Mode: nettestv1alpha1.NamespaceExisting}
	if _, _, err := EnsureNamespace(context.Background(), c, spec, "uid-owner", ""); err == nil {
		t.Fatalf("Existing mode accepted a namespace that does not exist")
	}
}

func TestRecordNamespaceAndNamespaceUID(t *testing.T) {
	ledger := remote.NewLedger()
	if got := NamespaceUID(ledger); got != "" {
		t.Fatalf("an empty ledger reported uid %q", got)
	}

	RecordNamespace(ledger, createSpec(), true, "uid-123")
	if got := NamespaceUID(ledger); got != "uid-123" {
		t.Fatalf("NamespaceUID = %q", got)
	}

	// Existing mode records the namespace as not owned: no UID, and a message
	// explaining that it will not be deleted.
	ledger2 := remote.NewLedger()
	existing := nettestv1alpha1.NamespaceSpec{Name: "nettest-workload", Mode: nettestv1alpha1.NamespaceExisting}
	RecordNamespace(ledger2, existing, false, "live-uid")
	entry, ok := ledger2.Get(NamespaceResourceID)
	if !ok {
		t.Fatalf("the existing namespace was not recorded")
	}
	if entry.UID != "" {
		t.Fatalf("an existing namespace must not record a UID")
	}
	if entry.Message == "" {
		t.Fatalf("an existing namespace must be recorded as not owned")
	}
}

// TestRecordNamespaceKeepsOwnershipOnLaterReconciles pins the second defect:
// Create mode reports created=false on every reconcile after the first, and
// treating that as "not mine" made the finalizer skip deleting the namespace.
func TestRecordNamespaceKeepsOwnershipOnLaterReconciles(t *testing.T) {
	for _, created := range []bool{true, false} {
		ledger := remote.NewLedger()
		RecordNamespace(ledger, createSpec(), created, "uid-123")

		entry, ok := ledger.Get(NamespaceResourceID)
		if !ok {
			t.Fatalf("created=%v: the namespace was not recorded", created)
		}
		if entry.UID != "uid-123" {
			t.Fatalf("created=%v: uid = %q, want uid-123", created, entry.UID)
		}
		if entry.Message != "" {
			t.Fatalf("created=%v: message = %q, want empty so the namespace counts as owned",
				created, entry.Message)
		}
	}
}
