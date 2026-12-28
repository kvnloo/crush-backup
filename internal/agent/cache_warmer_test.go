package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	fantasyagent "charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/fantasytest"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/csync"
	"github.com/stretchr/testify/require"
)

// sleepTool runs for its delay, mirroring a long-running tool.
type sleepTool struct{ delay time.Duration }

func (t *sleepTool) run(ctx context.Context, _ fantasy.ToolCall) (fantasyagent.Result, error) {
	select {
	case <-ctx.Done():
		return fantasyagent.Result{}, ctx.Err()
	case <-time.After(t.delay):
		return fantasyagent.Text("ok"), nil
	}
}

func cacheWarmTestTool(delay time.Duration, warmer *cacheWarmer) fantasyagent.Tool {
	return wrapToolsWithCacheWarmer(
		[]fantasyagent.Tool{{Name: "sleep", Run: (&sleepTool{delay: delay}).run}},
		warmer,
	)[0]
}

func TestCacheWarmingToolWarmsLongRunningTool(t *testing.T) {
	model := textModel("ok")
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		warmEvery: 10 * time.Millisecond,
	}
	tool := cacheWarmTestTool(35*time.Millisecond, warmer)

	_, err := tool.Run(t.Context(), fantasy.ToolCall{Name: "sleep"})

	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return len(model.Requests()) > 0
	}, time.Second, time.Millisecond)
}

func TestCacheWarmingToolSkipsShortRunningTool(t *testing.T) {
	model := textModel("ok")
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		warmEvery: 50 * time.Millisecond,
	}
	tool := cacheWarmTestTool(time.Millisecond, warmer)

	_, err := tool.Run(t.Context(), fantasy.ToolCall{Name: "sleep"})

	require.NoError(t, err)
	time.Sleep(75 * time.Millisecond)
	require.Empty(t, model.Requests())
}

func TestNewCacheWarmerWarmsEveryProvider(t *testing.T) {
	model := Model{Model: textModel("ok")}
	messages := []fantasy.Message{fantasy.User("hello")}

	for _, provider := range []string{"anthropic", "bedrock", "bedrock-europe", "vercel", "openai", "gemini", "openrouter"} {
		model.ModelCfg.Provider = provider
		require.NotNil(t, newCacheWarmer(model, "", "", messages, nil, ProviderOptions{}, nil, time.Minute), provider)
	}
	require.Nil(t, newCacheWarmer(model, "", "", nil, nil, ProviderOptions{}, nil, time.Minute))
	require.Nil(t, newCacheWarmer(model, "", "", messages, nil, ProviderOptions{}, nil, 0), "off by default")
}

func thinkingOpts(budget int) ProviderOptions {
	return ProviderOptions{Reasoning: &fantasy.ReasoningConfig{Budget: budget}}
}

func TestNewCacheWarmerThinkingBelowThresholdSkips(t *testing.T) {
	model := Model{
		Model:    textModel("ok"),
		ModelCfg: config.SelectedModel{Provider: "bedrock", Think: true},
	}
	messages := []fantasy.Message{fantasy.User("hello")}

	require.Nil(t, newCacheWarmer(model, "", "", messages, nil, thinkingOpts(2000), nil, time.Minute))
}

func TestNewCacheWarmerThinkingAboveThresholdWarmsWithSameBudget(t *testing.T) {
	inner := textModel("ok")
	model := Model{
		Model:    inner,
		ModelCfg: config.SelectedModel{Provider: "anthropic", Think: true},
	}
	const budget = 2000
	// ~4 chars/token: comfortably above 5x(budget+1) tokens.
	big := strings.Repeat("x", int(cacheWarmThinkingBreakEven*(budget+1)*cacheWarmCharsPerToken)+1000)
	messages := []fantasy.Message{fantasy.User(big)}
	opts := thinkingOpts(budget)

	warmer := newCacheWarmer(model, "", "", messages, nil, opts, nil, time.Minute)
	require.NotNil(t, warmer)
	require.True(t, warmer.warm(t.Context()))

	reqs := inner.Requests()
	require.Len(t, reqs, 1)
	req := &reqs[0]
	require.Nil(t, req.Temperature)
	require.Equal(t, budget+1, req.MaxTokens)
	require.NotNil(t, req.Reasoning)
	require.Equal(t, budget, req.Reasoning.Budget)
	require.Len(t, req.Messages, 1)
}

func TestNewCacheWarmerAdaptiveUsesMinimalTokens(t *testing.T) {
	inner := textModel("ok")
	model := Model{
		Model:    inner,
		ModelCfg: config.SelectedModel{Provider: "bedrock-europe"},
	}
	opts := ProviderOptions{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}}

	warmer := newCacheWarmer(model, "", "", []fantasy.Message{fantasy.User("hello")}, nil, opts, nil, time.Minute)
	require.NotNil(t, warmer)
	require.True(t, warmer.warm(t.Context()))

	reqs := inner.Requests()
	require.Len(t, reqs, 1)
	req := &reqs[0]
	require.Equal(t, int(cacheWarmMaxOutputTokens), req.MaxTokens)
	require.Equal(t, opts.Reasoning, req.Reasoning)
}

func TestCacheWarmerCapsWarmsPerRun(t *testing.T) {
	model := textModel("ok")
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		warmEvery: 5 * time.Millisecond,
		maxPerRun: 2,
	}
	tool := cacheWarmTestTool(100*time.Millisecond, warmer)

	_, err := tool.Run(t.Context(), fantasy.ToolCall{Name: "sleep"})

	require.NoError(t, err)
	require.Len(t, model.Requests(), 2)
}

func TestCacheWarmerOmitsTemperature(t *testing.T) {
	model := textModel("ok")
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		warmEvery: time.Millisecond,
	}

	warmer.warm(t.Context())

	reqs := model.Requests()
	require.Len(t, reqs, 1)
	require.Nil(t, reqs[0].Temperature)
	require.Equal(t, int(cacheWarmMaxOutputTokens), reqs[0].MaxTokens)
}

// A warm only helps when the prefix it sends is the one the step sent, down
// to the cache breakpoints, so this compares the two on the wire.
func TestCacheWarmerSendsSamePrefixAsStep(t *testing.T) {
	t.Setenv("CRUSH_DISABLE_ANTHROPIC_CACHE", "")
	env := testEnv(t)
	warmed := make(chan struct{})
	model := &fantasytest.Fake{Reply: func(_ context.Context, n int, _ *fantasy.Request) fantasytest.Turn {
		switch n {
		case 0:
			return toolCallTurn("wait", "{}")
		case 1:
			close(warmed)
		}
		return textTurn("done")
	}}
	wait := fantasyagent.NewTool("wait", "Waits for the warm request.", func(ctx context.Context, _ struct{}) (string, error) {
		select {
		case <-warmed:
			return "ok", nil
		case <-time.After(10 * time.Second):
			return "", errors.New("no warm request was sent")
		}
	})
	sa := testSessionAgent(env, model, textModel("title"), "the system prompt", textTool("first", "a"), wait).(*sessionAgent)
	sa.cfg = config.NewTestStore(&config.Config{
		Options:   &config.Options{CacheWarming: true, CacheWarmingInterval: ptr(1)},
		Providers: csync.NewMap[string, config.ProviderConfig](),
	})
	sess, err := env.sessions.Create(t.Context(), "s")
	require.NoError(t, err)
	large := sa.Model()
	large.SystemPromptPrefix = "the prefix"
	_, err = sa.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "go", Model: large})
	require.NoError(t, err)

	reqs := model.Requests()
	require.Len(t, reqs, 3, "step, warm, step")
	step, err := messages.NewRequest(&reqs[0], nil)
	require.NoError(t, err)
	warm, err := messages.NewRequest(&reqs[1], nil)
	require.NoError(t, err)
	require.Equal(t, step.System, warm.System)
	require.Equal(t, step.Tools, warm.Tools)
	require.Equal(t, step.Messages, warm.Messages)

	require.Len(t, step.System, 2)
	require.Nil(t, step.System[0].CacheControl)
	require.NotNil(t, step.System[1].CacheControl, "the system prompt ends a cached prefix")
	require.Len(t, step.Tools, 2)
	require.Nil(t, step.Tools[0].CacheControl)
	require.NotNil(t, step.Tools[1].CacheControl)
}

func TestCacheHintsCanBeTurnedOff(t *testing.T) {
	t.Setenv("CRUSH_DISABLE_ANTHROPIC_CACHE", "1")
	env := testEnv(t)
	model := textModel("done")
	sa := testSessionAgent(env, model, textModel("title"), "the system prompt")
	sess, err := env.sessions.Create(t.Context(), "s")
	require.NoError(t, err)
	_, err = sa.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "go"})
	require.NoError(t, err)
	require.Len(t, model.Requests()[0].System, 1)
	require.Nil(t, model.Requests()[0].System[0].Cache)
}

// The system prompt is part of the cached prefix, and often most of it.
func TestNewCacheWarmerCountsSystemPrompt(t *testing.T) {
	t.Parallel()
	const budget = 2000
	system := strings.Repeat("x", cacheWarmThinkingBreakEven*(budget+1)*cacheWarmCharsPerToken)
	hello := []fantasy.Message{fantasy.User("hello")}
	require.NotNil(t, newCacheWarmer(Model{Model: textModel("ok")}, system, "", hello, nil, thinkingOpts(budget), nil, time.Minute))
}

func TestCacheWarmerSendsSessionHeaders(t *testing.T) {
	inner := textModel("ok")
	headers := sessionHeaders("session-1", "")
	warmer := newCacheWarmer(Model{Model: inner}, "", "", []fantasy.Message{fantasy.User("hello")}, nil, ProviderOptions{}, headers, time.Minute)
	require.NotNil(t, warmer)
	require.True(t, warmer.warm(t.Context()))

	reqs := inner.Requests()
	require.Len(t, reqs, 1)
	for k, v := range headers {
		require.Equal(t, v, reqs[0].Header.Get(k), "header %s", k)
	}
}
