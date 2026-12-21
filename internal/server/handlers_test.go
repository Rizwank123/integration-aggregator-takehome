package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Rizwank123/integration-aggregator-takehome/internal/aggregator"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	// Fake OpenBao.
	openbao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/oauth2/servers/"):
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/v1/oauth2/auth-code-url":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]string{"url": "https://provider.example/authorize?state=xyz"},
			})
		case strings.HasPrefix(r.URL.Path, "/v1/oauth2/creds/"):
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": map[string]string{"access_token": "at-abc", "type": "Bearer"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	svc := aggregator.New(aggregator.Config{
		OpenBaoURL:   openbao.URL,
		OpenBaoMount: "oauth2",
		OpenBaoToken: "token",
		RedirectURL:  "http://localhost/callback",
		Scopes:       []string{"read:user"},
	})
	handler := New(svc)
	mux := http.NewServeMux()
	handler.Routes(mux)

	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		srv.Close()
		openbao.Close()
	})
	return srv
}

func postJSON(t *testing.T, srv *httptest.Server, path, body string) (*http.Response, error) {
	t.Helper()
	return srv.Client().Post(srv.URL+path, "application/json", strings.NewReader(body))
}

func TestRegisterProvider(t *testing.T) {
	srv := newTestServer(t)
	resp, err := postJSON(t, srv, "/providers", `{"name":"github","client_id":"cid","client_secret":"secret"}`)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}
}

func TestConnectUser(t *testing.T) {
	srv := newTestServer(t)
	if _, err := postJSON(t, srv, "/providers", `{"name":"github","client_id":"cid","client_secret":"secret"}`); err != nil {
		t.Fatalf("register: %v", err)
	}

	resp, err := srv.Client().Post(srv.URL+"/providers/github/users/alice/connect", "application/json", nil)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["auth_url"] == "" || out["state"] == "" {
		t.Fatalf("expected auth_url and state, got %+v", out)
	}
}

func TestCallback(t *testing.T) {
	srv := newTestServer(t)
	if _, err := postJSON(t, srv, "/providers", `{"name":"github","client_id":"cid","client_secret":"secret"}`); err != nil {
		t.Fatalf("register: %v", err)
	}
	connResp, err := srv.Client().Post(srv.URL+"/providers/github/users/alice/connect", "application/json", nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	var conn map[string]string
	if err := json.NewDecoder(connResp.Body).Decode(&conn); err != nil {
		t.Fatalf("decode connect: %v", err)
	}
	connResp.Body.Close()

	state := conn["state"]

	resp, err := srv.Client().Get(srv.URL + "/callback?code=authcode&state=" + state)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// Replaying the state must fail.
	resp2, err := srv.Client().Get(srv.URL + "/callback?code=authcode&state=" + state)
	if err != nil {
		t.Fatalf("replay request failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on replay, got %d", resp2.StatusCode)
	}
}

func TestRetrieveTokenAsync(t *testing.T) {
	srv := newTestServer(t)
	if _, err := postJSON(t, srv, "/providers", `{"name":"github","client_id":"cid","client_secret":"secret"}`); err != nil {
		t.Fatalf("register: %v", err)
	}

	resp, err := srv.Client().Get(srv.URL + "/github/alice")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}
	if resp.Header.Get("Location") == "" {
		t.Fatal("expected Location header")
	}
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["request_id"] == "" {
		t.Fatal("expected request_id")
	}

	id := out["request_id"]
	// Poll for result (worker fulfills asynchronously; wait up to ~5s).
	var status map[string]interface{}
	for i := 0; i < 50; i++ {
		pollResp, err := srv.Client().Get(srv.URL + "/requests/" + id)
		if err != nil {
			t.Fatalf("poll failed: %v", err)
		}
		if pollResp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(pollResp.Body).Decode(&status); err != nil {
				pollResp.Body.Close()
				t.Fatalf("decode poll: %v", err)
			}
			pollResp.Body.Close()
			break
		}
		pollResp.Body.Close()
		// small sleep between polls
		time.Sleep(100 * time.Millisecond)
	}
	if status == nil {
		t.Fatal("request never reached terminal state")
	}
	if status["status"] != "done" {
		t.Fatalf("expected done, got %v", status["status"])
	}
	if status["token"] != "at-abc" {
		t.Fatalf("expected token at-abc, got %v", status["token"])
	}
}

func TestTokenNotLeakedOutsideTokenEndpoint(t *testing.T) {
	srv := newTestServer(t)
	if _, err := postJSON(t, srv, "/providers", `{"name":"github","client_id":"cid","client_secret":"secret"}`); err != nil {
		t.Fatalf("register: %v", err)
	}
	connResp, err := srv.Client().Post(srv.URL+"/providers/github/users/alice/connect", "application/json", nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	body, err := io.ReadAll(connResp.Body)
	connResp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if strings.Contains(string(body), "access_token") {
		t.Fatal("connect response must not contain access_token")
	}
}
