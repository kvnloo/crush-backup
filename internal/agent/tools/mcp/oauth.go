package mcp

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/oauth"
	mcpoauth "github.com/charmbracelet/crush/internal/oauth/mcp"
)

// newOAuthHandler builds the OAuth handler shared by the HTTP and SSE
// transports. The Manager registers it once the transport exists.
func newOAuthHandler(ctx context.Context, cfg *config.ConfigStore, name, serverURL string, m config.MCPConfig, resolver config.VariableResolver) (*mcpoauth.Handler, error) {
	preregistered, err := preregisteredClient(m, resolver)
	if err != nil {
		return nil, err
	}
	address := loginAddress(serverURL)
	// Trim the trailing slash for PRM discovery compatibility.
	h, err := mcpoauth.NewHandler(name, strings.TrimSuffix(serverURL, "/"), cfg.MCPLogin(name, address), preregistered, configTokenStore{cfg, name, address}, mcpoauth.IsInteractive(ctx), m.OAuthCallbackPort)
	if err != nil {
		return nil, fmt.Errorf("failed to create OAuth handler for mcp %q: %w", name, err)
	}
	return h, nil
}

// loginAddress returns the address that a login for the server at serverURL is
// saved with. It leaves out the query and any password, which can be secret.
func loginAddress(serverURL string) string {
	u, err := url.Parse(serverURL)
	if err != nil {
		return serverURL
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + strings.TrimSuffix(u.EscapedPath(), "/")
}

// savedLogin returns the login of the MCP server m, or nil if it has none, and
// the address that logins for it are saved with.
func savedLogin(cfg *config.ConfigStore, name string, m config.MCPConfig) (login *oauth.Token, address string) {
	if !m.OAuth {
		return nil, ""
	}
	serverURL, err := m.ResolvedURL(cfg.Resolver())
	if err != nil {
		// Connecting fails the same way, before anything is sent.
		return m.OAuthToken, ""
	}
	address = loginAddress(serverURL)
	return cfg.MCPLogin(name, address), address
}

// preregisteredClient resolves the configured OAuth client, which servers
// without dynamic client registration (GitHub, Slack) require. Credentials
// go through the shell like other config values so $VAR and $(cmd) work.
func preregisteredClient(m config.MCPConfig, resolver config.VariableResolver) (*oauth.OAuthClient, error) {
	if strings.TrimSpace(m.OAuthClientID) == "" {
		return nil, nil
	}
	clientID, err := resolver.ResolveValue(m.OAuthClientID)
	if err != nil {
		return nil, fmt.Errorf("oauth_client_id: %w", err)
	}
	clientSecret, err := resolver.ResolveValue(m.OAuthClientSecret)
	if err != nil {
		return nil, fmt.Errorf("oauth_client_secret: %w", err)
	}
	return &oauth.OAuthClient{
		ClientID:     strings.TrimSpace(clientID),
		ClientSecret: strings.TrimSpace(clientSecret),
	}, nil
}

// configTokenStore persists the OAuth token for an MCP server's address in
// global config.
type configTokenStore struct {
	cfg     *config.ConfigStore
	name    string
	address string
}

func (s configTokenStore) Save(tok *oauth.Token) {
	tok.ServerURL = s.address
	if err := s.cfg.SaveMCPLogin(s.name, tok); err != nil {
		slog.Warn("Failed to persist MCP OAuth token", "name", s.name, "error", err)
		return
	}
	slog.Info("Persisted MCP OAuth token", "name", s.name)
}

func (s configTokenStore) Remove(reason error) {
	login := s.cfg.MCPLogin(s.name, s.address)
	if login == nil {
		return
	}
	if err := s.cfg.RemoveMCPLogin(s.name, login.ServerURL); err != nil {
		slog.Warn("Failed to remove rejected MCP OAuth token", "name", s.name, "error", err)
		return
	}
	slog.Info("Removed rejected MCP OAuth token; re-authorization required", "name", s.name, "reason", reason)
}
