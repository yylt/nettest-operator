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

// Package remote holds everything the operator needs to talk to a managed
// cluster: a cached client pool, on-demand discovery of a resource's
// existence, and the ownership ledger that records what was created.
package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
)

// GroupVersionKind is the fully qualified identity of a remote resource.
type GroupVersionKind = schema.GroupVersionKind

// Client bundles the clients for one kubeconfig. Clients are cached per
// kubeconfig content hash, so a rotated Secret naturally gets a new entry while
// in-flight reconciliations keep using the old one until they finish.
type Client struct {
	// Hash identifies the kubeconfig content this client was built from.
	Hash string

	// RESTConfig is the resolved configuration.
	RESTConfig *rest.Config

	// Typed talks to built-in resources.
	Typed kubernetes.Interface

	// Dynamic reads and writes arbitrary resources, including the Gateway API
	// and any other CRD the user chose to test.
	Dynamic dynamic.Interface

	// Discovery is used to answer "does this API exist right now".
	Discovery discovery.DiscoveryInterface

	// Mapper maps a GroupVersionKind to a REST resource.
	Mapper meta.RESTMapper

	// mapperReset is called before a mapping lookup so that discovery results
	// are never stale: a CRD installed after the client was built must be
	// visible immediately.
	mapperReset func()

	mu sync.Mutex
}

// Hash returns the cache key for a kubeconfig payload.
func Hash(kubeconfig []byte) string {
	sum := sha256.Sum256(kubeconfig)
	return hex.EncodeToString(sum[:])[:16]
}

// NewClient builds a client set from a kubeconfig. Nothing is cached here; use
// Pool for that.
func NewClient(hash string, kubeconfig []byte) (*Client, error) {
	restConfig, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("parse kubeconfig: %w", err)
	}
	// A test target may be a busy cluster; keep the operator's own rate limits
	// from becoming the bottleneck for many parallel targets.
	restConfig.QPS = 50
	restConfig.Burst = 100

	typed, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("build typed client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("build dynamic client: %w", err)
	}
	disco, err := discovery.NewDiscoveryClientForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("build discovery client: %w", err)
	}

	cached := memory.NewMemCacheClient(disco)
	return &Client{
		Hash:       hash,
		RESTConfig: restConfig,
		Typed:      typed,
		Dynamic:    dyn,
		Discovery:  disco,
		Mapper:     restmapper.NewDeferredDiscoveryRESTMapper(cached),
		mapperReset: func() {
			// Invalidate the memoized discovery view before every mapping
			// lookup. Caching "which APIs exist" is what makes a freshly
			// installed CRD look missing.
			cached.Invalidate()
		},
	}, nil
}

// MappingFor resolves a GroupVersionKind to a REST mapping, refreshing the
// discovery cache first so a recently installed CRD is visible.
func (c *Client) MappingFor(gvk GroupVersionKind) (*meta.RESTMapping, error) {
	c.mu.Lock()
	if c.mapperReset != nil {
		c.mapperReset()
	}
	c.mu.Unlock()

	mapping, err := c.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return nil, err
	}
	return mapping, nil
}

// APINotFound reports whether err means the API itself is absent, as opposed to
// the object being absent or the caller being denied.
func APINotFound(err error) bool {
	return meta.IsNoMatchError(err) || discovery.IsGroupDiscoveryFailedError(err)
}
