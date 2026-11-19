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

// Package cond holds condition and digest helpers shared by the controllers.
package cond

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Set inserts or updates a condition in place.
func Set(conds []metav1.Condition, generation int64, condType string, status metav1.ConditionStatus, reason, message string) []metav1.Condition {
	now := metav1.Now()
	msg := truncate(message, 1024)

	for i := range conds {
		if conds[i].Type != condType {
			continue
		}
		if conds[i].Status == status && conds[i].Reason == reason && conds[i].Message == msg {
			// Nothing changed: leave ObservedGeneration and LastTransitionTime
			// alone so the status does not churn on every reconcile.
			conds[i].ObservedGeneration = generation
			return conds
		}
		if conds[i].Status != status {
			conds[i].LastTransitionTime = now
		}
		conds[i].Status = status
		conds[i].Reason = reason
		conds[i].Message = msg
		conds[i].ObservedGeneration = generation
		return conds
	}

	return append(conds, metav1.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: generation,
		LastTransitionTime: now,
	})
}

// IsTrue reports whether a condition of the given type is True.
func IsTrue(conds []metav1.Condition, condType string) bool {
	for _, c := range conds {
		if c.Type == condType {
			return c.Status == metav1.ConditionTrue
		}
	}
	return false
}

// Get returns a condition by type.
func Get(conds []metav1.Condition, condType string) (metav1.Condition, bool) {
	for _, c := range conds {
		if c.Type == condType {
			return c, true
		}
	}
	return metav1.Condition{}, false
}

// Digest hashes a value into a short stable string. It is used for the
// immutable-environment check and for the "does this configuration still need a
// run" comparison.
func Digest(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("digest input: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:32], nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
