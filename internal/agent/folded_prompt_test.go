package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	fantasyagent "charm.land/fantasy/v2/agent"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/stretchr/testify/require"
)

type foldedPromptProbeModel struct {
	mu            sync.Mutex
	calls         []*fantasy.Request
	secondEntered chan struct{}
	releaseSecond chan struct{}
}

func (m *foldedPromptProbeModel) Provider() string { return "fake" }
func (m *foldedPromptProbeModel) Model() string    { return "folded-prompt-probe" }

func (m *foldedPromptProbeModel) Stream(_ context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	m.mu.Lock()
	callNumber := len(m.calls)
	stored := *req
	stored.Messages = cloneFantasyMessages(req.Messages)
	m.calls = append(m.calls, &stored)
	m.mu.Unlock()

	if callNumber == 1 {
		close(m.secondEntered)
		<-m.releaseSecond
	}

	events := textEvents("Finished.")
	if callNumber < 3 {
		events = toolCallEvents(
			fmt.Sprintf("folded-call-%d", callNumber),
			"echo",
			fmt.Sprintf(`{"message":"folded step %d"}`, callNumber),
		)
	}
	return func(yield func(fantasy.Event, error) bool) {
		yieldEvents(events, yield)
	}
}

func (m *foldedPromptProbeModel) recordedCalls() []*fantasy.Request {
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

func TestRun_PreservesFoldedQueuedPromptAcrossAutonomousSteps(t *testing.T) {
	t.Parallel()

	env := testEnv(t)
	model := &foldedPromptProbeModel{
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
			Prompt:    "initial task",
		})
		firstDone <- runErr
	}()

	select {
	case <-model.secondEntered:
	case <-t.Context().Done():
		t.Fatal("second autonomous step did not start")
	}

	const queuedPrompt = "Please pause and report progress."
	_, err = agent.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID,
		Prompt:    queuedPrompt,
	})
	require.NoError(t, err)
	close(model.releaseSecond)
	require.NoError(t, <-firstDone)

	calls := model.recordedCalls()
	require.Len(t, calls, 4)

	foldedWirePrompt := wireMessages(t, calls[2])
	nextWirePrompt := wireMessages(t, calls[3])
	require.Greater(t, len(nextWirePrompt), len(foldedWirePrompt))
	require.Equal(t, foldedWirePrompt, nextWirePrompt[:len(foldedWirePrompt)])

	queuedMessage := foldedWirePrompt[len(foldedWirePrompt)-1]
	var decoded fantasy.Message
	require.NoError(t, json.Unmarshal(queuedMessage, &decoded))
	require.Equal(t, fantasy.RoleUser, decoded.Role)
	require.Len(t, decoded.Parts, 1)
	require.Equal(t, message.MidTurnUserNote+queuedPrompt, decoded.Parts[0].Text)
}

func TestRun_FramesFoldedReport(t *testing.T) {
	t.Parallel()

	env := testEnv(t)
	model := &foldedPromptProbeModel{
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
			Prompt:    "initial task",
		})
		firstDone <- runErr
	}()

	select {
	case <-model.secondEntered:
	case <-t.Context().Done():
		t.Fatal("second autonomous step did not start")
	}

	report := message.SubAgentReport{Label: "betty-review", Output: "two findings"}
	_, err = agent.Run(t.Context(), SessionAgentCall{
		SessionID: sess.ID,
		Prompt:    report.PromptText(),
		Report:    &report,
	})
	require.NoError(t, err)
	close(model.releaseSecond)
	require.NoError(t, <-firstDone)

	calls := model.recordedCalls()
	require.Len(t, calls, 4)

	folded := report
	folded.MidTurn = true
	last := calls[2].Messages[len(calls[2].Messages)-1]
	require.Equal(t, fantasy.RoleUser, last.Role)
	require.Len(t, last.Parts, 1)
	text := last.Parts[0]
	require.Equal(t, fantasy.PartText, text.Kind)
	require.Equal(t, folded.PromptText(), text.Text)
	require.Contains(t, text.Text, "arrived while you were working")

	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	var stored []message.SubAgentReport
	for _, msg := range msgs {
		stored = append(stored, msg.SubAgentReports()...)
	}
	require.Equal(t, []message.SubAgentReport{folded}, stored)
}

func TestMidTurnCall(t *testing.T) {
	t.Parallel()

	report := message.SubAgentReport{Label: "a", Output: "b"}
	got, note := midTurnCall(SessionAgentCall{Report: &report})
	require.Empty(t, note)
	require.True(t, got.Report.MidTurn)
	require.False(t, report.MidTurn, "the queued report is not mutated")

	_, note = midTurnCall(SessionAgentCall{Prompt: "hi"})
	require.Equal(t, message.MidTurnUserNote, note)

	_, note = midTurnCall(SessionAgentCall{Prompt: "continue", HiddenUserMessage: true})
	require.Empty(t, note)
}
