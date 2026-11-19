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
	"sync"
	"time"
)

// Pool caches remote clients by kubeconfig content hash.
//
// A rotated kubeconfig therefore yields a new entry instead of mutating an
// existing one, and a reconciliation that is already running keeps the client
// it started with. Entries are released when their last user finishes.
type Pool struct {
	mu      sync.Mutex
	entries map[string]*poolEntry
}

type poolEntry struct {
	client *Client
	refs   int
	// retired is set when the entry was replaced. It is dropped once refs
	// reaches zero.
	retired bool
	// createdAt is used only for diagnostics and tests.
	createdAt time.Time
}

// NewPool creates an empty pool.
func NewPool() *Pool {
	return &Pool{entries: map[string]*poolEntry{}}
}

// Acquire returns a client for the kubeconfig payload, building it if needed,
// and pins it until Release is called.
func (p *Pool) Acquire(kubeconfig []byte) (*Client, error) {
	hash := Hash(kubeconfig)

	p.mu.Lock()
	if e, ok := p.entries[hash]; ok && !e.retired {
		e.refs++
		p.mu.Unlock()
		return e.client, nil
	}
	p.mu.Unlock()

	client, err := NewClient(hash, kubeconfig)
	if err != nil {
		return nil, err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	// Another goroutine may have won the race; reuse its client so that only
	// one connection pool exists per kubeconfig.
	if e, ok := p.entries[hash]; ok && !e.retired {
		e.refs++
		return e.client, nil
	}
	p.entries[hash] = &poolEntry{client: client, refs: 1, createdAt: time.Now()}
	return client, nil
}

// Release drops one reference to a client previously returned by Acquire.
func (p *Pool) Release(client *Client) {
	if client == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	e, ok := p.entries[client.Hash]
	if !ok {
		return
	}
	if e.refs > 0 {
		e.refs--
	}
	if e.refs == 0 && e.retired {
		delete(p.entries, client.Hash)
	}
}

// Evict retires the entry for a kubeconfig hash. An entry that is still in use
// is dropped once the last user releases it, so releasing a client never races
// with a reconciliation that is still holding it.
func (p *Pool) Evict(hash string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	e, ok := p.entries[hash]
	if !ok {
		return
	}
	e.retired = true
	if e.refs == 0 {
		delete(p.entries, hash)
	}
}

// Size reports how many live entries the pool holds. It exists for tests and
// diagnostics.
func (p *Pool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}
