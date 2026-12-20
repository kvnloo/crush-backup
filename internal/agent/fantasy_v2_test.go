package agent

import (
	"context"
	"iter"
	"strings"

	"charm.land/fantasy/v2"
	fantasyagent "charm.land/fantasy/v2/agent"
)

// Test doubles built on fantasy v2's Model interface. These replace the v1
// LanguageModel stubs the package's tests used before the v2 migration.

// textEvents is a contract-following event stream for one text reply.
func textEvents(text string) []fantasy.Event {
	return []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "fake-1"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: text},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: text}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
}

// finishEvents is a stream with one text part that ends with reason.
func finishEvents(text string, reason fantasy.FinishReason) []fantasy.Event {
	evs := textEvents(text)
	evs[len(evs)-1] = fantasy.Event{Kind: fantasy.EventFinish, Finish: reason}
	return evs
}

// toolCallEvents is a stream whose reply is one tool call.
func toolCallEvents(id, name, input string) []fantasy.Event {
	call := fantasy.ToolCall{ID: id, Name: name, Input: []byte(input)}
	return []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "fake-1"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: name}}},
		{Kind: fantasy.EventToolInputDelta, Index: 0, Delta: input},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &call}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
}

// yieldEvents plays events into yield, honoring an early stop.
func yieldEvents(events []fantasy.Event, yield func(fantasy.Event, error) bool) {
	for _, ev := range events {
		if !yield(ev, nil) {
			return
		}
	}
}

// fakeModel records the context each Stream was called with and streams
// whatever its stream field yields; without one the stream is empty.
type fakeModel struct {
	streamCtx context.Context
	stream    func(yield func(fantasy.Event, error) bool)
}

func (f *fakeModel) Stream(ctx context.Context, _ *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	f.streamCtx = ctx
	return func(yield func(fantasy.Event, error) bool) {
		if f.stream == nil {
			return
		}
		f.stream(yield)
	}
}

// finishStreamModel streams a single text part followed by a normal
// FinishStop finish: enough to drive sessionAgent.Run through a clean turn.
type finishStreamModel struct {
	text string
}

func (m *finishStreamModel) Stream(context.Context, *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		yieldEvents(textEvents(m.text), yield)
	}
}

// fastModel answers with a short title-sized text reply. Tests use it as the
// small model so title generation does not race the model under test.
type fastModel struct{}

func (fastModel) Stream(context.Context, *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		yieldEvents(textEvents("title"), yield)
	}
}

// fakeTool is a v2 tool that records the context it ran with and returns a
// fixed result or error. It is wrapped in fantasyagent.Tool where the code under test
// takes Crush tools.
type fakeTool struct {
	name   string
	called bool
	gotCtx context.Context
	res    fantasyagent.Result
	err    error
}

func (f *fakeTool) run(ctx context.Context, _ fantasy.ToolCall) (fantasyagent.Result, error) {
	f.called = true
	f.gotCtx = ctx
	return f.res, f.err
}

// fakeAgentTool wraps a fakeTool in a fantasyagent.Tool with the given name.
func fakeAgentTool(f *fakeTool) fantasyagent.Tool {
	return fantasyagent.Tool{Name: f.name, Run: f.run}
}

// textTool builds a fantasyagent.Tool returning text.
func textTool(name, text string) fantasyagent.Tool {
	return fantasyagent.Tool{
		Name: name,
		Run: func(context.Context, fantasy.ToolCall) (fantasyagent.Result, error) {
			return fantasyagent.Text(text), nil
		},
	}
}

// toolResultText joins the text parts of a tool result.
func toolResultText(result fantasy.ToolResult) string {
	var b strings.Builder
	for _, p := range result.Parts {
		if p.Kind == fantasy.PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}
