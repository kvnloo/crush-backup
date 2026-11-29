package agent

import (
	"context"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestWithoutDisabledToolsHidesDisabledFetchSubagentTools(t *testing.T) {
	t.Parallel()

	stub := func(name string) fantasy.AgentTool {
		return fantasy.NewAgentTool(name, "stub", func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextResponse(""), nil
		})
	}
	all := []fantasy.AgentTool{
		stub("web_fetch"), stub("web_search"), stub("glob"),
		stub("grep"), stub("sourcegraph"), stub("view"),
	}

	got := withoutDisabledTools(all, []string{"view", "glob", "grep", "sourcegraph"})

	var names []string
	for _, tool := range got {
		names = append(names, tool.Info().Name)
	}
	require.Equal(t, []string{"web_fetch", "web_search"}, names)
}
