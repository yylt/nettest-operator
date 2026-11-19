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
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Ownership markers. They record which TestTarget created an object, so a
// crashed reconciliation can recognise the object it just created and resume
// instead of creating a duplicate. They are not a tenant security boundary:
// remote access is bounded by the kubeconfig's RBAC.
const (
	// ManagedByAnnotation holds the owning custom resource UID.
	ManagedByAnnotation = "nettest.io/managed-by"

	// ResourceIDAnnotation holds the template id within that object.
	ResourceIDAnnotation = "nettest.io/resource-id"

	// RunIDAnnotation additionally records the run that created a source-side
	// object, which makes cleanup after a crash unambiguous.
	RunIDAnnotation = "nettest.io/run-id"
)

// LedgerLabel is set on the ledger ConfigMap itself so it can be listed.
const LedgerLabel = "nettest.io/ledger"

// LedgerKey is the data key holding the JSON entries.
const LedgerKey = "ledger.json"

// LedgerEntry records one object the operator created on a remote cluster.
type LedgerEntry struct {
	// ID is the resource template id, or a synthetic id for operator-managed
	// objects such as the dedicated namespace.
	ID string `json:"id"`

	// APIVersion of the object, as it appears in the manifest.
	APIVersion string `json:"apiVersion"`

	// Kind of the object.
	Kind string `json:"kind"`

	// Namespace of the object. Cluster-scoped objects have none, but the design
	// only allows namespace-scoped resources.
	Namespace string `json:"namespace,omitempty"`

	// Name of the object.
	Name string `json:"name"`

	// UID recorded when the object was created. It is the only way to tell
	// "our object" from "a same-named object someone recreated".
	UID string `json:"uid"`

	// Phase is informational: what the operator last observed.
	Phase string `json:"phase,omitempty"`

	// Message carries the last error, if any.
	Message string `json:"message,omitempty"`
}

// Ledger is the full record for one owner.
type Ledger struct {
	// Entries keyed by resource id.
	Entries map[string]LedgerEntry `json:"entries"`

	// Order records the creation order so that cleanup can run in reverse.
	Order []string `json:"order,omitempty"`
}

// NewLedger returns an empty ledger.
func NewLedger() *Ledger {
	return &Ledger{Entries: map[string]LedgerEntry{}}
}

// LedgerName derives the deterministic ConfigMap name for an owner UID.
func LedgerName(ownerUID string) string {
	return "nettest-ledger-" + ownerUID
}

// LedgerOwnerLabelName lets a ledger be found without knowing the UID, which is
// how a lost ledger is detected rather than silently recreated.
const LedgerOwnerLabel = "nettest.io/owner-uid"

// Set stores or replaces an entry, appending to the creation order on first
// write.
func (l *Ledger) Set(e LedgerEntry) {
	if l.Entries == nil {
		l.Entries = map[string]LedgerEntry{}
	}
	if _, exists := l.Entries[e.ID]; !exists {
		l.Order = append(l.Order, e.ID)
	}
	l.Entries[e.ID] = e
}

// OrderedEntries returns the entries in creation order. Entries that predate
// the order field are appended in id order so that nothing is ever lost.
func (l *Ledger) OrderedEntries() []LedgerEntry {
	seen := make(map[string]struct{}, len(l.Order))
	out := make([]LedgerEntry, 0, len(l.Entries))
	for _, id := range l.Order {
		if e, ok := l.Entries[id]; ok {
			out = append(out, e)
			seen[id] = struct{}{}
		}
	}
	var rest []string
	for id := range l.Entries {
		if _, ok := seen[id]; !ok {
			rest = append(rest, id)
		}
	}
	sort.Strings(rest)
	for _, id := range rest {
		out = append(out, l.Entries[id])
	}
	return out
}

// Get returns an entry by id.
func (l *Ledger) Get(id string) (LedgerEntry, bool) {
	e, ok := l.Entries[id]
	return e, ok
}

// Delete removes an entry by id.
func (l *Ledger) Delete(id string) {
	delete(l.Entries, id)
}

// Marshal serialises the ledger for storage in a ConfigMap.
func (l *Ledger) Marshal() (string, error) {
	if l == nil {
		l = NewLedger()
	}
	b, err := json.Marshal(l)
	if err != nil {
		return "", fmt.Errorf("marshal ledger: %w", err)
	}
	return string(b), nil
}

// UnmarshalLedger parses ledger contents. An empty payload is an empty ledger
// rather than an error, so a freshly created ConfigMap is usable.
func UnmarshalLedger(data string) (*Ledger, error) {
	if strings.TrimSpace(data) == "" {
		return NewLedger(), nil
	}
	var l Ledger
	if err := json.Unmarshal([]byte(data), &l); err != nil {
		return nil, fmt.Errorf("parse ledger: %w", err)
	}
	if l.Entries == nil {
		l.Entries = map[string]LedgerEntry{}
	}
	return &l, nil
}

// MarkOwnership stamps the ownership markers onto an object about to be
// created. The markers must be present on the very first write, otherwise a
// crash between "created" and "recorded" would leave an object that cannot be
// recognised.
func MarkOwnership(obj *unstructured.Unstructured, ownerUID, resourceID string) {
	ann := obj.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[ManagedByAnnotation] = ownerUID
	ann[ResourceIDAnnotation] = resourceID
	obj.SetAnnotations(ann)
}

// OwnedBy reports whether the object carries this owner's markers.
func OwnedBy(obj *unstructured.Unstructured, ownerUID string) bool {
	return obj.GetAnnotations()[ManagedByAnnotation] == ownerUID
}

// ResourceIDOf returns the template id recorded on the object.
func ResourceIDOf(obj *unstructured.Unstructured) string {
	return obj.GetAnnotations()[ResourceIDAnnotation]
}

// ReservedMarkerConflict lists the reserved annotation keys a user manifest set
// itself. A template that sets them is rejected, never silently rewritten.
func ReservedMarkerConflict(obj *unstructured.Unstructured) []string {
	ann := obj.GetAnnotations()
	var found []string
	for _, k := range []string{ManagedByAnnotation, ResourceIDAnnotation} {
		if _, ok := ann[k]; ok {
			found = append(found, k)
		}
	}
	return found
}
