package agent

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	fantasyagent "charm.land/fantasy/v2/agent"
)

// StepResult is one model call and the tool batch it requested. It mirrors
// what fantasy v1's StepResult carried, in v2's event model.
type StepResult struct {
	Response fantasy.Response
	// Messages are the assistant message of the step, followed by a tool
	// message with the results of the calls that ran.
	Messages []fantasy.Message
	// ToolCalls are the calls the model made that were dispatchable.
	ToolCalls []fantasy.ToolCall
	// ToolResults answers ToolCalls, in call order.
	ToolResults []fantasy.ToolResult
	// Halt is set when a tool (or hook) asked to end the turn.
	Halt bool
}

// RunResult is what a completed run reports to its callers.
type RunResult struct {
	Steps      []StepResult
	Response   fantasy.Response
	TotalUsage fantasy.Usage
}

// toolResultEvent is one tool result produced by the batch runner.
type toolResultEvent struct {
	Result fantasy.ToolResult
	Meta   any
	Err    error
}

// streamConfig describes one run of the step loop.
type streamConfig struct {
	// model is the model the run started on; latest re-reads the newest
	// build of it on each attempt, so a credential refresh reaches retries.
	model Model
	// request is the per-step request template: model id, options, extra,
	// headers, sampling settings. Messages and tools are filled per step.
	request *fantasy.Request
	// system and promptPrefix travel in Request.System, promptPrefix first.
	system       string
	promptPrefix string
	// messages are the fixed initial transcript (history plus the new user
	// prompt); response messages are appended per step.
	messages []fantasy.Message
	tools    []fantasyagent.Tool
	// repair fixes a call with invalid input or an unknown tool name. It
	// sees the step's tool list as its last argument.
	repair func(ctx context.Context, call fantasy.ToolCall, err error, tools []fantasyagent.Tool) (fantasy.ToolCall, bool)
	// onAuthRefresh is called once after a failed auth attempt; a nil return
	// retries the whole step with a fresh retry budget.
	onAuthRefresh func(context.Context, *fantasy.Error) error
	// onRetry is told about each retry before it waits.
	onRetry func(err *fantasy.Error, delay time.Duration)

	// prepareStep builds the messages for one step. It may create the
	// assistant message and enrich the context with per-turn values.
	prepareStep func(ctx context.Context, msgs []fantasy.Message) (context.Context, []fantasy.Message, error)
	// onStepFinish runs after a step committed and its tools answered.
	onStepFinish func(step StepResult) error
	// stopWhen are the conditions that end the loop after a step.
	stopWhen []func(steps []StepResult) bool

	onReasoningDelta func(text string) error
	onReasoningEnd   func(reasoning fantasy.Reasoning) error
	onTextDelta      func(text string) error
	onToolInputStart func(id, name string) error
	onToolCall       func(call fantasy.ToolCall) error
	onToolResult     func(res toolResultEvent) error
}

// requestTemplate builds the request settings shared by every step.
func (c *streamConfig) requestTemplate() fantasy.Request {
	req := c.request.Clone()
	if req == nil {
		req = &fantasy.Request{}
	}
	if c.promptPrefix != "" {
		req.System = append(req.System, fantasy.TextPart(c.promptPrefix))
	}
	if c.system != "" {
		req.System = append(req.System, fantasy.TextPart(c.system))
	}
	return *req
}

// runStream drives the step loop until the model stops calling tools, a stop
// condition fires, a tool halts the turn, or an error ends it.
func runStream(ctx context.Context, c *streamConfig) (*RunResult, error) {
	var (
		steps   []StepResult
		history []fantasy.Message
	)
	for {
		msgs := append(slices.Clone(c.messages), history...)
		stepCtx := ctx
		if c.prepareStep != nil {
			var err error
			stepCtx, msgs, err = c.prepareStep(ctx, msgs)
			if err != nil {
				return nil, err
			}
		}

		step, err := retryStep(stepCtx, c, msgs)
		if err != nil {
			return nil, err
		}
		steps = append(steps, step)
		history = append(history, step.Messages...)

		if c.onStepFinish != nil {
			if err := c.onStepFinish(step); err != nil {
				return nil, err
			}
		}

		if step.Halt || len(step.ToolCalls) == 0 || stopCondMet(c.stopWhen, steps) {
			break
		}
	}
	total := fantasy.Usage{}
	for _, s := range steps {
		total = total.Add(s.Response.Usage)
	}
	return &RunResult{
		Steps:      steps,
		Response:   finalResponse(steps),
		TotalUsage: total,
	}, nil
}

// finalResponse picks the most recent step with non-blank text, else the last
// step's response.
func finalResponse(steps []StepResult) fantasy.Response {
	for i := len(steps) - 1; i >= 0; i-- {
		if strings.TrimSpace(steps[i].Response.Message.Text()) != "" {
			return steps[i].Response
		}
	}
	if len(steps) > 0 {
		return steps[len(steps)-1].Response
	}
	return fantasy.Response{}
}

func stopCondMet(conds []func([]StepResult) bool, steps []StepResult) bool {
	for _, cond := range conds {
		if cond(steps) {
			return true
		}
	}
	return false
}

// defaultRetryAttempts matches v1's DefaultRetryOptions.MaxRetries.
const (
	defaultRetryAttempts = 3
	defaultRetryInitial  = 5 * time.Second
)

// authRefresh remembers the one credential refresh a step may try, so a
// refreshed retry gets a fresh retry budget without refreshing twice.
type authRefresh struct {
	tried bool
	ok    bool
}

func retryPolicy(c *streamConfig, auth *authRefresh) fantasy.RetryPolicy {
	return fantasy.RetryPolicy{
		Attempts: defaultRetryAttempts + 1,
		Delay:    defaultRetryInitial,
		OnRetry: func(ctx context.Context, r fantasy.Retry) *fantasy.Request {
			return c.retryRequest(ctx, r, auth)
		},
	}
}

// retryRequest decides each retry: it refreshes a rejected credential once,
// retries failures fantasy considers retryable, and otherwise stops.
func (c *streamConfig) retryRequest(ctx context.Context, r fantasy.Retry, auth *authRefresh) *fantasy.Request {
	fe, hasErr := errors.AsType[*fantasy.Error](r.Err)
	if hasErr && fe.Kind == fantasy.ErrAuth && c.onAuthRefresh != nil {
		if auth.tried {
			return nil
		}
		auth.tried = true
		if c.onAuthRefresh(ctx, fe) == nil {
			auth.ok = true
		}
		return nil // retryStep restarts with a fresh retry budget
	}
	if !retryable(r.Err) {
		return nil
	}
	delay := r.Delay
	if delay <= 0 {
		delay = defaultRetryInitial << (r.Attempt - 1)
	}
	if c.onRetry != nil {
		c.onRetry(fe, delay)
	}
	if r.Delay <= 0 && !waitRetry(ctx, delay) {
		return nil
	}
	return r.Request
}

// retryable reports whether err is worth another attempt.
func retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, fantasy.ErrNoFinish) {
		return true
	}
	var r interface{ IsRetryable() bool }
	if errors.As(err, &r) {
		return r.IsRetryable()
	}
	fe, ok := errors.AsType[*fantasy.Error](err)
	return ok && fe.Retryable()
}

func waitRetry(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// retryStep runs one step with retries, one credential refresh, and refusal
// retries.
func retryStep(ctx context.Context, c *streamConfig, msgs []fantasy.Message) (StepResult, error) {
	var auth authRefresh
	resolve := func(context.Context) (fantasy.Model, error) {
		m := c.model.latest()
		if m == nil {
			return nil, errors.New("no model configured")
		}
		return m, nil
	}
	wrap := fantasy.WithRetry(retryPolicy(c, &auth))
	for {
		step, err := streamStep(ctx, wrap(fantasy.DynamicModel(resolve)), c, msgs)
		if err == nil {
			return step, nil
		}
		var refused *refusedError
		if errors.As(err, &refused) && refused.IsRetryable() {
			if c.onRetry != nil {
				c.onRetry(nil, defaultRetryInitial)
			}
			if !waitRetry(ctx, defaultRetryInitial) {
				return StepResult{}, ctx.Err()
			}
			continue
		}
		if auth.ok {
			auth.ok = false
			continue
		}
		fe, ok := errors.AsType[*fantasy.Error](err)
		if !ok || fe.Kind != fantasy.ErrAuth || auth.tried || c.onAuthRefresh == nil || ctx.Err() != nil {
			return step, err
		}
		auth.tried = true
		if c.onAuthRefresh(ctx, fe) != nil {
			return step, err
		}
	}
}

// streamStep makes one model call and runs its tool batch.
func streamStep(ctx context.Context, model fantasy.Model, c *streamConfig, msgs []fantasy.Message) (StepResult, error) {
	ag := &fantasyagent.Agent{
		Model:       model,
		Request:     c.requestTemplate(),
		Tools:       c.tools,
		MaxParallel: 5,
	}
	if c.repair != nil {
		repair, tools := c.repair, c.tools
		ag.Repair = func(ctx context.Context, call fantasy.ToolCall, err error) (fantasy.ToolCall, bool) {
			return repair(ctx, call, err, tools)
		}
	}

	var cbErr error
	yield := func(ev fantasyagent.Event) bool {
		if cbErr != nil {
			return false
		}
		var err error
		switch e := ev.(type) {
		case fantasyagent.TextDelta:
			if c.onTextDelta != nil {
				err = c.onTextDelta(e.Text)
			}
		case fantasyagent.ReasoningDelta:
			if c.onReasoningDelta != nil {
				err = c.onReasoningDelta(e.Text)
			}
		case fantasyagent.ToolInputStart:
			if c.onToolInputStart != nil {
				err = c.onToolInputStart(e.CallID, e.Name)
			}
		}
		if err != nil {
			cbErr = err
			return false
		}
		return true
	}

	state := &fantasyagent.State{Messages: slices.Clone(msgs)}
	done, err := ag.Step(ctx, state, yield)
	if cbErr != nil {
		return StepResult{}, cbErr
	}
	if done.Response != nil && c.onReasoningEnd != nil {
		for _, part := range done.Response.Message.Parts {
			if part.Kind == fantasy.PartReasoning && part.Reasoning != nil {
				if err := c.onReasoningEnd(*part.Reasoning); err != nil {
					return StepResult{}, err
				}
			}
		}
	}
	if err != nil {
		return StepResult{}, err
	}
	// Step commits a deep copy of the assistant message; keep the run's
	// history independent of every later callback's edits.
	step := StepResult{
		Response: *done.Response,
		Messages: []fantasy.Message{state.Messages[len(msgs)]},
	}
	calls := done.Calls
	if len(calls) > 0 {
		// Record each call on the assistant message before running any tool,
		// preserving the order the model called them.
		if c.onToolCall != nil {
			for _, call := range calls {
				if err := c.onToolCall(call); err != nil {
					return StepResult{}, err
				}
			}
		}
		step.ToolCalls = calls

		batch := ag.RunTools(ctx, calls, func(ev fantasyagent.Event) bool {
			if cbErr != nil {
				return false
			}
			done, ok := ev.(fantasyagent.ToolDone)
			if !ok || c.onToolResult == nil {
				return true
			}
			if err := c.onToolResult(toolResultEvent{Result: done.Result, Meta: done.Meta, Err: done.Err}); err != nil {
				cbErr = err
				return false
			}
			return true
		})
		if cbErr != nil {
			return StepResult{}, cbErr
		}
		if batch.Err != nil {
			return StepResult{}, batch.Err
		}
		step.ToolResults = batch.Results
		step.Halt = batch.Halt
		if len(batch.Results) > 0 {
			parts := make([]fantasy.Part, len(batch.Results))
			for i := range batch.Results {
				parts[i] = fantasy.ToolResultPart(batch.Results[i])
			}
			step.Messages = append(step.Messages, fantasy.Message{Role: fantasy.RoleTool, Parts: parts})
		}
	}

	if err := ctx.Err(); err != nil {
		return StepResult{}, err
	}
	return step, nil
}

// logRetryWarning logs a retry with the readable parts of the error.
func logRetryWarning(err *fantasy.Error, delay time.Duration) {
	fields := []any{"retry_delay", delay.String()}
	if err != nil {
		fields = append(fields, "kind", err.Kind.String(), "status_code", err.Status)
		if err.Message != "" {
			fields = append(fields, "message", err.Message)
		}
	}
	slog.Warn("Provider request failed, retrying", fields...)
}
