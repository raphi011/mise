package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/store"
)

// run answers one message. s.mu guards turn, stopped and the publishing
// state: pages read them while the run goes on.
type run struct {
	s      *Service
	sc     store.Scoped
	key    runKey
	cancel context.CancelFunc
	// done is closed when the run is over and its turn stored.
	done chan struct{}

	turn    Turn
	stopped bool
	// gap is set until the first text of a model call after another.
	gap bool
	// published is when the last event went out; due is set while one is
	// scheduled.
	published time.Time
	due       bool
}

// work runs to the end and records the outcome.
func (r *run) work(ctx context.Context, m ai.Model, prev []Turn, content string) {
	s := r.s
	defer func() {
		s.unregister(r)
		s.publish(r.key.user)
	}()
	err := r.guarded(ctx, m, prev, content)

	s.mu.Lock()
	final := r.turn.clone()
	stopped := r.stopped
	s.mu.Unlock()
	switch {
	case err == nil:
		final.Status = StatusDone
	case stopped:
		final.Status = StatusCanceled
	default:
		final.Status = StatusFailed
		final.ErrorCode, final.ErrorDetail = ai.ErrorCodeOf(err)
		if final.ErrorCode == ai.CodeInterrupted && !errors.Is(err, context.Canceled) && !errors.Is(err, errGone) {
			s.log.ErrorContext(ctx, "assistant run failed", slog.String("turn", final.ID.String()), slog.Any("err", err))
		}
	}
	for i := range final.Steps {
		if final.Steps[i].State == ai.StepRunning {
			final.Steps[i].State = ai.StepFailed
		}
	}
	// The outcome is written even when ctx has ended.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := s.save(wctx, r.sc, r.key.user, final); err != nil {
		s.log.ErrorContext(wctx, "save assistant turn", slog.String("turn", final.ID.String()), slog.Any("err", err))
	}
	s.log.InfoContext(wctx, "assistant turn", slog.String("household", r.key.household.String()), slog.String("status", string(final.Status)),
		slog.String("error_code", string(final.ErrorCode)), slog.Int("steps", len(final.Steps)), slog.Int("actions", len(final.Actions)),
		slog.Int("input_tokens", final.InputTokens), slog.Int("output_tokens", final.OutputTokens))
}

// guarded is loop with a panic turned into an error: it would otherwise
// end the whole server, since no HTTP handler is around it.
func (r *run) guarded(ctx context.Context, m ai.Model, prev []Turn, content string) (err error) {
	defer func() {
		if v := recover(); v != nil {
			r.s.log.ErrorContext(ctx, "assistant run panicked", slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
			err = errors.New("assistant: the run panicked")
		}
	}()
	return r.loop(ctx, m, prev, content)
}

// loop lets the model answer with the tools until it is done. It returns
// ai.ErrRefused on a refusal and ai.ErrLimit when it runs out of calls or
// tokens; the reply so far stays.
func (r *run) loop(ctx context.Context, m ai.Model, prev []Turn, content string) error {
	s := r.s
	box, err := s.cfg.Open(ctx)
	if err != nil {
		return err
	}
	defer box.Close()
	var preamble string
	if s.cfg.Preamble != nil {
		if preamble, err = s.cfg.Preamble(ctx); err != nil {
			return err
		}
	}
	prompt, _, err := s.Prompt(ctx, r.sc)
	if err != nil {
		return err
	}
	system := prompt + "\n\n" + FixedPrompt
	// An answer without them could suggest what the member must not eat.
	instructions, err := s.Instructions(ctx, r.sc, r.key.user)
	if err != nil {
		return err
	}
	var tools []ai.Tool
	for _, t := range box.Tools() {
		tools = append(tools, t.Tool)
	}
	cur, _ := s.Running(r.key.user, r.key.household)
	images, err := s.images(ctx, r.sc, r.key.user, shown(prev, cur))
	if err != nil {
		return err
	}
	msgs := conversation(prev, cur, instructions, preamble, content, images)
	asked := len(msgs)
	userTexts := []string{cur.Text}
	for _, t := range replayed(prev) {
		userTexts = append(userTexts, t.Text)
	}

	// used is what the calls so far have sent and next what the coming one
	// will, both in tokens. Servers count for themselves; what they have
	// not seen yet, or do not count, is estimated.
	calls, used := 0, 0
	next := estimate(system) + estimateJSON(tools) + estimate(texts(msgs)...) + len(images)*attachmentTokens
	for range maxModelCalls {
		if err := s.alive(ctx); err != nil {
			return err
		}
		if used+next > maxInputTokens {
			return ai.ErrLimit
		}
		streamed := false
		r.paragraph()
		req := ai.Request{System: system, Messages: msgs, Tools: tools, MaxTokens: maxOutputTokens, Cache: true,
			OnText: func(delta string) {
				streamed = true
				r.text(delta)
			}}
		res, err := m.Chat(ctx, req)
		if len(images) > 0 && ai.NoImages(err) {
			if len(cur.Attachments) > 0 {
				return fmt.Errorf("%w: %w", ai.ErrNoImages, err)
			}
			// The model was changed since those photos were sent. The new
			// message can do without them.
			next -= len(images) * attachmentTokens
			images = nil
			msgs = append(conversation(prev, cur, instructions, preamble, content, nil), msgs[asked:]...)
			req.Messages = msgs
			res, err = m.Chat(ctx, req)
		}
		if err != nil {
			return err
		}
		if !streamed {
			r.text(res.Message.Text)
		}
		if res.Usage.InputTokens > 0 {
			next = res.Usage.InputTokens
		}
		used += next
		if res.Usage.OutputTokens > 0 {
			next += res.Usage.OutputTokens
		} else {
			next += estimate(res.Message.Text) + estimateJSON(res.Message.ToolCalls)
		}
		r.update(func(t *Turn) {
			t.InputTokens += res.Usage.InputTokens
			t.OutputTokens += res.Usage.OutputTokens
		})
		switch res.Stop {
		case ai.StopRefusal:
			return ai.ErrRefused
		case ai.StopMaxTokens:
			// A tool call may be cut off, so none is run.
			return ai.ErrLimit
		case ai.StopEnd:
			return nil
		}
		msgs = append(msgs, res.Message)
		results := make([]ai.ToolResult, 0, len(res.Message.ToolCalls))
		room := maxRoundResults
		for _, c := range res.Message.ToolCalls {
			if calls++; calls > maxToolCalls {
				return ai.ErrLimit
			}
			out, err := r.call(ctx, box, c, userTexts)
			if err != nil {
				return err
			}
			out.CallID = c.ID
			out.Content = truncateNote(out.Content, min(maxToolResult, room))
			room = max(room-len(out.Content), minToolResult)
			next += estimate(out.Content)
			results = append(results, out)
		}
		msgs = append(msgs, ai.Message{Role: ai.RoleUser, ToolResults: results})
	}
	return ai.ErrLimit
}

// estimate is about how many tokens texts are.
func estimate(texts ...string) int {
	n := 0
	for _, t := range texts {
		n += len(t)
	}
	return n / 4
}

func estimateJSON(v any) int {
	b, _ := json.Marshal(v) // an estimate can do without what does not encode
	return estimate(string(b))
}

func texts(msgs []ai.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Text
	}
	return out
}

const awaitsConfirmation = "Not done: this waits for the member, who sees it with a Confirm button below your answer. Do not call it again."

// call runs one tool call, or keeps it for the member to confirm.
func (r *run) call(ctx context.Context, box Toolbox, c ai.ToolCall, userTexts []string) (ai.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return ai.ToolResult{}, err
	}
	in := c.Input
	if len(in) == 0 {
		in = json.RawMessage("{}")
	}
	tools := box.Tools()
	i := slices.IndexFunc(tools, func(t ToolDef) bool { return t.Name == c.Name })
	known := i >= 0
	if !known || !json.Valid(in) {
		problem := "Unknown tool."
		if known {
			problem = "The input is not valid JSON."
		}
		r.finish(ctx, r.start(Step{Tool: truncate(c.Name, maxLabel)}), ai.StepFailed, ToolOutput{})
		return ai.ToolResult{Content: problem, IsError: true}, nil
	}
	if !tools[i].ReadOnly {
		// A model call takes long enough for the member to be removed.
		if err := r.s.alive(ctx); err != nil {
			return ai.ToolResult{}, err
		}
	}
	label := truncate(box.Label(c.Name, in), maxLabel)
	if box.NeedsConfirm(ctx, c.Name, in, userTexts) {
		a, err := box.Preview(ctx, c.Name, in, userTexts)
		if ctx.Err() != nil {
			return ai.ToolResult{}, ctx.Err()
		}
		if err != nil {
			r.finish(ctx, r.start(Step{Tool: c.Name, Label: label}), ai.StepFailed, ToolOutput{})
			return ai.ToolResult{Content: err.Error(), IsError: true}, nil
		}
		a.ID, a.Tool, a.Input, a.State = uuid.NewString(), c.Name, slices.Clone(in), ActionPending
		r.propose(ctx, a, tools[i].Partial)
		return ai.ToolResult{Content: awaitsConfirmation}, nil
	}
	i = r.start(Step{Tool: c.Name, Label: label})
	out, err := box.Call(ctx, c.Name, in)
	if err != nil {
		r.finish(ctx, i, ai.StepFailed, out)
		return ai.ToolResult{}, err
	}
	state := ai.StepDone
	if out.IsError {
		state = ai.StepFailed
	}
	r.finish(ctx, i, state, out)
	return ai.ToolResult{Content: out.Content, IsError: out.IsError}, nil
}

// propose adds a pending action. The same tool on the same target replaces
// the earlier proposal: the model changed its mind. With a partial tool it
// does so only when it sets everything the earlier one did.
func (r *run) propose(ctx context.Context, a Action, partial bool) {
	r.update(func(t *Turn) {
		i := slices.IndexFunc(t.Actions, func(b Action) bool {
			return b.Tool == a.Tool && b.Target.Kind == a.Target.Kind && b.Target.ID == a.Target.ID && a.Target.ID != "" &&
				(!partial || covers(a.Input, b.Input))
		})
		if i >= 0 {
			t.Actions[i] = a
			return
		}
		t.Actions = append(t.Actions, a)
	})
	r.save(ctx)
}

// covers reports whether the input a has every field of b.
func covers(a, b json.RawMessage) bool {
	var in, old map[string]json.RawMessage
	if json.Unmarshal(a, &in) != nil || json.Unmarshal(b, &old) != nil {
		return false
	}
	for k := range old {
		if _, ok := in[k]; !ok {
			return false
		}
	}
	return true
}

func (r *run) start(st Step) int {
	st.State = ai.StepRunning
	i := 0
	r.update(func(t *Turn) {
		i = len(t.Steps)
		t.Steps = append(t.Steps, st)
	})
	return i
}

func (r *run) finish(ctx context.Context, i int, state ai.StepState, out ToolOutput) {
	r.update(func(t *Turn) {
		st := &t.Steps[i]
		st.State = state
		if out.Label != "" {
			st.Label = truncate(out.Label, maxLabel)
		}
		st.Ref, st.Before, st.Photos = out.Ref, truncate(out.Before, maxLabel), out.Photos
	})
	r.save(ctx)
}

// save stores the turn so far, so what was done stays listed when the
// process ends.
func (r *run) save(ctx context.Context) {
	t, ok := r.s.Running(r.key.user, r.key.household)
	if !ok {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := r.s.save(wctx, r.sc, r.key.user, t); err != nil {
		r.s.log.ErrorContext(wctx, "save assistant turn", slog.String("turn", t.ID.String()), slog.Any("err", err))
	}
}

// paragraph separates the text of one model call from the last one's. The
// break is only added once there is more text.
func (r *run) paragraph() {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.gap = r.turn.Reply != ""
}

func (r *run) text(delta string) {
	if delta == "" {
		return
	}
	r.update(func(t *Turn) {
		if r.gap {
			t.Reply += "\n\n"
			r.gap = false
		}
		t.Reply += delta
	})
}

// update changes the turn and tells the member's pages, at most every
// publishEvery.
func (r *run) update(change func(*Turn)) {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&r.turn)
	if r.due {
		return
	}
	r.due = true
	time.AfterFunc(max(0, publishEvery-time.Since(r.published)), func() {
		s.mu.Lock()
		r.due, r.published = false, time.Now()
		s.mu.Unlock()
		s.publish(r.key.user)
	})
}
