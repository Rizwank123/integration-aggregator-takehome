package aggregator

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// testOpenBao spins up a fake OpenBao oauthapp plugin for service tests.
func testOpenBao(t *testing.T) (*httptest.Server, *captured) {
	t.Helper()
	c := &captured{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		c.requests = append(c.requests, capturedRequest{Method: r.Method, Path: r.URL.Path})
		b, _ := io.ReadAll(r.Body)
		c.bodies = append(c.bodies, string(b))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/oauth2/servers/"):
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/v1/oauth2/auth-code-url":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]string{"url": "https://provider.example/authorize?state=xyz"},
			})
		case strings.HasPrefix(r.URL.Path, "/v1/oauth2/creds/") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(r.URL.Path, "/v1/oauth2/creds/"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]string{"access_token": "at-abc", "type": "Bearer"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, c
}

type captured struct {
	requests []capturedRequest
	bodies   []string
}

type capturedRequest struct {
	Method string
	Path   string
}

func TestServiceConnectUser(t *testing.T) {
	srv, _ := testOpenBao(t)
	svc := New(Config{
		OpenBaoURL:   srv.URL,
		OpenBaoMount: "oauth2",
		OpenBaoToken: "token",
		RedirectURL:  "http://localhost/callback",
		Scopes:       []string{"read:user"},
	})

	res, err := svc.ConnectUser(nil, "github", "alice")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.AuthURL == "" || res.State == "" {
		t.Fatal("expected auth_url and state")
	}
	// State must be stored so callback can validate it.
	if _, ok := svc.state.Get(res.State); !ok {
		t.Fatal("expected state to be stored")
	}
}

func TestServiceCallbackInvalidState(t *testing.T) {
	srv, _ := testOpenBao(t)
	svc := New(Config{
		OpenBaoURL:   srv.URL,
		OpenBaoMount: "oauth2",
		OpenBaoToken: "token",
	})

	err := svc.Callback(nil, "code", "nonexistent-state")
	if err == nil {
		t.Fatal("expected error for invalid state")
	}
}

func TestServiceRetrieveTokenQueues(t *testing.T) {
	srv, _ := testOpenBao(t)
	svc := New(Config{
		OpenBaoURL:   srv.URL,
		OpenBaoMount: "oauth2",
		OpenBaoToken: "token",
	})

	res, err := svc.RetrieveToken(nil, "github", "alice")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.RequestID == "" || res.Location == "" {
		t.Fatal("expected request_id and location")
	}

	req := svc.GetRequest(res.RequestID)
	if req == nil {
		t.Fatal("expected request to exist")
	}
	if req.Provider != "github" || req.User != "alice" {
		t.Fatalf("expected github/alice, got %s/%s", req.Provider, req.User)
	}
}

func TestCallbackConsumesState(t *testing.T) {
	srv, _ := testOpenBao(t)
	svc := New(Config{
		OpenBaoURL:   srv.URL,
		OpenBaoMount: "oauth2",
		OpenBaoToken: "token",
	})

	// Connect first to create a state.
	res, err := svc.ConnectUser(nil, "github", "alice")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	// First callback succeeds and consumes state.
	if err := svc.Callback(nil, "code", res.State); err != nil {
		t.Fatalf("first callback: %v", err)
	}
	// Replaying the same state must fail.
	if err := svc.Callback(nil, "code", res.State); err == nil {
		t.Fatal("expected replayed state to be rejected")
	}
}
