package agent

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"testing"

	"charm.land/fantasy/v2"
	fantasyagent "charm.land/fantasy/v2/agent"
	"github.com/stretchr/testify/require"
)

func repairTestTools() []fantasyagent.Tool {
	var tools []fantasyagent.Tool
	for _, name := range []string{"view", "grep", "edit", "bash", "todos", "question", "glob", "fetch"} {
		tools = append(tools, fantasyagent.NewTool(name, name,
			func(context.Context, struct{}) (string, error) {
				return "", nil
			}))
	}
	return tools
}

// TestResolveToolName covers the wrong names real sessions sent, each of
// which used to fail with "tool not found".
func TestResolveToolName(t *testing.T) {
	t.Parallel()
	tools := repairTestTools()
	for in, want := range map[string]string{
		"View":                      "view",
		"Edit":                      "edit",
		"Grep":                      "grep",
		"Bash":                      "bash",
		"read":                      "view",
		"read_file":                 "view",
		"search":                    "grep",
		"todo":                      "todos",
		"todo_write":                "todos",
		"ask_user":                  "question",
		"edits":                     "edit",
		"multiedit":                 "edit",
		"download":                  "fetch",
		"view<|channel|>commentary": "view",
		" glob ":                    "glob",
	} {
		got, ok := resolveToolName(in, tools)
		require.True(t, ok, in)
		require.Equal(t, want, got, in)
	}

	for _, unknown := range []string{"git", "web_research", "find_and_replace", ""} {
		_, ok := resolveToolName(unknown, tools)
		require.False(t, ok, unknown)
	}

	// An alias only applies when its target is available.
	_, ok := resolveToolName("ask_user", repairTestTools()[:2])
	require.False(t, ok)
}

// TestRepairToolCallKeepsJSONRepair verifies the hook still repairs
// malformed input, which replacing fantasy's default would otherwise lose.
func TestRepairToolCallKeepsJSONRepair(t *testing.T) {
	t.Parallel()
	repaired, ok := repairToolCall(t.Context(),
		fantasy.ToolCall{ID: "c1", Name: "Read", Input: []byte(`{"file_path": "/a.go",}`)},
		errors.New("invalid input"),
		repairTestTools())
	require.True(t, ok)
	require.Equal(t, "view", repaired.Name)
	require.JSONEq(t, `{"file_path": "/a.go"}`, string(repaired.Input))
}

// misnamedToolModel calls "Read" with trailing-comma JSON, then finishes.
type misnamedToolModel struct{ calls int }

func (m *misnamedToolModel) Stream(context.Context, *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	m.calls++
	first := m.calls == 1
	return func(yield func(fantasy.Event, error) bool) {
		if first {
			raw := `{"file_path": "/a.go",}`
			quoted, _ := json.Marshal(raw)
			call := fantasy.ToolCall{ID: "c1", Name: "Read", Input: quoted, Invalid: true}
			yieldEvents([]fantasy.Event{
				{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "1"}},
				{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c1", Name: "Read"}}},
				{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: raw},
				{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &call}},
				{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
			}, yield)
			return
		}
		yieldEvents(textEvents("done"), yield)
	}
}

// TestRunRepairsMisnamedToolCall drives a real session: a call to "Read"
// with malformed JSON reaches the view tool instead of failing.
func TestRunRepairsMisnamedToolCall(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	var got string
	view := fantasyagent.NewTool("view", "view",
		func(_ context.Context, in struct {
			FilePath string `json:"file_path"`
		},
		) (string, error) {
			got = in.FilePath
			return "contents", nil
		})
	agent := testSessionAgent(env, &misnamedToolModel{}, &finishStreamModel{text: "title"}, "system", view)
	sess, err := env.sessions.Create(t.Context(), "s")
	require.NoError(t, err)
	_, err = agent.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "read it"})
	require.NoError(t, err)
	require.Equal(t, "/a.go", got, "the misnamed call ran view with the repaired input")
}
