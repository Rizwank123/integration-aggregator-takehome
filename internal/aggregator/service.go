// Package aggregator implements the Integration Aggregator service. It
// orchestrates OAuth flows via the OpenBao oauthapp plugin and exposes them
// through an HTTP transport layer (internal/server).
//
// Division of labor:
//   - OpenBao holds every secret: OAuth client secrets and all tokens.
//   - The oauthapp plugin does the OAuth: authorization-code exchange,
//     token storage, refresh before expiry.
//   - This service orchestrates: registers providers, drives the consent flow,
//     and exposes the API. It implements no OAuth and persists no tokens.
package aggregator

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"

	"github.com/Rizwank123/integration-aggregator-takehome/internal/openbao"
)

// Config holds service configuration.
type Config struct {
	OpenBaoURL   string
	OpenBaoMount string
	OpenBaoToken string
	// RedirectURL is the callback URL registered with OAuth providers.
	RedirectURL string
	// Scopes requested during authorization.
	Scopes []string
}

// Service is the core orchestration service.
type Service struct {
	openbao     *openbao.Client
	state       *State
	requests    *Requests
	redirectURL string
	scopes      []string
	mu          sync.Mutex
	queues      map[string]chan string        // provider:user -> request queue
	workers     map[string]*Worker            // one worker per queue
	cancelFns   map[string]context.CancelFunc // one cancel func per queue
}

// New creates a Service.
func New(cfg Config) *Service {
	return &Service{
		openbao:     openbao.New(cfg.OpenBaoURL, cfg.OpenBaoMount, cfg.OpenBaoToken),
		state:       newState(),
		requests:    newRequests(),
		redirectURL: cfg.RedirectURL,
		scopes:      cfg.Scopes,
		queues:      make(map[string]chan string),
		workers:     make(map[string]*Worker),
		cancelFns:   make(map[string]context.CancelFunc),
	}
}

// RegisterProvider registers an OAuth provider. The client secret is written
// to OpenBao only.
func (s *Service) RegisterProvider(ctx context.Context, name, clientID, clientSecret string) error {
	if err := s.openbao.RegisterProvider(name, openbao.ServerConfig{
		Provider:     name,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  s.redirectURL,
	}); err != nil {
		return fmt.Errorf("register provider: %w", err)
	}
	return nil
}

// ConnectResult is the result of starting a user connection.
type ConnectResult struct {
	AuthURL string
	State   string
}

// ConnectUser starts the OAuth connection for (provider, user). It generates a
// state value, remembers the mapping, and returns the provider's authorization
// URL plus the state.
func (s *Service) ConnectUser(ctx context.Context, provider, user string) (*ConnectResult, error) {
	state := newStateToken()
	if !s.state.Put(state, StateValue{Provider: provider, User: user}) {
		return nil, fmt.Errorf("state collision, retry")
	}

	url, err := s.openbao.AuthCodeURL(provider, openbao.AuthCodeURLRequest{
		State:       state,
		Scopes:      s.scopes,
		RedirectURL: s.redirectURL,
	})
	if err != nil {
		s.state.Delete(state)
		return nil, fmt.Errorf("auth code url: %w", err)
	}

	return &ConnectResult{AuthURL: url, State: state}, nil
}

// Callback completes the OAuth flow. It validates the state, hands the
// authorization code to the plugin for exchange, and consumes the state.
func (s *Service) Callback(ctx context.Context, code, state string) error {
	val, ok := s.state.Get(state)
	if !ok {
		return fmt.Errorf("invalid or expired state")
	}
	// Consume the state to prevent replay.
	s.state.Delete(state)

	if err := s.openbao.ExchangeCode(credentialName(val.Provider, val.User), openbao.ExchangeCodeRequest{
		Server:      val.Provider,
		Code:        code,
		RedirectURL: s.redirectURL,
	}); err != nil {
		return fmt.Errorf("exchange code: %w", err)
	}
	return nil
}

// RetrieveResult is the result of initiating an async token retrieval.
type RetrieveResult struct {
	RequestID string
	Location  string
}

// RetrieveToken initiates an asynchronous token retrieval. It returns a
// request ID and a Location path for polling. It does NOT block on OpenBao.
func (s *Service) RetrieveToken(ctx context.Context, provider, user string) (*RetrieveResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	id := newRequestID()
	s.requests.Create(id, provider, user)

	// Ensure a worker exists for this provider+user shard.
	key := provider + ":" + user
	s.mu.Lock()
	if _, exists := s.workers[key]; !exists {
		ch := make(chan string, 128)
		s.queues[key] = ch
		ctxWorker, cancel := context.WithCancel(context.Background())
		worker := newWorker(s.openbao, s.requests)
		s.workers[key] = worker
		s.cancelFns[key] = cancel
		go worker.Run(ctxWorker, ch)
	}
	ch := s.queues[key]
	s.mu.Unlock()

	select {
	case ch <- id:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &RetrieveResult{RequestID: id, Location: "/requests/" + id}, nil
}

// GetRequest returns the current status/result of an async request.
func (s *Service) GetRequest(id string) *Request {
	return s.requests.Get(id)
}

// newStateToken generates a random, unguessable OAuth state value.
func newStateToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return fmt.Sprintf("%x", b)
}

// newRequestID generates a unique async request ID.
func newRequestID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return fmt.Sprintf("req-%x", b)
}
