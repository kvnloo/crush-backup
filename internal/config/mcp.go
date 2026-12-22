package config

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/oauth"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// SetMCPServerDisabledConfig persists the disabled flag of a single MCP
// server in the given scope's config file. It does not touch the running
// client; callers coordinate the runtime state separately. It fails when
// the server is not configured, so a typo can never create an empty
// config entry carrying only the disabled flag.
func (s *ConfigStore) SetMCPServerDisabledConfig(scope Scope, name string, disabled bool) error {
	if _, ok := s.Config().MCP[name]; !ok {
		return fmt.Errorf("mcp %q is not configured", name)
	}
	return s.update(scope, func(c *Config) map[string]any {
		m := c.MCP[name]
		m.Disabled = disabled
		c.MCP[name] = m
		return map[string]any{KeyPath("mcp", name, "disabled"): disabled}
	})
}

// An MCP server's login is saved with the server's address, because another
// project can have a server of the same name elsewhere. It is kept in the
// server's own entry, where every version of Crush looks for it. If that
// holds the login for another address, it is kept in mcp_logins instead,
// which older versions ignore.

// mcpLoginPath returns where data holds the login of the MCP server name for
// address, or "" if there is none. A login saved before Crush kept addresses
// has an empty one.
func mcpLoginPath(data []byte, name, address string) string {
	path := KeyPath("mcp", name, "oauth_token")
	if login := gjson.GetBytes(data, path); login.Exists() && login.Get("server_url").String() == address {
		return path
	}
	path = KeyPath("mcp_logins", name, address)
	if address != "" && gjson.GetBytes(data, path).Exists() {
		return path
	}
	return ""
}

// MCPLogin returns the login of the MCP server name at address, or nil if it
// has none. A login without an address counts for every address.
func (s *ConfigStore) MCPLogin(name, address string) *oauth.Token {
	// The merged config could mix the login with what other files say.
	data, _ := fsext.ReadFile(s.globalDataPath)
	if path := cmp.Or(mcpLoginPath(data, name, address), mcpLoginPath(data, name, "")); path != "" {
		login := new(oauth.Token)
		if err := json.Unmarshal([]byte(gjson.GetBytes(data, path).Raw), login); err != nil {
			slog.Warn("Failed to read MCP login", "name", name, "error", err)
			return nil
		}
		return login
	}
	if gjson.GetBytes(data, KeyPath("mcp", name, "oauth_token")).Exists() {
		return nil
	}
	// Crush saved none, but another config file can hold one.
	if login := s.Config().MCP[name].OAuthToken; login != nil && (login.ServerURL == "" || login.ServerURL == address) {
		return login
	}
	return nil
}

// SaveMCPLogin saves the login of the MCP server name for its ServerURL. It
// replaces the previous one for that address, and one without an address.
func (s *ConfigStore) SaveMCPLogin(name string, login *oauth.Token) error {
	return s.editMCPLogins(func(data []byte) ([]byte, error) {
		path := cmp.Or(mcpLoginPath(data, name, login.ServerURL), mcpLoginPath(data, name, ""))
		if path == "" {
			path = KeyPath("mcp", name, "oauth_token")
			if gjson.GetBytes(data, path).Exists() {
				path = KeyPath("mcp_logins", name, login.ServerURL)
			}
		}
		return sjson.SetBytes(data, path, login)
	})
}

// SetMCPLoginAddress saves address with a login of the MCP server name that
// has none yet.
func (s *ConfigStore) SetMCPLoginAddress(name, address string) error {
	return s.editMCPLogins(func(data []byte) ([]byte, error) {
		path := mcpLoginPath(data, name, "")
		if path == "" {
			return data, nil
		}
		return sjson.SetBytes(data, path+".server_url", address)
	})
}

// RemoveMCPLogin forgets the login of the MCP server name for address, which
// is empty for a login without one.
func (s *ConfigStore) RemoveMCPLogin(name, address string) error {
	return s.editMCPLogins(func(data []byte) ([]byte, error) {
		path := mcpLoginPath(data, name, address)
		if path == "" {
			return data, nil
		}
		data, err := sjson.DeleteBytes(data, path)
		if err != nil {
			return nil, err
		}
		// An empty entry would be a broken server in every project without
		// this one.
		for _, section := range []string{"mcp", "mcp_logins"} {
			entry := KeyPath(section, name)
			if left := gjson.GetBytes(data, entry); left.IsObject() && len(left.Map()) == 0 {
				if data, err = sjson.DeleteBytes(data, entry); err != nil {
					return nil, err
				}
			}
		}
		return data, nil
	})
}

// editMCPLogins changes the global data file, which holds the logins.
func (s *ConfigStore) editMCPLogins(edit func(data []byte) ([]byte, error)) error {
	if err := s.atomicWrite(ScopeGlobal, edit); err != nil {
		return err
	}
	if err := s.autoReload(context.Background()); err != nil {
		slog.Warn("Config file updated but failed to reload in-memory state", "error", err)
	}
	return nil
}
