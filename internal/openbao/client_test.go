package openbao

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func TestRegisterProvider(t *testing.T) {
	var receivedPath, receivedBody string
	srv := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		receivedBody = string(b)
		w.WriteHeader(http.StatusNoContent)
	})
	client := New(srv.URL, "oauth2", "token")

	err := client.RegisterProvider("github", ServerConfig{
		Provider:     "github",
		ClientID:     "cid",
		ClientSecret: "secret",
		RedirectURL:  "http://localhost/callback",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantPath := "/v1/oauth2/servers/github"
	if receivedPath != wantPath {
		t.Fatalf("expected path %s, got %s", wantPath, receivedPath)
	}
	if !strings.Contains(receivedBody, `"client_secret":"secret"`) {
		t.Fatalf("expected client_secret in body, got %s", receivedBody)
	}
	// client_secret must NOT be echoed back by OpenBao (it never is), and we
	// never log it. Just confirm we sent it.
}

func TestAuthCodeURL(t *testing.T) {
	srv := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/oauth2/auth-code-url" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]string{"url": "https://github.com/login/oauth/authorize?state=abc"},
		})
	})
	client := New(srv.URL, "oauth2", "token")

	url, err := client.AuthCodeURL("github", AuthCodeURLRequest{State: "abc"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if url == "" {
		t.Fatal("expected non-empty auth url")
	}
}

func TestExchangeCode(t *testing.T) {
	srv := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/oauth2/creds/") {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	client := New(srv.URL, "oauth2", "token")

	if err := client.ExchangeCode("github_alice", ExchangeCodeRequest{Code: "authcode123"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReadToken(t *testing.T) {
	srv := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/oauth2/creds/github_alice" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]string{
				"access_token": "at-123",
				"type":         "Bearer",
			},
		})
	})
	client := New(srv.URL, "oauth2", "token")

	tok, err := client.ReadToken("github_alice")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tok != "at-123" {
		t.Fatalf("expected at-123, got %s", tok)
	}
}

func TestReadTokenError(t *testing.T) {
	srv := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"errors": []string{"credential not found"},
		})
	})
	client := New(srv.URL, "oauth2", "token")

	_, err := client.ReadToken("github_alice")
	if err == nil {
		t.Fatal("expected error for missing credential")
	}
}
