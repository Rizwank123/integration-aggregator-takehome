// Fake OpenBao server implementing the oauthapp secrets engine endpoints
// needed by the Integration Aggregator. This lets you test the full curl flow
// without needing the real OpenBao plugin binary configured.
//
// Endpoints implemented:
//   POST /v1/sys/plugins/catalog/oauthapp   (plugin registration)
//   DELETE /v1/sys/mounts/oauth2             (disable mount)
//   POST  /v1/sys/mounts/oauth2              (enable mount)
//   POST  /v1/oauth2/servers/{name}          (register provider)
//   POST  /v1/oauth2/auth-code-url           (get authorization URL)
//   POST  /v1/oauth2/creds/{name}            (exchange code for tokens)
//   GET  /v1/oauth2/creds/{name}             (read current access token)
//
// Usage: go run fake-openbao.go
// Then point the aggregator at http://localhost:8200 with token "fake-token"

package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
)

type serverState struct {
	mu      sync.Mutex
	servers map[string]map[string]string // server name -> config fields
	creds   map[string]map[string]string // cred name -> {access_token, ...}
}

var state = &serverState{
	servers: make(map[string]map[string]string),
	creds:   make(map[string]map[string]string),
}

func enableCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "X-Vault-Token, Content-Type")
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func handlePluginCatalog(w http.ResponseWriter, r *http.Request) {
	enableCORS(w)
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}

func handleSysMounts(w http.ResponseWriter, r *http.Request) {
	enableCORS(w)
	switch r.Method {
	case http.MethodDelete:
		writeJSON(w, http.StatusNoContent, nil)
	case http.MethodPost:
		writeJSON(w, http.StatusNoContent, nil)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func handleServers(w http.ResponseWriter, r *http.Request) {
	enableCORS(w)
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/oauth2/servers/"), "/")
	name := parts[0]

	var body map[string]string
	json.NewDecoder(r.Body).Decode(&body)

	state.mu.Lock()
	state.servers[name] = body
	state.mu.Unlock()

	writeJSON(w, http.StatusNoContent, nil)
}

func handleAuthCodeURL(w http.ResponseWriter, r *http.Request) {
	enableCORS(w)
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Server      string   `json:"server"`
		State       string   `json:"state"`
		RedirectURL string   `json:"redirect_url"`
		Scopes      []string `json:"scopes"`
	}
	json.NewDecoder(r.Body).Decode(&body)

	authURL := fmt.Sprintf("https://oauth-provider.example/authorize?client_id=fake-client&response_type=code&scope=%s&state=%s&redirect_uri=%s",
		strings.Join(body.Scopes, "%20"), body.State, body.RedirectURL)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"data": map[string]string{"url": authURL},
	})
}

func handleCreds(w http.ResponseWriter, r *http.Request) {
	enableCORS(w)
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/oauth2/creds/"), "/")
	name := parts[0]

	if r.Method == http.MethodPost {
		var body struct {
			Server string `json:"server"`
			Code   string `json:"code"`
		}
		json.NewDecoder(r.Body).Decode(&body)

		state.mu.Lock()
		state.creds[name] = map[string]string{
			"access_token": "fake-access-token-" + name,
			"server":       body.Server,
			"type":         "Bearer",
		}
		state.mu.Unlock()

		writeJSON(w, http.StatusNoContent, nil)
		return
	}

	if r.Method == http.MethodGet {
		state.mu.Lock()
		cred, ok := state.creds[name]
		state.mu.Unlock()

		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]interface{}{"errors": []string{"credential not found"}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"data": cred})
		return
	}

	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
}

func main() {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8200"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/sys/plugins/catalog/oauthapp", handlePluginCatalog)
	mux.HandleFunc("/v1/sys/mounts/oauth2", handleSysMounts)
	mux.HandleFunc("/v1/oauth2/servers/", handleServers)
	mux.HandleFunc("/v1/oauth2/auth-code-url", handleAuthCodeURL)
	mux.HandleFunc("/v1/oauth2/creds/", handleCreds)

	log.Printf("Fake OpenBao listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
