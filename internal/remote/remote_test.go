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

package remote

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestLedgerRoundTrip(t *testing.T) {
	l := NewLedger()
	l.Set(LedgerEntry{ID: "backend", Kind: "Deployment", Name: "backend", UID: "uid-1"})
	l.Set(LedgerEntry{ID: "service", Kind: "Service", Name: "backend", UID: "uid-2"})

	data, err := l.Marshal()
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	back, err := UnmarshalLedger(data)
	if err != nil {
		t.Fatalf("UnmarshalLedger: %v", err)
	}
	if e, ok := back.Get("backend"); !ok || e.UID != "uid-1" {
		t.Fatalf("round trip lost an entry: %+v", back.Entries)
	}
}

func TestLedgerOrderSurvivesRoundTrip(t *testing.T) {
	l := NewLedger()
	l.Set(LedgerEntry{ID: "c", UID: "3"})
	l.Set(LedgerEntry{ID: "a", UID: "1"})
	l.Set(LedgerEntry{ID: "b", UID: "2"})

	data, _ := l.Marshal()
	back, err := UnmarshalLedger(data)
	if err != nil {
		t.Fatalf("UnmarshalLedger: %v", err)
	}

	got := back.OrderedEntries()
	want := []string{"c", "a", "b"}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("order[%d] = %q, want %q", i, got[i].ID, want[i])
		}
	}
}

func TestLedgerEmptyPayloadIsUsable(t *testing.T) {
	l, err := UnmarshalLedger("")
	if err != nil {
		t.Fatalf("UnmarshalLedger: %v", err)
	}
	if l.Entries == nil {
		t.Fatalf("entries must be initialised")
	}
	l.Set(LedgerEntry{ID: "x", UID: "1"})
	if e, ok := l.Get("x"); !ok || e.UID != "1" {
		t.Fatalf("a fresh ledger is not writable")
	}
}

func TestUnmarshalLedgerRejectsGarbage(t *testing.T) {
	if _, err := UnmarshalLedger("{not json"); err == nil {
		t.Fatalf("expected a parse error")
	}
}

func TestLedgerNameIsDeterministic(t *testing.T) {
	if LedgerName("uid-1") != LedgerName("uid-1") {
		t.Fatalf("ledger name is not stable")
	}
	if LedgerName("uid-1") == LedgerName("uid-2") {
		t.Fatalf("ledger name does not distinguish owners")
	}
}

func TestOwnershipMarkers(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "x"}}}

	MarkOwnership(obj, "target-uid", "backend")
	if !OwnedBy(obj, "target-uid") {
		t.Fatalf("OwnedBy did not recognise its own marker")
	}
	if OwnedBy(obj, "other-uid") {
		t.Fatalf("OwnedBy matched a foreign owner")
	}
	if ResourceIDOf(obj) != "backend" {
		t.Fatalf("ResourceIDOf = %q", ResourceIDOf(obj))
	}
}

func TestReservedMarkerConflict(t *testing.T) {
	clean := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{"other": "v"}},
	}}
	if got := ReservedMarkerConflict(clean); len(got) != 0 {
		t.Fatalf("unexpected conflict: %v", got)
	}

	taken := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{
			ManagedByAnnotation: "someone",
		}},
	}}
	if got := ReservedMarkerConflict(taken); len(got) != 1 {
		t.Fatalf("expected one conflict, got %v", got)
	}
}

func TestClientHashIsContentAddressed(t *testing.T) {
	a := Hash([]byte("kubeconfig-a"))
	b := Hash([]byte("kubeconfig-b"))
	if a == b {
		t.Fatalf("different kubeconfigs produced the same hash")
	}
	if a != Hash([]byte("kubeconfig-a")) {
		t.Fatalf("hash is not stable")
	}
}

func TestPoolRefcountingAndEviction(t *testing.T) {
	p := NewPool()

	// A client is built from real kubeconfig bytes only, so the pool is
	// exercised through its bookkeeping API rather than a live cluster.
	p.mu.Lock()
	p.entries["h1"] = &poolEntry{refs: 1}
	p.mu.Unlock()

	if p.Size() != 1 {
		t.Fatalf("Size = %d, want 1", p.Size())
	}

	// Evicting a client that is still in use must keep it until the last
	// release, otherwise an in-flight reconciliation would lose its client.
	p.Evict("h1")
	if p.Size() != 1 {
		t.Fatalf("a pinned entry was dropped: Size = %d", p.Size())
	}

	p.Release(&Client{Hash: "h1"})
	if p.Size() != 0 {
		t.Fatalf("a retired entry was not dropped after release: Size = %d", p.Size())
	}
}

func TestPoolAcquireRejectsBadKubeconfig(t *testing.T) {
	p := NewPool()
	if _, err := p.Acquire([]byte("not a kubeconfig")); err == nil {
		t.Fatalf("expected an error for an invalid kubeconfig")
	}
}
