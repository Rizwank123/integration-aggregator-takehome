// Package openbao provides a minimal HTTP client for the OpenBao oauthapp
// secrets engine plugin.
//
// The service never holds OAuth tokens or client secrets itself; it only
// orchestrates calls to the plugin, which persists everything in OpenBao.
//
// Endpoints used (all under the plugin mount, default oauth2/):
//
//	POST /v1/oauth2/servers/{name}      register a provider (client secret)
//	POST /v1/oauth2/auth-code-url       build an authorization URL
//	POST /v1/oauth2/creds/{name}        exchange an authorization code
//	GET  /v1/oauth2/creds/{name}        read the current access token
//
// See: https://github.com/openbao/openbao-plugin-secrets-oauthapp
package openbao

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// Client talks to the OpenBao oauthapp plugin via the Vault-compatible HTTP API.
type Client struct {
	baseURL    string // e.g. http://openbao:8200
	mount      string // plugin mount path, e.g. "oauth2"
	token      string // OpenBao token
	httpClient *http.Client
}

// New creates an OpenBao client.
func New(baseURL, mount, token string) *Client {
	return &Client{
		baseURL:    baseURL,
		mount:      mount,
		token:      token,
		httpClient: &http.Client{},
	}
}

// ServerConfig holds the registration payload for a single OAuth provider.
type ServerConfig struct {
	Provider     string `json:"provider"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RedirectURL  string `json:"redirect_url,omitempty"`
}

// RegisterProvider writes a server configuration for a provider. The client
// secret is sent to OpenBao only and never returned by this client.
func (c *Client) RegisterProvider(name string, cfg ServerConfig) error {
	path := c.path("servers", name)
	_, err := c.post(path, cfg)
	return err
}

// AuthCodeURL requests an authorization URL for a server. The plugin builds the
// provider's consent URL and returns it.
type AuthCodeURLRequest struct {
	Server        string            `json:"server"`
	State         string            `json:"state"`
	Scopes        []string          `json:"scopes,omitempty"`
	RedirectURL   string            `json:"redirect_url,omitempty"`
	AuthURLParams map[string]string `json:"auth_url_params,omitempty"`
}

type AuthCodeURLResponse struct {
	URL string `json:"url"`
}

// AuthCodeURL returns the provider's authorization URL for the given state.
func (c *Client) AuthCodeURL(server string, req AuthCodeURLRequest) (string, error) {
	req.Server = server
	resp, err := c.post(c.path("auth-code-url"), req)
	if err != nil {
		return "", err
	}
	var out struct {
		Data AuthCodeURLResponse `json:"data"`
	}
	if err := unmarshal(resp, &out); err != nil {
		return "", err
	}
	return out.Data.URL, nil
}

// CredentialName is the storage key under which a user's OAuth credential is
// kept: creds/{provider}_{user}.
func CredentialName(provider, user string) string {
	return provider + "_" + user
}

// ExchangeCode hands the authorization code to the plugin, which exchanges it
// for access/refresh tokens and stores them under creds/{name}.
type ExchangeCodeRequest struct {
	Server          string            `json:"server"`
	Code            string            `json:"code"`
	RedirectURL     string            `json:"redirect_url,omitempty"`
	GrantType       string            `json:"grant_type,omitempty"`
	ProviderOptions map[string]string `json:"provider_options,omitempty"`
}

func (c *Client) ExchangeCode(name string, req ExchangeCodeRequest) error {
	// server identifies which registered provider config to use for the
	// exchange; callers must set it (e.g. the provider name).
	_, err := c.post(c.path("creds", name), req)
	return err
}

// Token holds the result of reading a credential.
type Token struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"type"`
}

// ReadToken returns the current access token for a stored credential. The
// plugin transparently refreshes expired tokens.
func (c *Client) ReadToken(name string) (string, error) {
	resp, err := c.get(c.path("creds", name))
	if err != nil {
		return "", err
	}
	var out struct {
		Data Token `json:"data"`
	}
	if err := unmarshal(resp, &out); err != nil {
		return "", err
	}
	return out.Data.AccessToken, nil
}

// path builds a Vault API path under the plugin mount.
func (c *Client) path(parts ...string) string {
	p := "/v1/" + c.mount
	for _, part := range parts {
		p += "/" + part
	}
	return p
}

// post sends a JSON write request to OpenBao.
func (c *Client) post(path string, body interface{}) ([]byte, error) {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return nil, fmt.Errorf("encode request: %w", err)
		}
	}
	req, err := http.NewRequest(http.MethodPost, c.baseURL+path, &buf)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	c.applyHeaders(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()
	return c.checkResponse(resp)
}

// get sends a JSON read request to OpenBao.
func (c *Client) get(path string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	c.applyHeaders(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()
	return c.checkResponse(resp)
}

func (c *Client) applyHeaders(req *http.Request) {
	req.Header.Set("X-Vault-Token", c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
}

// checkResponse validates an OpenBao response and returns the body bytes.
func (c *Client) checkResponse(resp *http.Response) ([]byte, error) {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &OpenBaoError{
			StatusCode: resp.StatusCode,
			Body:       string(body),
		}
	}
	return body, nil
}

// OpenBaoError represents a non-2xx response from OpenBao.
type OpenBaoError struct {
	StatusCode int
	Body       string
}

func (e *OpenBaoError) Error() string {
	return fmt.Sprintf("openbao: status %d: %s", e.StatusCode, e.Body)
}

func unmarshal(body []byte, out interface{}) error {
	return json.Unmarshal(body, out)
}
