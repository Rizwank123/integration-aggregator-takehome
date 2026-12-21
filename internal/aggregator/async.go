// Package aggregator provides the background worker that fulfills
// asynchronous token-retrieval requests by reading from OpenBao (the plugin
// refreshes expired tokens transparently).
package aggregator

import (
	"context"
	"sync"

	"github.com/Rizwank123/integration-aggregator-takehome/internal/openbao"
)

// Worker consumes request IDs from a channel and fulfills them against OpenBao.
type Worker struct {
	openbao  *openbao.Client
	requests *Requests
	mu       sync.Mutex
	waiting  map[string][]chan struct{} // requestID -> channels to close when terminal
}

// NewWorker creates a worker bound to the request store and OpenBao client.
func newWorker(openbao *openbao.Client, requests *Requests) *Worker {
	return &Worker{
		openbao:  openbao,
		requests: requests,
		waiting:  make(map[string][]chan struct{}),
	}
}

// Run starts the worker loop, processing the queue until ctx is cancelled.
func (w *Worker) Run(ctx context.Context, queue <-chan string) {
	for {
		select {
		case <-ctx.Done():
			return
		case id, ok := <-queue:
			if !ok {
				return
			}
			w.fulfill(id)
		}
	}
}

// fulfill reads the token from OpenBao and marks the request done or failed.
func (w *Worker) fulfill(id string) {
	req := w.requests.Get(id)
	if req == nil {
		return
	}
	w.requests.Update(id, func(r *Request) { r.Status = StatusInProgress })

	token, err := w.openbao.ReadToken(credentialName(req.Provider, req.User))
	w.requests.Update(id, func(r *Request) {
		if err != nil {
			r.Status = StatusFailed
			r.Err = err
			return
		}
		r.Status = StatusDone
		r.Token = token
	})

	// Wake any pollers waiting on this request.
	w.mu.Lock()
	waiters := w.waiting[id]
	delete(w.waiting, id)
	w.mu.Unlock()

	for _, ch := range waiters {
		close(ch)
	}
}

// WaitFor blocks until the request reaches a terminal state, then returns it.
// It is used by the poll endpoint to avoid busy-looping.
func (w *Worker) WaitFor(id string, ready <-chan struct{}) (*Request, bool) {
	// Fast path: already terminal.
	if req := w.requests.Get(id); req != nil && isTerminal(req.Status) {
		return req, true
	}

	ch := make(chan struct{})
	w.mu.Lock()
	w.waiting[id] = append(w.waiting[id], ch)
	w.mu.Unlock()

	select {
	case <-ch:
		req := w.requests.Get(id)
		return req, req != nil
	case <-ready:
		return nil, false
	}
}

func isTerminal(s RequestStatus) bool {
	return s == StatusDone || s == StatusFailed
}

// credentialName is the storage key under which a user's OAuth credential is
// kept: creds/{provider}_{user}.
func credentialName(provider, user string) string {
	return provider + "_" + user
}
