// Package server provides the HTTP transport for the Integration Aggregator.
// It maps the required API paths to service methods and enforces security
// hygiene: tokens and secrets are never logged and never returned outside the
// token endpoint.
package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Rizwank123/integration-aggregator-takehome/internal/aggregator"
)

// Handler binds HTTP routes to the aggregator Service.
type Handler struct {
	service *aggregator.Service
}

// New creates a Handler.
func New(service *aggregator.Service) *Handler {
	return &Handler{service: service}
}

// Routes registers all endpoints on the given mux.
func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /providers", h.registerProvider)
	mux.HandleFunc("POST /providers/{provider}/users/{user}/connect", h.connectUser)
	mux.HandleFunc("GET /callback", h.callback)
	mux.HandleFunc("GET /{provider}/{user}", h.retrieveToken)
	mux.HandleFunc("GET /requests/{id}", h.getRequest)
	mux.HandleFunc("GET /healthz", h.healthz)
}

// ---------- request/response types ----------

type registerProviderRequest struct {
	Name         string `json:"name"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

type connectResponse struct {
	AuthURL string `json:"auth_url"`
	State   string `json:"state"`
}

type retrieveResponse struct {
	RequestID string `json:"request_id"`
	Location  string `json:"location"`
}

type requestStatusResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Token  string `json:"token,omitempty"`
	Error  string `json:"error,omitempty"`
}

// ---------- helpers ----------

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func pathValue(r *http.Request, key string) string {
	return r.PathValue(key)
}

// ---------- handlers ----------

// registerProvider handles POST /providers.
// Registers an OAuth provider. The client secret is sent to OpenBao only.
func (h *Handler) registerProvider(w http.ResponseWriter, r *http.Request) {
	var req registerProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" || req.ClientID == "" || req.ClientSecret == "" {
		writeError(w, http.StatusBadRequest, "name, client_id and client_secret are required")
		return
	}

	if err := h.service.RegisterProvider(r.Context(), req.Name, req.ClientID, req.ClientSecret); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to register provider")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"status": "registered"})
}

// connectUser handles POST /providers/{provider}/users/{user}/connect.
// Starts a connection and returns the authorization URL and state.
func (h *Handler) connectUser(w http.ResponseWriter, r *http.Request) {
	provider := pathValue(r, "provider")
	user := pathValue(r, "user")
	if provider == "" || user == "" {
		writeError(w, http.StatusBadRequest, "provider and user are required")
		return
	}

	result, err := h.service.ConnectUser(r.Context(), provider, user)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start connection")
		return
	}
	writeJSON(w, http.StatusOK, connectResponse{
		AuthURL: result.AuthURL,
		State:   result.State,
	})
}

// callback handles GET /callback.
// Receives the authorization code and state, completes the exchange via the
// plugin. Redirects the user back with a connected status.
func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" || state == "" {
		writeError(w, http.StatusBadRequest, "code and state are required")
		return
	}

	if err := h.service.Callback(r.Context(), code, state); err != nil {
		if strings.Contains(err.Error(), "invalid or expired state") {
			writeError(w, http.StatusBadRequest, "invalid or expired state")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to complete connection")
		return
	}

	// Signal successful connection without exposing any tokens.
	writeJSON(w, http.StatusOK, map[string]string{"status": "connected"})
}

// retrieveToken handles GET /{provider}/{user}.
// Returns 202 Accepted with a request ID and Location header; a background
// worker fulfills the request against OpenBao.
func (h *Handler) retrieveToken(w http.ResponseWriter, r *http.Request) {
	provider := pathValue(r, "provider")
	user := pathValue(r, "user")
	if provider == "" || user == "" {
		writeError(w, http.StatusBadRequest, "provider and user are required")
		return
	}

	result, err := h.service.RetrieveToken(r.Context(), provider, user)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to queue token retrieval")
		return
	}

	w.Header().Set("Location", result.Location)
	writeJSON(w, http.StatusAccepted, retrieveResponse{
		RequestID: result.RequestID,
		Location:  result.Location,
	})
}

// getRequest handles GET /requests/{id}.
// Polls for the status/result of an async token-retrieval request.
// The token is only ever returned from this endpoint.
func (h *Handler) getRequest(w http.ResponseWriter, r *http.Request) {
	id := pathValue(r, "id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "request id is required")
		return
	}

	req := h.service.GetRequest(id)
	if req == nil {
		writeError(w, http.StatusNotFound, "request not found")
		return
	}

	resp := requestStatusResponse{
		ID:     req.ID,
		Status: string(req.Status),
	}
	if req.Status == aggregator.StatusDone {
		resp.Token = req.Token
	}
	if req.Status == aggregator.StatusFailed && req.Err != nil {
		resp.Error = req.Err.Error()
	}

	status := http.StatusOK
	if req.Status == aggregator.StatusQueued || req.Status == aggregator.StatusInProgress {
		status = http.StatusAccepted
	}
	writeJSON(w, status, resp)
}

// healthz handles GET /healthz. A simple liveness/readiness probe endpoint.
// It returns 200 when the service is up. It never touches OpenBao and never
// exposes secrets or tokens.
func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
