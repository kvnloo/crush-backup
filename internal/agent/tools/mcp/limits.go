package mcp

import (
	"context"
	"fmt"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	mcpoauth "github.com/charmbracelet/crush/internal/oauth/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// limitRequests ends a request that the server named name does not answer in
// time.
func limitRequests(name string, m config.MCPConfig) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			limit, setting := requestLimit(ctx, method, m)
			if limit == 0 {
				return next(ctx, method, req)
			}
			timedOut := fmt.Errorf("MCP server %q did not answer %s within %s; the user can change its %s setting, in seconds", name, method, limit, setting)
			ctx, cancel := context.WithTimeoutCause(ctx, limit, timedOut)
			defer cancel()
			result, err := next(ctx, method, req)
			if err != nil && context.Cause(ctx) == timedOut {
				return nil, timedOut
			}
			return result, err
		}
	}
}

// requestLimit returns how long a request may take, or zero for no limit, and
// the setting that decides it.
func requestLimit(ctx context.Context, method string, m config.MCPConfig) (time.Duration, string) {
	switch method {
	case "tools/call", "resources/read", "prompts/get":
		return m.GetToolTimeout(), "tool_timeout"
	case "tools/list", "prompts/list", "resources/list":
		if m.OAuth && mcpoauth.IsInteractive(ctx) {
			// The user may be sent to sign in first.
			return config.DefaultMCPToolTimeout, "timeout"
		}
		return mcpTimeout(m), "timeout"
	}
	return 0, ""
}

// stuckWriteGrace is how long a write may outlive its request.
const stuckWriteGrace = time.Second

// stdioTransport kills a server that stops reading its input. The SDK's write
// ignores its context, and holds up every later one.
type stdioTransport struct {
	*mcp.CommandTransport
}

// unwrapTransport implements [transportWrapper].
func (t stdioTransport) unwrapTransport() mcp.Transport { return t.CommandTransport }

// Connect implements [mcp.Transport].
func (t stdioTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.CommandTransport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return stdioConn{conn, t.Command.Cancel}, nil
}

type stdioConn struct {
	mcp.Connection
	kill func() error
}

func (c stdioConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	written := make(chan struct{})
	defer close(written)
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-written:
		case <-time.After(stuckWriteGrace):
			_ = c.kill()
		}
	})
	defer stop()
	return c.Connection.Write(ctx, msg)
}
