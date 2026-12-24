package mcp

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	mcpoauth "github.com/charmbracelet/crush/internal/oauth/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// stopReading makes the stdio test server's break tool stop it from reading.
const stopReading = "reading"

// breakable gives the stdio test server a break tool, which makes it hang on
// a method or stop reading, and returns the transport to run it on.
func breakable(server *mcp.Server) mcp.Transport {
	var broken atomic.Value
	hangIf := func(what string) {
		if broken.Load() == what {
			select {}
		}
	}
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			hangIf(method)
			return next(ctx, method, req)
		}
	})
	type args struct {
		What string `json:"what"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "break"}, func(_ context.Context, _ *mcp.CallToolRequest, a args) (*mcp.CallToolResult, any, error) {
		broken.Store(a.What)
		return &mcp.CallToolResult{}, nil, nil
	})
	return &mcp.IOTransport{Reader: breakableReader{os.Stdin, hangIf}, Writer: os.Stdout}
}

type breakableReader struct {
	io.ReadCloser
	hangIf func(string)
}

func (r breakableReader) Read(p []byte) (int, error) {
	r.hangIf(stopReading)
	return r.ReadCloser.Read(p)
}

// startBreakable connects to a stdio test server and breaks it.
func startBreakable(t *testing.T, m config.MCPConfig, what string) *Manager {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	m.Type, m.Command = config.MCPStdio, exe
	m.Env = map[string]string{stdioServerEnv: "1", stdioServerIDEnv: "fine"}
	mgr := NewManager(config.NewTestStore(&config.Config{
		Options: &config.Options{DataDirectory: t.TempDir()},
		MCP:     config.MCPs{"srv": m},
	}))
	t.Cleanup(func() { _ = mgr.Close(context.Background()) })
	require.NoError(t, mgr.InitializeSingle(t.Context(), "srv"))
	_, err = mgr.RunTool(t.Context(), "srv", "break", `{"what":"`+what+`"}`)
	require.NoError(t, err)
	return mgr
}

// endsSoon fails the test when call hangs, instead of hanging with it.
func endsSoon(t *testing.T, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		require.FailNow(t, "the call never ended")
		return nil
	}
}

func TestToolCallTimesOut(t *testing.T) {
	t.Parallel()
	mgr := startBreakable(t, config.MCPConfig{ToolTimeout: new(1)}, "tools/call")
	err := endsSoon(t, func() error {
		_, err := mgr.RunTool(t.Context(), "srv", "whoami", "{}")
		return err
	})
	require.EqualError(t, err, `MCP server "srv" did not answer tools/call within 1s; the user can change its tool_timeout setting, in seconds`)
	require.NoError(t, mgr.RefreshTools(t.Context(), "srv"), "the session stays usable")
}

func TestRefreshTimesOut(t *testing.T) {
	t.Parallel()
	mgr := startBreakable(t, config.MCPConfig{Timeout: 2}, "tools/list")
	err := endsSoon(t, func() error { return mgr.RefreshTools(t.Context(), "srv") })
	require.ErrorContains(t, err, "did not answer tools/list within 2s")
}

// A server that stops reading blocks a write larger than the pipe's buffer,
// and with it every later request.
func TestServerThatStopsReadingIsReplaced(t *testing.T) {
	t.Parallel()
	huge := `{"text":"` + strings.Repeat("x", 4<<20) + `"}`

	for name, call := range map[string]func(*testing.T, *Manager) error{
		"when the call times out": func(t *testing.T, mgr *Manager) error {
			_, err := mgr.RunTool(t.Context(), "srv", "whoami", huge)
			require.ErrorContains(t, err, "did not answer tools/call within 2s")
			return err
		},
		"when the user stops it": func(t *testing.T, mgr *Manager) error {
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			_, err := mgr.RunTool(ctx, "srv", "whoami", huge)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mgr := startBreakable(t, config.MCPConfig{ToolTimeout: new(2)}, stopReading)
			require.Error(t, endsSoon(t, func() error { return call(t, mgr) }))
			require.NoError(t, endsSoon(t, func() error {
				result, err := mgr.RunTool(t.Context(), "srv", "whoami", "{}")
				if err == nil && result.Content != "fine" {
					return errors.New(result.Content)
				}
				return err
			}), "a new server takes over")
		})
	}
}

func TestLimitRequests(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		m      config.MCPConfig
		method string
		takes  time.Duration
		ok     bool
	}{
		"slow tool":      {config.MCPConfig{}, "tools/call", 9 * time.Minute, true},
		"stuck tool":     {config.MCPConfig{}, "tools/call", 11 * time.Minute, false},
		"raised limit":   {config.MCPConfig{ToolTimeout: new(1800)}, "tools/call", 11 * time.Minute, true},
		"no limit":       {config.MCPConfig{ToolTimeout: new(0)}, "resources/read", 24 * time.Hour, true},
		"stuck list":     {config.MCPConfig{ToolTimeout: new(0)}, "tools/list", 11 * time.Second, false},
		"other requests": {config.MCPConfig{}, "subscriptions/listen", 24 * time.Hour, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				_, err := limitRequests("srv", tt.m)(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
					select {
					case <-time.After(tt.takes):
						return nil, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				})(t.Context(), tt.method, nil)
				require.Equal(t, tt.ok, err == nil, err)
			})
		})
	}

	oauth := config.MCPConfig{OAuth: true}
	limit, _ := requestLimit(mcpoauth.WithInteractive(t.Context()), "tools/list", oauth)
	require.Greater(t, limit, 5*time.Minute, "the user may be signing in")
	limit, _ = requestLimit(mcpoauth.WithoutInteractive(t.Context()), "tools/list", oauth)
	require.Equal(t, 30*time.Second, limit, "nobody can sign in")
}
