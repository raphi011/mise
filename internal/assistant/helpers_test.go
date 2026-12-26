package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/live"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// reply is one scripted model call.
type reply func(ctx context.Context, req ai.Request) (ai.Response, error)

// model plays a script and records the requests.
type model struct {
	mu     sync.Mutex
	script []reply
	reqs   []ai.Request
}

func (m *model) Test(context.Context) error { return nil }

func (m *model) Chat(ctx context.Context, req ai.Request) (ai.Response, error) {
	m.mu.Lock()
	n := len(m.reqs)
	req.Messages = append([]ai.Message(nil), req.Messages...)
	m.reqs = append(m.reqs, req)
	if n >= len(m.script) {
		m.mu.Unlock()
		return ai.Response{}, errors.New("model: script ran out")
	}
	r := m.script[n]
	m.mu.Unlock()
	return r(ctx, req)
}

func (m *model) requests() []ai.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reqs
}

func response(stop ai.StopReason, text string, calls ...ai.ToolCall) ai.Response {
	return ai.Response{Message: ai.Message{Role: ai.RoleAssistant, Text: text, ToolCalls: calls}, Stop: stop,
		Usage: ai.Usage{InputTokens: 100, OutputTokens: 10}}
}

// says ends the turn with text, streamed in words.
func says(text string) reply {
	return func(_ context.Context, req ai.Request) (ai.Response, error) {
		for _, w := range strings.SplitAfter(text, " ") {
			req.OnText(w)
		}
		return response(ai.StopEnd, text), nil
	}
}

func stops(stop ai.StopReason, text string, calls ...ai.ToolCall) reply {
	return func(context.Context, ai.Request) (ai.Response, error) { return response(stop, text, calls...), nil }
}

func uses(calls ...ai.ToolCall) reply { return stops(ai.StopToolUse, "", calls...) }

func call(name, in string) ai.ToolCall {
	return ai.ToolCall{ID: "c-" + uuid.NewString(), Name: name, Input: json.RawMessage(in)}
}

// blocks waits until the run is canceled, after saying text.
func blocks(started chan<- struct{}, text string) reply {
	return func(ctx context.Context, req ai.Request) (ai.Response, error) {
		req.OnText(text)
		close(started)
		<-ctx.Done()
		return ai.Response{}, ctx.Err()
	}
}

// box is a Toolbox with a read tool "look", an additive tool "add" and a
// destructive tool "drop". It records what ran.
type box struct {
	e *env
}

func (b *box) Tools() []ToolDef {
	t := func(name string) ai.Tool { return ai.Tool{Name: name, Schema: map[string]any{"type": "object"}} }
	return []ToolDef{{Tool: t("look"), ReadOnly: true}, {Tool: t("add")}, {Tool: t("drop"), Destructive: true}, {Tool: t("patch"), Partial: true}}
}

func (b *box) Label(_ string, in json.RawMessage) string { return "label " + string(in) }

func (b *box) Call(ctx context.Context, name string, in json.RawMessage) (ToolOutput, error) {
	if b.e.onCall != nil {
		if out, err := b.e.onCall(ctx, name, in); err != nil || out.Content != "" {
			return out, err
		}
	}
	b.e.record(name + " " + string(in))
	return ToolOutput{Content: "result of " + name, Ref: &Ref{Kind: RefRecipe, ID: "r1", Label: "Dal"}}, nil
}

func (b *box) NeedsConfirm(_ context.Context, name string, _ json.RawMessage, _ []string) bool {
	return name == "drop" || name == "patch"
}

func (b *box) Preview(_ context.Context, _ string, in json.RawMessage, _ []string) (Action, error) {
	var v struct{ ID, Guard string }
	if err := json.Unmarshal(in, &v); err != nil {
		return Action{}, err
	}
	if v.ID == "missing" {
		return Action{}, errors.New("no such id")
	}
	return Action{Target: Ref{Kind: RefRecipe, ID: v.ID, Label: "Recipe " + v.ID}, Guard: v.Guard}, nil
}

func (b *box) Check(ctx context.Context, a Action) error {
	if b.e.onCheck != nil {
		return b.e.onCheck(ctx, a)
	}
	return nil
}

func (b *box) Apply(ctx context.Context, a Action) error {
	if b.e.onApply != nil {
		if err := b.e.onApply(ctx, a); err != nil {
			return err
		}
	}
	b.e.record("apply " + a.Tool + " " + a.Target.ID)
	return nil
}

func (b *box) Close() { b.e.closed.Add(1) }

type env struct {
	s     *Service
	sc    store.Scoped
	hh    storetest.Household
	model *model
	cfg   Config

	onCall  func(context.Context, string, json.RawMessage) (ToolOutput, error)
	onCheck func(context.Context, Action) error
	onApply func(context.Context, Action) error
	gone    atomic.Bool
	closed  atomic.Int32
	events  atomic.Int32

	mu  sync.Mutex
	ran []string
}

func (e *env) record(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ran = append(e.ran, s)
}

func (e *env) did() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.ran, "; ")
}

func (e *env) PublishUser(user uuid.UUID, ev live.Event) {
	if ev.Kind != live.AssistantChanged || user != ev.UserID {
		panic("unexpected event")
	}
	e.events.Add(1)
}

func newEnv(t *testing.T, db *store.DB, script ...reply) *env {
	t.Helper()
	e := &env{hh: storetest.NewHousehold(t, db, "home-"+uuid.NewString()[:8]), model: &model{script: script}}
	e.sc = db.ScopeFor(e.hh.ID)
	e.cfg = Config{
		Model: func(context.Context, store.Scoped) (ai.Model, error) { return e.model, nil },
		Open:  func(context.Context) (Toolbox, error) { return &box{e}, nil },
		Resolve: func(_ context.Context, refs []Ref) (known []Ref, content string, err error) {
			for _, r := range refs {
				if r.ID != "gone" {
					known = append(known, r)
					content += "content of " + r.Label
				}
			}
			return known, content, nil
		},
		Preamble:  func(context.Context) (string, error) { return "Today is 2026-12-26.", nil },
		Alive:     func(context.Context) (bool, error) { return !e.gone.Load(), nil },
		Publisher: e,
	}
	e.s = New(e.cfg)
	t.Cleanup(func() { e.s.Close() })
	return e
}

func (e *env) send(t *testing.T, text string, refs ...Ref) Turn {
	t.Helper()
	turn, err := e.s.Send(t.Context(), e.sc, e.hh.Admin, SendInput{ID: store.NewID(), Text: text, Refs: refs})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

// wait returns the turn once it is over.
func (e *env) wait(t *testing.T, id uuid.UUID) Turn {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := e.s.Running(e.hh.Admin, e.hh.ID); !ok {
			turn, err := e.s.turn(t.Context(), e.sc, e.hh.Admin, id)
			if err != nil {
				t.Fatal(err)
			}
			return turn
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the run did not end")
	return Turn{}
}

func (e *env) ask(t *testing.T, text string, refs ...Ref) Turn {
	t.Helper()
	return e.wait(t, e.send(t, text, refs...).ID)
}

// turns returns the admin's turns in their latest conversation.
func (e *env) turns(t *testing.T) []Turn {
	t.Helper()
	c, err := e.s.Latest(t.Context(), e.sc, e.hh.Admin)
	if errors.Is(err, ErrNoConversation) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return turnsOf(t, e.s, e.sc, e.hh.Admin, c.ID)
}

func turnsOf(t *testing.T, s *Service, sc store.Scoped, user, conversation uuid.UUID) []Turn {
	t.Helper()
	turns, _, err := s.Turns(t.Context(), sc, user, conversation, Page{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return turns
}

// sendTo sends a message to a conversation, which fresh lets it start.
func (e *env) sendTo(t *testing.T, conversation uuid.UUID, fresh bool, text string) Turn {
	t.Helper()
	turn, err := e.s.Send(t.Context(), e.sc, e.hh.Admin, SendInput{ID: store.NewID(), Conversation: conversation, New: fresh, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}
