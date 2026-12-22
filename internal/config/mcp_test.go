package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/charmbracelet/crush/internal/oauth"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSetMCPServerDisabledConfigRequiresConfiguredServer(t *testing.T) {
	t.Parallel()

	store := NewTestStore(&Config{MCP: map[string]MCPConfig{"docker": {}}})
	err := store.SetMCPServerDisabledConfig(ScopeGlobal, "nope", true)
	require.ErrorContains(t, err, "not configured", "unknown servers must not create empty config entries")
}

// TestSetMCPServerDisabledConfigKeepsNamesWhole covers server names with
// characters that mean something in a config path, above all the dot.
func TestSetMCPServerDisabledConfigKeepsNamesWhole(t *testing.T) {
	for _, name := range []string{"my.server", "@scope/server", `a\b*c`} {
		t.Run(name, func(t *testing.T) {
			workDir, dataDir := isolateLoadEnv(t)
			t.Setenv("CRUSH_DISABLE_PROVIDER_AUTO_UPDATE", "1")
			resetProviderState()
			t.Cleanup(resetProviderState)

			server := MCPConfig{Type: MCPStdio, Command: "server"}
			project, err := json.Marshal(map[string]any{"mcp": MCPs{name: server}})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(workDir, "crush.json"), project, 0o600))
			store, err := Load(t.Context(), workDir, dataDir, false)
			require.NoError(t, err)

			for _, disabled := range []bool{true, false} {
				require.NoError(t, store.SetMCPServerDisabledConfig(ScopeGlobal, name, disabled))
				require.NoError(t, store.ReloadFromDisk(t.Context()))
				server.Disabled = disabled
				require.Equal(t, MCPs{name: server}, store.Config().MCP)
			}
		})
	}
}

// TestMCPLogins covers the logins of servers that share a name.
func TestMCPLogins(t *testing.T) {
	const (
		name = "my.server"
		a    = "https://a.example.com/mcp"
		b    = "https://b.example.com/mcp"
		c    = "https://c.example.com/mcp"
	)
	load := func(t *testing.T, user, project string) *ConfigStore {
		t.Helper()
		workDir, dataDir := isolateLoadEnv(t)
		t.Setenv("CRUSH_DISABLE_PROVIDER_AUTO_UPDATE", "1")
		resetProviderState()
		t.Cleanup(resetProviderState)
		require.NoError(t, os.MkdirAll(filepath.Dir(GlobalConfig()), 0o755))
		require.NoError(t, os.WriteFile(GlobalConfig(), []byte(user), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "crush.json"), []byte(project), 0o600))
		store, err := Load(t.Context(), workDir, dataDir, false)
		require.NoError(t, err)
		return store
	}
	save := func(store *ConfigStore, token, address string) {
		require.NoError(t, store.SaveMCPLogin(name, &oauth.Token{AccessToken: token, ServerURL: address}))
	}
	// logins returns the tokens for a, b and c.
	logins := func(store *ConfigStore) (tokens [3]string) {
		for i, address := range []string{a, b, c} {
			if login := store.MCPLogin(name, address); login != nil {
				tokens[i] = login.AccessToken
			}
		}
		return tokens
	}
	// inEntry returns the token in the server's entry, which is the one older
	// versions of Crush use.
	inEntry := func(t *testing.T) string {
		data, err := os.ReadFile(GlobalConfigData())
		require.NoError(t, err)
		return gjson.GetBytes(data, KeyPath("mcp", name, "oauth_token", "access_token")).String()
	}

	t.Run("each address has its own", func(t *testing.T) {
		store := load(t, `{}`, `{}`)
		require.Equal(t, [3]string{}, logins(store))
		save(store, "a1", a)
		save(store, "b1", b)
		require.Equal(t, [3]string{"a1", "b1", ""}, logins(store))
		save(store, "a2", a)
		save(store, "b2", b)
		require.Equal(t, [3]string{"a2", "b2", ""}, logins(store))
		require.Equal(t, "a2", inEntry(t))

		require.NoError(t, store.RemoveMCPLogin(name, b))
		require.Equal(t, [3]string{"a2", "", ""}, logins(store))
		save(store, "b3", b)
		require.NoError(t, store.RemoveMCPLogin(name, a))
		require.Equal(t, [3]string{"", "b3", ""}, logins(store))
	})

	t.Run("one without an address counts where there is no other", func(t *testing.T) {
		store := load(t, `{}`, `{}`)
		save(store, "a1", a)
		save(store, "b1", b)
		// An older version of Crush renews the one in the entry.
		require.NoError(t, store.SetConfigField(ScopeGlobal, KeyPath("mcp", name, "oauth_token"), oauth.Token{AccessToken: "a2"}))
		require.Equal(t, [3]string{"a2", "b1", "a2"}, logins(store))
		require.NoError(t, store.RemoveMCPLogin(name, a))
		require.Equal(t, [3]string{"a2", "b1", "a2"}, logins(store), "it is not known to be for a")

		require.NoError(t, store.SetMCPLoginAddress(name, a))
		require.Equal(t, [3]string{"a2", "b1", ""}, logins(store))
		require.NoError(t, store.SetMCPLoginAddress(name, c))
		require.Equal(t, [3]string{"a2", "b1", ""}, logins(store), "it has an address already")
	})

	t.Run("one without an address is replaced or removed", func(t *testing.T) {
		store := load(t, `{}`, `{}`)
		save(store, "old", "")
		save(store, "a1", a)
		require.Equal(t, [3]string{"a1", "", ""}, logins(store))
		require.NoError(t, store.RemoveMCPLogin(name, a))
		save(store, "old", "")
		require.NoError(t, store.RemoveMCPLogin(name, ""))
		require.Equal(t, [3]string{}, logins(store))
	})

	t.Run("nothing is left behind of the last one", func(t *testing.T) {
		store := load(t, `{}`, `{}`)
		requireFile := func(want string) {
			t.Helper()
			data, err := os.ReadFile(GlobalConfigData())
			require.NoError(t, err)
			require.JSONEq(t, want, string(data))
		}
		// Only a project has the server, so the entry holds just the login.
		require.NoError(t, os.MkdirAll(filepath.Dir(GlobalConfigData()), 0o755))
		require.NoError(t, os.WriteFile(GlobalConfigData(), []byte(`{
			"mcp": {
				"my.server": {
					"oauth_token": {"access_token": "a1", "server_url": "`+a+`"}
				}
			}
		}`), 0o600))
		save(store, "b1", b)
		save(store, "c1", c)
		require.NoError(t, store.RemoveMCPLogin(name, a))
		require.Empty(t, store.Config().MCP, "a broken server is left in every project without it")
		require.NoError(t, store.RemoveMCPLogin(name, b))
		require.Equal(t, [3]string{"", "", "c1"}, logins(store))
		require.NoError(t, store.RemoveMCPLogin(name, c))
		requireFile(`{"mcp": {}, "mcp_logins": {}}`)

		// An entry that holds more than the login stays.
		save(store, "a1", a)
		require.NoError(t, store.SetConfigField(ScopeGlobal, KeyPath("mcp", name, "disabled"), true))
		require.NoError(t, store.RemoveMCPLogin(name, a))
		requireFile(`{"mcp": {"my.server": {"disabled": true}}, "mcp_logins": {}}`)
	})

	t.Run("other config files do not change a saved one", func(t *testing.T) {
		store := load(t, `{}`, `{"mcp": {"`+name+`": {"type": "http", "url": "`+b+`", "oauth_token": {"server_url": "`+b+`"}}}}`)
		save(store, "a1", a)
		require.Equal(t, [3]string{"a1", "", ""}, logins(store))
	})

	t.Run("another config file can hold one", func(t *testing.T) {
		store := load(t, `{"mcp": {"`+name+`": {"type": "http", "url": "`+a+`", "oauth_token": {"access_token": "mine"}}}}`, `{}`)
		require.NoError(t, store.SetMCPLoginAddress(name, a))
		require.NoError(t, store.RemoveMCPLogin(name, ""))
		require.Equal(t, [3]string{"mine", "mine", "mine"}, logins(store))
		save(store, "a1", a)
		require.Equal(t, [3]string{"a1", "", ""}, logins(store))
	})
}
