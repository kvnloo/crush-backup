package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/oauth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// TestOAuthTokenOfServerWithDotsInName covers saving and forgetting the login
// of a server that is named after its host. Its name must not be read as
// nested config keys, or the login is not found again.
func TestOAuthTokenOfServerWithDotsInName(t *testing.T) {
	const name = "mcp.example.com"
	dir := t.TempDir()
	t.Setenv("CRUSH_GLOBAL_CONFIG", dir)
	t.Setenv("CRUSH_GLOBAL_DATA", dir)
	t.Setenv("CRUSH_DISABLE_PROVIDER_AUTO_UPDATE", "1")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "crush.json"),
		[]byte(`{"mcp": {"`+name+`": {"type": "http", "url": "http://127.0.0.1:1", "oauth": true}}}`), 0o600))
	cfg, err := config.Load(t.Context(), t.TempDir(), t.TempDir(), false)
	require.NoError(t, err)
	// Every write reloads the config from disk.
	token := func() *oauth.Token {
		require.Len(t, cfg.Config().MCP, 1)
		return cfg.Config().MCP[name].OAuthToken
	}

	const address = "http://127.0.0.1:1"
	store := configTokenStore{cfg, name, address}
	store.Save(&oauth.Token{AccessToken: "token"})
	require.Equal(t, &oauth.Token{AccessToken: "token", ServerURL: address}, token())
	store.Remove(errors.New("rejected"))
	require.Nil(t, token())

	store.Save(&oauth.Token{AccessToken: "token"})
	clearOAuthToken(cfg, name, token())
	require.Nil(t, token())
}

// loginServer is an MCP server that lets in only requests with its token.
type loginServer struct {
	*httptest.Server

	mu    sync.Mutex
	token string
	sent  map[string]bool // Authorization headers it received
}

func newLoginServer(t *testing.T, token string) *loginServer {
	t.Helper()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	}, nil)
	s := &loginServer{token: token, sent: make(map[string]bool)}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		s.mu.Lock()
		s.sent[auth] = true
		ok := auth == "Bearer "+s.token
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	return s
}

// got reports whether the server was sent token.
func (s *loginServer) got(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent["Bearer "+token]
}

func (s *loginServer) setToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = token
}

// login returns the login with the given token as Crush saves it.
func login(token, address string) *oauth.Token {
	return &oauth.Token{
		AccessToken: token, ExpiresIn: 3600, ExpiresAt: time.Now().Add(time.Hour).Unix(), ServerURL: address,
		Client: &oauth.OAuthClient{ClientID: "crush", TokenURL: "http://127.0.0.1:1/token"},
	}
}

// loginSetup is a user who has an MCP server called tracker, with a login.
type loginSetup struct {
	t    *testing.T
	file string
}

func newLoginSetup(t *testing.T, serverURL string, login *oauth.Token) loginSetup {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CRUSH_GLOBAL_CONFIG", dir)
	t.Setenv("CRUSH_GLOBAL_DATA", dir)
	t.Setenv("CRUSH_DISABLE_PROVIDER_AUTO_UPDATE", "1")
	data, err := json.Marshal(map[string]any{"mcp": config.MCPs{
		"tracker": {Type: config.MCPHttp, URL: serverURL, OAuth: true, OAuthToken: login},
	}})
	require.NoError(t, err)
	s := loginSetup{t, filepath.Join(dir, "crush.json")}
	require.NoError(t, os.WriteFile(s.file, data, 0o600))
	return s
}

func (s loginSetup) saved() string {
	s.t.Helper()
	data, err := os.ReadFile(s.file)
	require.NoError(s.t, err)
	return string(data)
}

// open starts tracker in a project that has it at serverURL, or where the
// user has it if that is empty, and expects it to end up in state want.
func (s loginSetup) open(serverURL string, want State) *Manager {
	s.t.Helper()
	workDir := s.t.TempDir()
	if serverURL != "" {
		project := fmt.Sprintf(`{"mcp": {"tracker": {"url": %q}}}`, serverURL)
		require.NoError(s.t, os.WriteFile(filepath.Join(workDir, "crush.json"), []byte(project), 0o600))
	}
	cfg, err := config.Load(s.t.Context(), workDir, s.t.TempDir(), false)
	require.NoError(s.t, err)
	mgr := NewManager(cfg)
	s.t.Cleanup(func() { _ = mgr.Close(context.Background()) })
	_ = mgr.InitializeSingle(s.t.Context(), "tracker")
	info, ok := mgr.GetState("tracker")
	require.True(s.t, ok)
	require.Equal(s.t, want, info.State)
	return mgr
}

// TestLoginGoesOnlyToItsServer covers a project with an MCP server that has
// the name of one of the user's, but another address.
func TestLoginGoesOnlyToItsServer(t *testing.T) {
	mine, other := newLoginServer(t, "mine"), newLoginServer(t, "other")
	s := newLoginSetup(t, mine.URL, login("mine", mine.URL))
	before := s.saved()

	mgr := s.open(other.URL, StateNeedsAuth)
	require.False(t, other.got("mine"), "the login went to another server")
	require.Equal(t, before, s.saved())

	// Signing in there keeps both.
	configTokenStore{mgr.cfg, "tracker", loginAddress(other.URL)}.Save(login("other", ""))
	s.open(other.URL, StateConnected)
	s.open("", StateConnected)
	require.False(t, other.got("mine"))
	require.False(t, mine.got("other"))
}

// TestLoginWithoutAddress covers a login saved before Crush kept addresses.
func TestLoginWithoutAddress(t *testing.T) {
	mine, other := newLoginServer(t, "mine"), newLoginServer(t, "other")

	t.Run("gets the one of the server that accepts it", func(t *testing.T) {
		s := newLoginSetup(t, mine.URL+"/", login("mine", ""))
		mgr := s.open("", StateConnected)
		require.Equal(t, mine.URL, mgr.cfg.Config().MCP["tracker"].OAuthToken.ServerURL)
		s.open(other.URL, StateNeedsAuth)
		require.False(t, other.got("mine"))
	})
	t.Run("gets none while the server is down", func(t *testing.T) {
		s := newLoginSetup(t, "http://127.0.0.1:1", login("mine", ""))
		before := s.saved()
		s.open("", StateError)
		require.Equal(t, before, s.saved())
	})
}

// TestRejectedLoginIsForgottenAlone covers a server that turns its login away
// while one of the same name at another address has a login too.
func TestRejectedLoginIsForgottenAlone(t *testing.T) {
	mine, other := newLoginServer(t, "mine"), newLoginServer(t, "other")
	setup := func(t *testing.T, mineToken, otherToken string) loginSetup {
		s := newLoginSetup(t, mine.URL, login(mineToken, mine.URL))
		mgr := s.open(other.URL, StateNeedsAuth)
		configTokenStore{mgr.cfg, "tracker", other.URL}.Save(login(otherToken, ""))
		return s
	}
	requireOnly := func(t *testing.T, mgr *Manager, token, address, rejected string) {
		t.Helper()
		require.Equal(t, token, mgr.cfg.MCPLogin("tracker", address).AccessToken)
		require.Nil(t, mgr.cfg.MCPLogin("tracker", rejected))
	}

	t.Run("the user's", func(t *testing.T) {
		mgr := setup(t, "expired", "other").open("", StateNeedsAuth)
		requireOnly(t, mgr, "other", other.URL, mine.URL)
	})
	t.Run("the project's", func(t *testing.T) {
		mgr := setup(t, "mine", "expired").open(other.URL, StateNeedsAuth)
		requireOnly(t, mgr, "mine", mine.URL, other.URL)
	})
	t.Run("while it is connected", func(t *testing.T) {
		mgr := setup(t, "mine", "other").open(other.URL, StateConnected)
		other.setToken("changed")
		t.Cleanup(func() { other.setToken("other") })
		_, err := mgr.getOrRenewClient(t.Context(), "tracker")
		require.Error(t, err)
		requireOnly(t, mgr, "mine", mine.URL, other.URL)
	})
}

func TestLoginAddress(t *testing.T) {
	t.Parallel()
	const address = "https://mcp.example.com/mcp"
	for _, same := range []string{
		address, address + "/", "https://MCP.example.com/mcp", address + "?key=secret#top", "https://me:secret@mcp.example.com/mcp",
	} {
		require.Equal(t, address, loginAddress(same))
	}
	for _, different := range []string{
		"http://mcp.example.com/mcp", "https://example.com/mcp", "https://mcp.example.com:8443/mcp", "https://mcp.example.com/sse", "https://mcp.example.com",
	} {
		require.NotEqual(t, address, loginAddress(different))
	}
}
