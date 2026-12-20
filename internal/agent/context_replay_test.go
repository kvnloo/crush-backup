package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	fantasyagent "charm.land/fantasy/v2/agent"
	"github.com/stretchr/testify/require"
)

type replayProbeModel struct {
	mu            sync.Mutex
	calls         []*fantasy.Request
	secondEntered chan struct{}
	releaseSecond chan struct{}
}

func (m *replayProbeModel) Stream(_ context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	m.mu.Lock()
	callNumber := len(m.calls)
	stored := *req
	stored.Messages = cloneFantasyMessages(req.Messages)
	stored.Tools = cloneToolSpecs(req.Tools)
	m.calls = append(m.calls, &stored)
	m.mu.Unlock()
	if callNumber == 1 && m.secondEntered != nil {
		close(m.secondEntered)
		<-m.releaseSecond
	}

	var events []fantasy.Event
	switch callNumber {
	case 0:
		events = reasoningTextToolEvents("reasoning-1", "Thinking.\n", "Working on it.\n\n", "call-1", "echo", `{"message":"hello"}`)
	case 1:
		events = textEvents("\nFinal answer.\n\n")
	default:
		events = textEvents("continued")
	}
	return func(yield func(fantasy.Event, error) bool) {
		yieldEvents(events, yield)
	}
}

func (m *replayProbeModel) recordedCalls() []*fantasy.Request {
	m.mu.Lock()
	defer m.mu.Unlock()

	calls := make([]*fantasy.Request, len(m.calls))
	for i, call := range m.calls {
		copied := *call
		copied.Messages = cloneFantasyMessages(call.Messages)
		calls[i] = &copied
	}
	return calls
}

// cloneToolSpecs copies a request's tool specs.
func cloneToolSpecs(specs []fantasy.ToolSpec) []fantasy.ToolSpec {
	if specs == nil {
		return nil
	}
	out := make([]fantasy.ToolSpec, len(specs))
	copy(out, specs)
	return out
}

// reasoningTextToolEvents is a stream with one reasoning part, one text part
// and one tool call.
func reasoningTextToolEvents(reasoningID, reasoning, text, callID, name, input string) []fantasy.Event {
	call := fantasy.ToolCall{ID: callID, Name: name, Input: []byte(input)}
	return []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "fake-1"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: reasoning},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: reasoning}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 1, Delta: text},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: text}},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: callID, Name: name}}},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: input},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &call}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
}

type longReplayProbeModel struct {
	mu        sync.Mutex
	calls     []*fantasy.Request
	toolSteps int
}

func (m *longReplayProbeModel) Stream(_ context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	m.mu.Lock()
	callNumber := len(m.calls)
	stored := *req
	stored.Messages = cloneFantasyMessages(req.Messages)
	stored.Tools = cloneToolSpecs(req.Tools)
	m.calls = append(m.calls, &stored)
	m.mu.Unlock()

	events := func() []fantasy.Event {
		if callNumber < m.toolSteps {
			padding := strings.Repeat(fmt.Sprintf("step-%02d payload ", callNumber), 160)
			reasoning := fmt.Sprintf("Reasoning step %02d.\n%s\n", callNumber, padding)
			text := fmt.Sprintf("\nProgress step %02d.\n%s\n\n", callNumber, padding)
			calls := make([]fantasy.ToolCall, 0, 2)
			for toolIndex := range 2 {
				input := fmt.Sprintf(`{"message":"tool step %02d result %d"}`, callNumber, toolIndex)
				calls = append(calls, fantasy.ToolCall{
					ID:    fmt.Sprintf("call-%02d-%d", callNumber, toolIndex),
					Name:  "echo",
					Input: []byte(input),
				})
			}
			return longStepEvents(reasoning, text, calls)
		}
		if callNumber == m.toolSteps {
			return textEvents("\nStopped with a progress report.\n\n")
		}
		return textEvents("Continuing.")
	}()
	return func(yield func(fantasy.Event, error) bool) {
		yieldEvents(events, yield)
	}
}

// longStepEvents streams a reasoning part, a text part and several calls.
func longStepEvents(reasoning, text string, calls []fantasy.ToolCall) []fantasy.Event {
	events := []fantasy.Event{{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "fake-1"}}}
	events = append(events,
		fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		fantasy.Event{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: reasoning},
		fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: reasoning}}},
		fantasy.Event{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}},
		fantasy.Event{Kind: fantasy.EventTextDelta, Index: 1, Delta: text},
		fantasy.Event{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: text}},
	)
	for i, call := range calls {
		idx := i + 2
		c := call
		events = append(events,
			fantasy.Event{Kind: fantasy.EventPartStart, Index: idx, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: c.ID, Name: c.Name}}},
			fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: idx, Delta: string(c.Input)},
			fantasy.Event{Kind: fantasy.EventPartEnd, Index: idx, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &c}},
		)
	}
	return append(events, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls})
}

func (m *longReplayProbeModel) recordedCalls() []*fantasy.Request {
	m.mu.Lock()
	defer m.mu.Unlock()

	calls := make([]*fantasy.Request, len(m.calls))
	for i, call := range m.calls {
		copied := *call
		copied.Messages = cloneFantasyMessages(call.Messages)
		calls[i] = &copied
	}
	return calls
}

// wireMessages renders a request's messages the way the wire sees them:
// without cache hints or provider parts, which differ between a live step
// and one replayed from storage.
func wireMessages(t *testing.T, req *fantasy.Request) []json.RawMessage {
	t.Helper()
	msgs := withoutProviderExtras(req.Messages)
	out := make([]json.RawMessage, len(msgs))
	for i := range msgs {
		data, err := json.Marshal(msgs[i])
		require.NoError(t, err)
		out[i] = data
	}
	return out
}

// withoutProviderExtras drops the provider-owned fields of a transcript so a
// live step and its replayed copy compare equal.
func withoutProviderExtras(messages []fantasy.Message) []fantasy.Message {
	messages = cloneFantasyMessages(messages)
	for i := range messages {
		for j := range messages[i].Parts {
			part := &messages[i].Parts[j]
			part.Cache = nil
			part.Annotations = nil
			part.Provider = nil
			if part.Reasoning != nil {
				part.Reasoning.Signature = nil
				part.Reasoning.Encrypted = nil
				part.Reasoning.ID = ""
				part.Reasoning.Producer = ""
			}
		}
	}
	return messages
}

func TestRun_ReplaysPersistedHistoryWithoutChangingPromptPrefix(t *testing.T) {
	t.Parallel()

	env := testEnv(t)
	model := &replayProbeModel{
		secondEntered: make(chan struct{}),
		releaseSecond: make(chan struct{}),
	}
	small := &finishStreamModel{text: "title"}
	echo := fantasyagent.NewTool("echo", "Echo a message.", func(_ context.Context, in struct {
		Message string `json:"message"`
	},
	) (string, error) {
		return in.Message, nil
	})
	agent := testSessionAgent(env, model, small, "system", echo)

	sess, err := env.sessions.Create(t.Context(), "session")
	require.NoError(t, err)

	firstDone := make(chan error, 1)
	go func() {
		_, runErr := agent.Run(t.Context(), SessionAgentCall{
			SessionID: sess.ID,
			RunID:     "first-run",
			Prompt:    "  first turn\n\n",
		})
		firstDone <- runErr
	}()

	select {
	case <-model.secondEntered:
	case <-t.Context().Done():
		t.Fatal("second autonomous step did not start")
	}

	_, err = agent.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID,
		RunID:     "second-run",
		Prompt:    "second turn",
	})
	require.NoError(t, err)
	close(model.releaseSecond)
	require.NoError(t, <-firstDone)

	calls := model.recordedCalls()
	require.Len(t, calls, 3)

	replayedPrompt := withoutProviderExtras(calls[2].Messages)

	inMemoryWirePrefix := wireMessages(t, calls[1])
	replayedWirePrompt := wireMessages(t, calls[2])
	require.Greater(t, len(replayedWirePrompt), len(inMemoryWirePrefix))
	require.Equal(t, inMemoryWirePrefix, replayedWirePrompt[:len(inMemoryWirePrefix)])
	require.Equal(t, calls[1].Tools, calls[2].Tools)

	var foundFinalAnswer bool
	for _, msg := range replayedPrompt {
		if msg.Role != fantasy.RoleAssistant {
			continue
		}
		for _, part := range msg.Parts {
			if part.Kind == fantasy.PartText && part.Text == "\nFinal answer.\n\n" {
				foundFinalAnswer = true
			}
		}
	}
	require.True(t, foundFinalAnswer)
}

func TestRun_ReplaysLongOpenAIHistoryWithoutChangingWirePrefix(t *testing.T) {
	t.Parallel()

	const toolSteps = 12

	env := testEnv(t)
	model := &longReplayProbeModel{toolSteps: toolSteps}
	small := &finishStreamModel{text: "title"}
	echo := fantasyagent.NewTool("echo", "Echo a message.", func(_ context.Context, in struct {
		Message string `json:"message"`
	},
	) (string, error) {
		return in.Message, nil
	})
	agent := testSessionAgent(env, model, small, "system", echo)

	sess, err := env.sessions.Create(t.Context(), "session")
	require.NoError(t, err)

	_, err = agent.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID,
		RunID:     "long-run",
		Prompt:    "work through the long task",
	})
	require.NoError(t, err)

	_, err = agent.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID,
		RunID:     "continue-run",
		Prompt:    "please continue",
	})
	require.NoError(t, err)

	calls := model.recordedCalls()
	require.Len(t, calls, toolSteps+2)

	inMemoryPrompt := withoutProviderExtras(calls[toolSteps].Messages)
	replayedPrompt := withoutProviderExtras(calls[toolSteps+1].Messages)
	require.Greater(t, len(replayedPrompt), len(inMemoryPrompt))

	inMemoryWirePrefix := wireMessages(t, calls[toolSteps])
	replayedWirePrompt := wireMessages(t, calls[toolSteps+1])
	require.Greater(t, len(replayedWirePrompt), len(inMemoryWirePrefix))
	require.Greater(t, len(inMemoryWirePrefix), toolSteps*2)
	require.Equal(t, inMemoryWirePrefix, replayedWirePrompt[:len(inMemoryWirePrefix)])
	require.Equal(t, calls[toolSteps].Tools, calls[toolSteps+1].Tools)

	var wireBytes int
	for _, msg := range inMemoryWirePrefix {
		wireBytes += len(msg)
	}
	require.Greater(t, wireBytes, 50_000)
}
