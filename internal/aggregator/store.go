// Package aggregator holds the service's in-memory state: OAuth state values
// and asynchronous request status. Nothing here is persisted to disk, matching
// the data-placement requirement (OpenBao holds all tokens and secrets).
package aggregator

import (
	"errors"
	"sync"
)

// StateValue remembers the mapping from an OAuth state parameter to the
// (provider, user) pair that initiated the connection.
type StateValue struct {
	Provider string
	User     string
}

// State is a thread-safe map of state -> (provider, user).
type State struct {
	mu    sync.RWMutex
	items map[string]StateValue
}

func newState() *State {
	return &State{items: make(map[string]StateValue)}
}

// Put records a state value. Returns false if the state already exists.
func (s *State) Put(key string, val StateValue) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.items[key]; exists {
		return false
	}
	s.items[key] = val
	return true
}

// Get returns the StateValue for key, or false if not present.
func (s *State) Get(key string) (StateValue, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	val, ok := s.items[key]
	return val, ok
}

// Delete removes a state value once it has been consumed (prevents replay).
func (s *State) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, key)
}

// RequestStatus is the lifecycle of an asynchronous token-retrieval request.
type RequestStatus string

const (
	StatusQueued     RequestStatus = "queued"
	StatusInProgress RequestStatus = "in_progress"
	StatusDone       RequestStatus = "done"
	StatusFailed     RequestStatus = "failed"
)

// Request is an in-flight token-retrieval request.
type Request struct {
	ID       string
	Provider string
	User     string
	Status   RequestStatus
	Token    string
	Err      error
}

// Requests is a thread-safe store of async requests keyed by request ID.
type Requests struct {
	mu    sync.RWMutex
	items map[string]*Request
}

func newRequests() *Requests {
	return &Requests{items: make(map[string]*Request)}
}

// Create registers a new queued request and returns it.
func (r *Requests) Create(id, provider, user string) *Request {
	req := &Request{ID: id, Provider: provider, User: user, Status: StatusQueued}
	r.mu.Lock()
	r.items[id] = req
	r.mu.Unlock()
	return req
}

// Get returns the request by ID, or nil if not found.
func (r *Requests) Get(id string) *Request {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.items[id]
}

// Update mutates a request in place. It is called by the fulfillment worker.
func (r *Requests) Update(id string, fn func(*Request)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req, ok := r.items[id]; ok {
		fn(req)
	}
}

var errNotFound = errors.New("request not found")
