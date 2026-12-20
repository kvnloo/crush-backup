package agent

import (
	"context"
	"iter"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	fantasyagent "charm.land/fantasy/v2/agent"
	"github.com/charmbracelet/crush/internal/config"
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
	model := &fakeCacheWarmModel{}
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		warmEvery: 10 * time.Millisecond,
	}
	tool := cacheWarmTestTool(35*time.Millisecond, warmer)

	_, err := tool.Run(t.Context(), fantasy.ToolCall{Name: "sleep"})

	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return model.calls.Load() > 0
	}, time.Second, time.Millisecond)
}

func TestCacheWarmingToolSkipsShortRunningTool(t *testing.T) {
	model := &fakeCacheWarmModel{}
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		warmEvery: 50 * time.Millisecond,
	}
	tool := cacheWarmTestTool(time.Millisecond, warmer)

	_, err := tool.Run(t.Context(), fantasy.ToolCall{Name: "sleep"})

	require.NoError(t, err)
	time.Sleep(75 * time.Millisecond)
	require.Zero(t, model.calls.Load())
}

func TestNewCacheWarmerWarmsEveryProvider(t *testing.T) {
	model := Model{Model: &fakeCacheWarmModel{}}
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
		Model:    &fakeCacheWarmModel{},
		ModelCfg: config.SelectedModel{Provider: "bedrock", Think: true},
	}
	messages := []fantasy.Message{fantasy.User("hello")}

	require.Nil(t, newCacheWarmer(model, "", "", messages, nil, thinkingOpts(2000), nil, time.Minute))
}

func TestNewCacheWarmerThinkingAboveThresholdWarmsWithSameBudget(t *testing.T) {
	fake := &fakeCacheWarmModel{}
	model := Model{
		Model:    fake,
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

	req := fake.lastCall.Load()
	require.NotNil(t, req)
	require.Nil(t, req.Temperature)
	require.Equal(t, budget+1, req.MaxTokens)
	require.NotNil(t, req.Reasoning)
	require.Equal(t, budget, req.Reasoning.Budget)
	require.Len(t, req.Messages, 1)
}

func TestNewCacheWarmerAdaptiveUsesMinimalTokens(t *testing.T) {
	fake := &fakeCacheWarmModel{}
	model := Model{
		Model:    fake,
		ModelCfg: config.SelectedModel{Provider: "bedrock-europe"},
	}
	opts := ProviderOptions{Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}}

	warmer := newCacheWarmer(model, "", "", []fantasy.Message{fantasy.User("hello")}, nil, opts, nil, time.Minute)
	require.NotNil(t, warmer)
	require.True(t, warmer.warm(t.Context()))

	req := fake.lastCall.Load()
	require.NotNil(t, req)
	require.Equal(t, int(cacheWarmMaxOutputTokens), req.MaxTokens)
	require.Equal(t, opts.Reasoning, req.Reasoning)
}

func TestCacheWarmerCapsWarmsPerRun(t *testing.T) {
	model := &fakeCacheWarmModel{}
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		warmEvery: 5 * time.Millisecond,
		maxPerRun: 2,
	}
	tool := cacheWarmTestTool(100*time.Millisecond, warmer)

	_, err := tool.Run(t.Context(), fantasy.ToolCall{Name: "sleep"})

	require.NoError(t, err)
	require.Equal(t, int64(2), model.calls.Load())
}

func TestCacheWarmerOmitsTemperature(t *testing.T) {
	model := &fakeCacheWarmModel{}
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		warmEvery: time.Millisecond,
	}

	warmer.warm(t.Context())

	req := model.lastCall.Load()
	require.NotNil(t, req)
	require.Nil(t, req.Temperature)
	require.Equal(t, int(cacheWarmMaxOutputTokens), req.MaxTokens)
}

func TestCacheWarmerSendsSameToolsAsStep(t *testing.T) {
	model := &fakeCacheWarmModel{}
	spec := fantasyagent.Tool{Name: "sleep", Run: (&sleepTool{}).run}.Spec()
	warmer := &cacheWarmer{
		model:     model,
		messages:  []fantasy.Message{fantasy.User("hello")},
		tools:     []fantasy.ToolSpec{spec},
		warmEvery: time.Millisecond,
	}

	warmer.warm(t.Context())

	req := model.lastCall.Load()
	require.NotNil(t, req)
	require.Len(t, req.Tools, 1)
	require.Equal(t, "sleep", req.Tools[0].Name)
}

func TestCacheWarmerSendsSessionHeaders(t *testing.T) {
	fake := &fakeCacheWarmModel{}
	headers := sessionHeaders("session-1", "")
	warmer := newCacheWarmer(Model{Model: fake}, "", "", []fantasy.Message{fantasy.User("hello")}, nil, ProviderOptions{}, headers, time.Minute)
	require.NotNil(t, warmer)
	require.True(t, warmer.warm(t.Context()))

	req := fake.lastCall.Load()
	require.NotNil(t, req)
	for k, v := range headers {
		require.Equal(t, v, req.Header.Get(k), "header %s", k)
	}
}

type fakeCacheWarmModel struct {
	calls    atomic.Int64
	lastCall atomic.Pointer[fantasy.Request]
}

func (m *fakeCacheWarmModel) Stream(_ context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	m.calls.Add(1)
	m.lastCall.Store(req)
	events := textEvents("ok")
	return func(yield func(fantasy.Event, error) bool) {
		yieldEvents(events, yield)
	}
}
