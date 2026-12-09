package chat

import (
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// renderCancelledBash renders a finished bash call with the given result as
// plain text.
func renderCancelledBash(t *testing.T, result message.ToolResult, canceled bool) string {
	t.Helper()
	sty := styles.CharmtonePantera()
	result.ToolCallID = "c1"
	item := NewToolMessageItem(&sty, "m1",
		message.ToolCall{ID: "c1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
		&result, canceled, "/tmp",
	)
	return ansi.Strip(item.Render(120))
}

// An error result on a cancelled turn is the interruption, not a tool failure;
// "context canceled" is what sessions saved before the agent relabelled it hold.
func TestCancelledTurnRendersToolErrorAsCancelled(t *testing.T) {
	t.Parallel()

	for _, content := range []string{"tool call was interrupted and did not produce a result", "context canceled"} {
		out := renderCancelledBash(t, message.ToolResult{Content: content, IsError: true}, true)
		require.Contains(t, out, "Canceled")
		require.NotContains(t, out, content)
	}
}

// A repaired session has no live cancellation flag, but its interrupted
// result still is not a tool failure.
func TestInterruptedToolWithoutCancellationMarkerRendersAsWarning(t *testing.T) {
	t.Parallel()

	content := "tool call was interrupted and did not produce a result, you may retry this call if the result is still needed"
	result := message.ToolResult{Content: content, IsError: true}
	out := renderCancelledBash(t, result, false)
	require.Contains(t, out, "WARN")
	require.NotContains(t, out, "ERROR")
	require.Contains(t, out, "Tool call interrupted.")
	require.NotContains(t, out, content)

	sty := styles.CharmtonePantera()
	collapsed := ansi.Strip(toolErrorContent(&sty, &result, 120))
	require.Contains(t, collapsed, "WARN")
	require.NotContains(t, collapsed, "ERROR")
	require.Contains(t, collapsed, "Tool call interrupted.")
	require.NotContains(t, collapsed, content)
}

// A tool that finished before the turn was cancelled keeps its output.
func TestCancelledTurnKeepsSuccessfulToolOutput(t *testing.T) {
	t.Parallel()

	out := renderCancelledBash(t, message.ToolResult{Content: "main.go"}, true)
	require.Contains(t, out, "main.go")
	require.NotContains(t, out, "Canceled")
}

// Without a cancellation, a genuine tool error still reads as an error.
func TestToolErrorStillRendersAsError(t *testing.T) {
	t.Parallel()

	require.Contains(t, renderCancelledBash(t, message.ToolResult{Content: "no such file", IsError: true}, false), "no such file")
}
