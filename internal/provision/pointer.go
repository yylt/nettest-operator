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

// Package provision applies a validated plan to a target cluster and reads the
// resulting state back.
package provision

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/yylt/nettest-operator/internal/remote"
)

// SetPointer writes value at the JSON Pointer path of a decoded manifest,
// creating intermediate maps as needed. Types are preserved: a JSON number
// stays a number, a bool stays a bool.
//
// A pointer is used rather than textual substitution so that a value containing
// YAML or JSON metacharacters can never corrupt the manifest.
func SetPointer(obj map[string]any, path string, value any) error {
	tokens, err := parsePointer(path)
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		return fmt.Errorf("binding path must not be the document root")
	}

	cur := any(obj)
	for i, tok := range tokens {
		last := i == len(tokens)-1

		switch node := cur.(type) {
		case map[string]any:
			if last {
				node[tok] = value
				return nil
			}
			next, ok := node[tok]
			if !ok {
				child := map[string]any{}
				node[tok] = child
				cur = child
				continue
			}
			cur = next

		case []any:
			idx, err := indexToken(tok, len(node))
			if err != nil {
				return err
			}
			if last {
				node[idx] = value
				return nil
			}
			cur = node[idx]

		default:
			return fmt.Errorf("path %q traverses a %T, which cannot hold children", path, cur)
		}
	}
	return nil
}

// GetPointer reads the value at a JSON Pointer path of a decoded object.
func GetPointer(obj any, path string) (any, bool) {
	tokens, err := parsePointer(path)
	if err != nil {
		return nil, false
	}
	cur := obj
	for _, tok := range tokens {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[tok]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := indexToken(tok, len(node))
			if err != nil {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

// parsePointer splits a JSON Pointer into tokens, honouring the ~0 and ~1
// escapes required by RFC 6901.
func parsePointer(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("path %q is not a JSON Pointer", path)
	}
	raw := strings.Split(path[1:], "/")
	tokens := make([]string, len(raw))
	for i, tok := range raw {
		tok = strings.ReplaceAll(tok, "~1", "/")
		tok = strings.ReplaceAll(tok, "~0", "~")
		tokens[i] = tok
	}
	return tokens, nil
}

func indexToken(tok string, length int) (int, error) {
	n, err := strconv.Atoi(tok)
	if err != nil {
		return 0, fmt.Errorf("array index %q is not a number", tok)
	}
	if n < 0 || n >= length {
		return 0, fmt.Errorf("array index %d is out of range (len %d)", n, length)
	}
	return n, nil
}

// NormalizeJSON converts CEL results into JSON-compatible values so that the
// manifest keeps JSON types after a binding.
func NormalizeJSON(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("value is not JSON serialisable: %w", err)
	}
	var out any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("value is not JSON serialisable: %w", err)
	}
	return out, nil
}

// parseGroupVersionKind splits an apiVersion and kind into a GroupVersionKind.
func parseGroupVersionKind(apiVersion, kind string) (remote.GroupVersionKind, error) {
	for i := 0; i < len(apiVersion); i++ {
		if apiVersion[i] == '/' {
			return remote.GroupVersionKind{
				Group:   apiVersion[:i],
				Version: apiVersion[i+1:],
				Kind:    kind,
			}, nil
		}
	}
	if apiVersion == "" {
		return remote.GroupVersionKind{}, fmt.Errorf("empty apiVersion for kind %s", kind)
	}
	return remote.GroupVersionKind{Version: apiVersion, Kind: kind}, nil
}

// isNotFound reports whether err is a Kubernetes NotFound error.
func isNotFound(err error) bool {
	return apierrors.IsNotFound(err)
}
