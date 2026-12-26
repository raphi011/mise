package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

func each(t *testing.T, f func(t *testing.T, db *store.DB)) { storetest.Each(t, f) }

func TestRounds(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db,
			stops(ai.StopToolUse, "Looking.", call("look", `{"q":"dal"}`), call("add", `{}`)),
			uses(call("nope", `{}`), call("look", `{"q":`)),
			says("All done."),
			says("You asked for dal."))
		turn := e.ask(t, "  Plan dal\x00 ", Ref{RefRecipe, "r1", "Dal"}, Ref{RefRecipe, "gone", "Old"})
		if turn.Status != StatusDone || turn.Text != "Plan dal" || turn.Reply != "Looking.\n\nAll done." || turn.ErrorCode != "" {
			t.Fatalf("turn %+v", turn)
		}
		if turn.InputTokens != 300 || turn.OutputTokens != 30 {
			t.Errorf("tokens %d/%d", turn.InputTokens, turn.OutputTokens)
		}
		var steps []string
		for _, s := range turn.Steps {
			steps = append(steps, s.Tool+":"+string(s.State))
		}
		if got := strings.Join(steps, " "); got != "reference:failed look:done add:done nope:failed look:failed" {
			t.Errorf("steps %s", got)
		}
		if s := turn.Steps[1]; s.Label != `label {"q":"dal"}` || s.Ref == nil || s.Ref.Label != "Dal" {
			t.Errorf("step %+v", s)
		}
		if len(turn.Refs) != 1 || turn.Refs[0].Label != "Dal" {
			t.Errorf("refs %+v", turn.Refs)
		}
		if got := e.did(); got != `look {"q":"dal"}; add {}` {
			t.Errorf("ran %s", got)
		}
		if e.closed.Load() != 1 || e.events.Load() == 0 {
			t.Errorf("closed %d toolboxes, %d events", e.closed.Load(), e.events.Load())
		}

		reqs := e.model.requests()
		first := reqs[0].Messages[0].Text
		for _, want := range []string{"Today is 2026-12-26.", "content of Dal", "<<<DATA " + turn.ID.String(), `recipe "Dal" (r1)`} {
			if !strings.Contains(first, want) {
				t.Errorf("user turn lacks %q:\n%s", want, first)
			}
		}
		if !strings.HasSuffix(first, "Message:\nPlan dal") || strings.Contains(reqs[0].System, "2026") || !reqs[0].Cache {
			t.Errorf("request %+v", reqs[0])
		}
		res := reqs[2].Messages[4].ToolResults
		if len(res) != 2 || !res[0].IsError || !res[1].IsError || res[1].Content != "The input is not valid JSON." {
			t.Errorf("results %+v", res)
		}

		e.ask(t, "What did I ask?")
		msgs := e.model.requests()[3].Messages
		if len(msgs) != 3 || msgs[1].Text != turn.Reply || strings.Contains(msgs[0].Text, "content of") ||
			!strings.Contains(msgs[2].Text, `add ran: recipe "Dal" (r1)`) {
			t.Errorf("replay %+v", msgs)
		}
		if turns := e.turns(t); len(turns) != 2 || turns[0].ID != turn.ID {
			t.Errorf("turns %+v", turns)
		}
	})
}

func TestLimits(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		repeat := func(n int, r reply) []reply { return slices.Repeat([]reply{r}, n) }
		many := make([]ai.ToolCall, maxToolCalls+5)
		for i := range many {
			many[i] = call("look", `{}`)
		}
		costly := func(context.Context, ai.Request) (ai.Response, error) {
			r := response(ai.StopToolUse, "", call("look", `{}`))
			r.Usage.InputTokens = 120_000
			return r, nil
		}
		for _, c := range []struct {
			name   string
			script []reply
			calls  int
			code   ai.ErrorCode
			ran    int
		}{
			{"model calls", repeat(maxModelCalls+3, uses(call("look", `{}`))), maxModelCalls, ai.CodeLimit, maxModelCalls},
			{"tool calls", []reply{uses(many...)}, 1, ai.CodeLimit, maxToolCalls},
			{"input tokens", repeat(9, costly), 2, ai.CodeLimit, 2},
			{"cut off", []reply{stops(ai.StopMaxTokens, "Half", call("add", `{}`))}, 1, ai.CodeLimit, 0},
			{"refusal", []reply{stops(ai.StopRefusal, "", call("add", `{}`))}, 1, ai.CodeRefused, 0},
			{"provider", []reply{func(context.Context, ai.Request) (ai.Response, error) {
				return ai.Response{}, &ai.ProviderError{Status: 401, Message: "bad key"}
			}}, 1, ai.CodeProviderError, 0},
		} {
			t.Run(c.name, func(t *testing.T) {
				e := newEnv(t, db, c.script...)
				turn := e.ask(t, "go")
				if turn.Status != StatusFailed || turn.ErrorCode != c.code {
					t.Errorf("turn %s %s", turn.Status, turn.ErrorCode)
				}
				if n := len(e.model.requests()); n != c.calls {
					t.Errorf("%d model calls, want %d", n, c.calls)
				}
				ran := 0
				if d := e.did(); d != "" {
					ran = strings.Count(d, ";") + 1
				}
				if ran != c.ran {
					t.Errorf("%d tools ran, want %d", ran, c.ran)
				}
				if c.name == "provider" && turn.ErrorDetail != "bad key" {
					t.Errorf("detail %q", turn.ErrorDetail)
				}
			})
		}
		t.Run("tool result", func(t *testing.T) {
			e := newEnv(t, db, uses(call("look", `{}`)), says("ok"))
			e.onCall = func(context.Context, string, json.RawMessage) (ToolOutput, error) {
				return ToolOutput{Content: strings.Repeat("ä", maxToolResult)}, nil
			}
			e.ask(t, "go")
			got := e.model.requests()[1].Messages[2].ToolResults[0].Content
			if len(got) > maxToolResult || !strings.HasSuffix(got, "[cut off: too long]") || strings.ContainsRune(got, '\uFFFD') {
				t.Errorf("result of %d bytes ends in %q", len(got), got[len(got)-30:])
			}
		})
		t.Run("time", func(t *testing.T) {
			e := newEnv(t, db, blocks(make(chan struct{}), "Hm"))
			e.s.timeout = 30 * time.Millisecond
			if turn := e.ask(t, "go"); turn.Status != StatusFailed || turn.ErrorCode != ai.CodeLimit || turn.Reply != "Hm" {
				t.Errorf("turn %+v", turn)
			}
		})
	})
}

func TestToolError(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db, uses(call("look", `{}`)), says("Not found."), uses(call("look", `{}`)))
		e.onCall = func(context.Context, string, json.RawMessage) (ToolOutput, error) {
			return ToolOutput{Content: "no such id", IsError: true}, nil
		}
		turn := e.ask(t, "go")
		if turn.Status != StatusDone || turn.Steps[0].State != ai.StepFailed {
			t.Errorf("turn %+v", turn)
		}
		if r := e.model.requests()[1].Messages[2].ToolResults[0]; !r.IsError || r.Content != "no such id" {
			t.Errorf("result %+v", r)
		}
		e.onCall = func(context.Context, string, json.RawMessage) (ToolOutput, error) {
			return ToolOutput{}, errors.New("broken")
		}
		if turn := e.ask(t, "again"); turn.Status != StatusFailed || turn.ErrorCode != ai.CodeInterrupted || turn.Steps[0].State != ai.StepFailed {
			t.Errorf("broken toolbox: %+v", turn)
		}
	})
}

func TestStopAndDelete(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		started, again := make(chan struct{}), make(chan struct{})
		e := newEnv(t, db, uses(call("add", `{}`)), blocks(started, "Partly"), blocks(again, "x"))
		sent := e.send(t, "go")
		id, conv := sent.ID, sent.Conversation
		<-started
		running, ok := e.s.Running(e.hh.Admin, e.hh.ID)
		if !ok || running.Status != StatusRunning || running.Reply != "Partly" {
			t.Errorf("running %+v", running)
		}
		if turns := e.turns(t); len(turns) != 1 || turns[0].Reply != "Partly" || turns[0].Status != StatusRunning {
			t.Errorf("turns overlay %+v", turns)
		}
		if err := e.s.Stop(ctx, e.sc, e.hh.Admin, conv); err != nil {
			t.Fatal(err)
		}
		turn, err := e.s.turn(ctx, e.sc, e.hh.Admin, id)
		if err != nil || turn.Status != StatusCanceled || turn.Reply != "Partly" || len(turn.Steps) != 1 || turn.Steps[0].State != ai.StepDone {
			t.Errorf("stopped turn %+v, %v", turn, err)
		}
		if err := e.s.Stop(ctx, e.sc, e.hh.Admin, conv); err != nil {
			t.Errorf("stop without a run: %v", err)
		}
		e.send(t, "more")
		<-again
		if err := e.s.Delete(ctx, e.sc, e.hh.Admin, conv); err != nil {
			t.Fatal(err)
		}
		if turns := turnsOf(t, e.s, e.sc, e.hh.Admin, conv); len(turns) != 0 {
			t.Errorf("after deleting %+v", turns)
		}
		if _, ok := e.s.Running(e.hh.Admin, e.hh.ID); ok {
			t.Error("the run in the deleted conversation goes on")
		}
		if err := e.s.Delete(ctx, e.sc, e.hh.Admin, conv); !errors.Is(err, ErrNoConversation) {
			t.Errorf("deleted twice: %v", err)
		}
	})
}

// A run whose request ends goes on; one whose process ends reads as
// interrupted.
func TestInterrupted(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		started, release := make(chan struct{}), make(chan struct{})
		e := newEnv(t, db, func(ctx context.Context, req ai.Request) (ai.Response, error) {
			close(started)
			<-release
			return says("Still here.")(ctx, req)
		})
		ctx, cancel := context.WithCancel(t.Context())
		turn, err := e.s.Send(ctx, e.sc, e.hh.Admin, SendInput{ID: store.NewID(), Text: "go"})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		cancel()
		// Another process does not know the run.
		other := New(e.cfg)
		if turns := turnsOf(t, other, e.sc, e.hh.Admin, turn.Conversation); turns[0].Status != StatusFailed || turns[0].ErrorCode != ai.CodeInterrupted {
			t.Errorf("leftover run %+v", turns)
		}
		close(release)
		if turn := e.wait(t, turn.ID); turn.Status != StatusDone || turn.Reply != "Still here." {
			t.Errorf("turn %+v", turn)
		}

		started = make(chan struct{})
		e.model.script = append(e.model.script, blocks(started, "x"))
		turn = e.send(t, "more")
		<-started
		e.s.Close()
		stored, _, err := e.s.get(t.Context(), e.sc, e.hh.Admin, turn.ID)
		if err != nil || stored.Status != StatusFailed || stored.ErrorCode != ai.CodeInterrupted {
			t.Errorf("after Close %+v, %v", stored, err)
		}
		if _, err := e.s.Send(t.Context(), e.sc, e.hh.Admin, SendInput{Text: "late"}); err == nil {
			t.Error("sent after Close")
		}
	})
}

func TestSendRules(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		started := make(chan struct{})
		e := newEnv(t, db, blocks(started, "x"))
		for _, c := range []struct {
			field string
			in    SendInput
		}{
			{"text", SendInput{Text: " \n"}}, {"text", SendInput{Text: strings.Repeat("ä", MaxText+1)}},
			{"refs", SendInput{Text: "hi", Refs: make([]Ref, MaxRefs+1)}},
		} {
			var fe FieldErrors
			if _, err := e.s.Send(ctx, e.sc, e.hh.Admin, c.in); !errors.As(err, &fe) || fe[c.field] == "" {
				t.Errorf("%s: %v", c.field, err)
			}
		}
		id := store.NewID()
		// The same message, sent several times at once, runs once.
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if turn, err := e.s.Send(ctx, e.sc, e.hh.Admin, SendInput{ID: id, Text: "go"}); err != nil || turn.ID != id {
					t.Errorf("send: %+v, %v", turn, err)
				}
			})
		}
		wg.Wait()
		<-started
		if _, err := e.s.Send(ctx, e.sc, e.hh.Admin, SendInput{ID: store.NewID(), Text: "other"}); !errors.Is(err, ErrBusy) {
			t.Errorf("second message: %v", err)
		}
		if err := e.s.Stop(ctx, e.sc, e.hh.Admin, e.turns(t)[0].Conversation); err != nil {
			t.Fatal(err)
		}
		if turn, err := e.s.Send(ctx, e.sc, e.hh.Admin, SendInput{ID: id, Text: "go"}); err != nil || turn.Status != StatusCanceled {
			t.Errorf("sent again after the end: %+v, %v", turn, err)
		}
		if n := len(e.model.requests()); n != 1 {
			t.Errorf("%d model calls", n)
		}

		e.s.cfg.Allow = func(uuid.UUID) bool { return false }
		if _, err := e.s.Send(ctx, e.sc, e.hh.Admin, SendInput{Text: "hi"}); !errors.Is(err, ErrTooMany) {
			t.Errorf("rate limit: %v", err)
		}
		e.s.cfg.Allow = nil
		e.s.cfg.Model = func(context.Context, store.Scoped) (ai.Model, error) { return nil, ai.ErrDisabled }
		if _, err := e.s.Send(ctx, e.sc, e.hh.Admin, SendInput{Text: "hi"}); !errors.Is(err, ai.ErrDisabled) {
			t.Errorf("disabled: %v", err)
		}
		if turns := e.turns(t); len(turns) != 1 {
			t.Errorf("refused messages were stored: %+v", turns)
		}
	})
}

// A member whose session ends mid-run loses access before the next call.
func TestRemovedMember(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db, uses(call("drop", `{"id":"a"}`)), says("no"))
		e.model.script[0] = func(context.Context, ai.Request) (ai.Response, error) {
			e.gone.Store(true)
			return response(ai.StopToolUse, "", call("drop", `{"id":"a"}`)), nil
		}
		turn := e.ask(t, "go")
		if turn.Status != StatusFailed || len(e.model.requests()) != 1 {
			t.Errorf("turn %+v after %d calls", turn, len(e.model.requests()))
		}
		if _, err := e.s.Confirm(t.Context(), e.sc, e.hh.Admin, turn.ID, ids(turn)); err == nil || e.did() != "" {
			t.Errorf("confirm: %v, ran %s", err, e.did())
		}
	})
}

func TestConfirm(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db,
			uses(call("drop", `{"id":"a"}`), call("drop", `{"id":"missing"}`), call("drop", `{"id":"stale","guard":"1"}`),
				call("drop", `{"id":"bad"}`), call("drop", `{"id":"a","again":true}`)),
			says("Please confirm."), says("ok"))
		e.onApply = func(_ context.Context, a Action) error {
			switch a.Target.ID {
			case "stale":
				return ErrStale
			case "bad":
				return errors.New("Refused.")
			}
			time.Sleep(20 * time.Millisecond)
			return nil
		}
		turn := e.ask(t, "drop them")
		if !turn.Pending() || len(turn.Actions) != 3 || e.did() != "" {
			t.Fatalf("turn %+v, ran %q", turn, e.did())
		}
		if a := turn.Actions[0]; string(a.Input) != `{"id":"a","again":true}` || a.Tool != "drop" || a.ID == "" {
			t.Errorf("the later proposal does not replace the earlier: %+v", a)
		}
		if r := e.model.requests()[1].Messages[2].ToolResults; !strings.HasPrefix(r[0].Content, "Not done") || !r[1].IsError {
			t.Errorf("results %+v", r)
		}

		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				if _, err := e.s.Confirm(ctx, e.sc, e.hh.Admin, turn.ID, ids(turn)); err != nil {
					t.Errorf("confirm: %v", err)
				}
			})
		}
		wg.Wait()
		if got := e.did(); got != "apply drop a" {
			t.Errorf("applied %q", got)
		}
		got, err := e.s.Confirm(ctx, e.sc, e.hh.Admin, turn.ID, ids(turn))
		if err != nil {
			t.Fatal(err)
		}
		if a := got.Actions; a[0].State != ActionDone || a[1].State != ActionFailed || a[1].ErrorCode != CodeStale ||
			a[2].State != ActionFailed || a[2].ErrorCode != CodeRejected || a[2].Error != "Refused." {
			t.Errorf("actions %+v", a)
		}
		e.ask(t, "and?")
		reqs := e.model.requests()
		last := reqs[len(reqs)-1].Messages
		if note := last[len(last)-1].Text; !strings.Contains(note, `drop on recipe "Recipe a" (a): confirmed by the member and done`) ||
			!strings.Contains(note, "changed in the meantime") || !strings.Contains(note, `"Refused."`) {
			t.Errorf("note:\n%s", note)
		}
	})
}

func TestDismissAndBusy(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		started := make(chan struct{})
		e := newEnv(t, db, uses(call("drop", `{"id":"a"}`)), blocks(started, "x"))
		sent := e.send(t, "go")
		id := sent.ID
		<-started
		shown, _ := e.s.Running(e.hh.Admin, e.hh.ID)
		if _, err := e.s.Confirm(ctx, e.sc, e.hh.Admin, id, ids(shown)); !errors.Is(err, ErrBusy) {
			t.Errorf("confirm while running: %v", err)
		}
		if err := e.s.Stop(ctx, e.sc, e.hh.Admin, sent.Conversation); err != nil {
			t.Fatal(err)
		}
		turn, err := e.s.Dismiss(ctx, e.sc, e.hh.Admin, id, ids(shown))
		if err != nil || turn.Actions[0].State != ActionDismissed {
			t.Errorf("dismiss %+v, %v", turn, err)
		}
		if turn, err := e.s.Confirm(ctx, e.sc, e.hh.Admin, id, ids(shown)); err != nil || turn.Actions[0].State != ActionDismissed || e.did() != "" {
			t.Errorf("confirm after dismiss %+v, %v, ran %q", turn, err, e.did())
		}
	})
}

// A confirmation cut off by a restart must not read as still going on.
func TestInterruptedConfirm(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, uses(call("drop", `{"id":"a"}`)), says("ok"))
		turn := e.ask(t, "go")
		if _, claimed, err := e.s.decide(ctx, e.sc, e.hh.Admin, turn.ID, ids(turn), ActionApplying); err != nil || len(claimed) != 1 {
			t.Fatal(claimed, err)
		}
		turn, err := e.s.turn(ctx, e.sc, e.hh.Admin, turn.ID)
		if err != nil || turn.Actions[0].State != ActionFailed || turn.Actions[0].ErrorCode != CodeInterrupted {
			t.Errorf("turn %+v, %v", turn, err)
		}
	})
}

func TestReplayLimits(t *testing.T) {
	var turns []Turn
	for range 30 {
		turns = append(turns, Turn{Text: "q", Reply: "a"})
	}
	if got := replayed(turns); len(got) != replayTurns {
		t.Errorf("%d turns", len(got))
	}
	turns[25].Reply = strings.Repeat("x", replayBytes)
	if got := replayed(turns); len(got) != 4 {
		t.Errorf("%d turns after a long one", len(got))
	}
	for _, m := range conversation([]Turn{{Text: "q", Status: StatusCanceled}}, Turn{Text: "now"}, "", "", "", nil) {
		if m.Text == "" {
			t.Error("empty message")
		}
	}
}

// ids are those of a turn's actions, as a page that shows it sends them.
func ids(t Turn) []string {
	var out []string
	for _, a := range t.Actions {
		out = append(out, a.ID)
	}
	return out
}

// Only what the member was shown is decided.
func TestDecideShownActions(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, uses(call("drop", `{"id":"a"}`)), uses(call("drop", `{"id":"a","v":2}`), call("drop", `{"id":"b"}`), call("drop", `{"id":"c"}`)), says("ok"))
		var replaced []string
		first := e.model.script[1]
		e.model.script[1] = func(ctx context.Context, req ai.Request) (ai.Response, error) {
			turn, _ := e.s.Running(e.hh.Admin, e.hh.ID)
			replaced = ids(turn)
			return first(ctx, req)
		}
		turn := e.ask(t, "go")
		if len(replaced) != 1 || len(turn.Actions) != 3 || replaced[0] == turn.Actions[0].ID {
			t.Fatalf("replaced %v, turn %+v", replaced, turn)
		}
		states := func(t *testing.T, got Turn, err error, want ...ActionState) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			stored, err := e.s.turn(ctx, e.sc, e.hh.Admin, turn.ID)
			if err != nil {
				t.Fatal(err)
			}
			for i, w := range want {
				if got.Actions[i].State != w || stored.Actions[i].State != w {
					t.Errorf("action %d: %s, stored %s, want %s", i, got.Actions[i].State, stored.Actions[i].State, w)
				}
			}
		}
		for _, none := range [][]string{nil, replaced, {"unknown", ""}} {
			got, err := e.s.Confirm(ctx, e.sc, e.hh.Admin, turn.ID, none)
			states(t, got, err, ActionPending, ActionPending, ActionPending)
			got, err = e.s.Dismiss(ctx, e.sc, e.hh.Admin, turn.ID, none)
			states(t, got, err, ActionPending, ActionPending, ActionPending)
		}
		got, err := e.s.Dismiss(ctx, e.sc, e.hh.Admin, turn.ID, []string{turn.Actions[1].ID})
		states(t, got, err, ActionPending, ActionDismissed, ActionPending)
		// While one action runs, another one is decided.
		e.onApply = func(ctx context.Context, a Action) error {
			if a.Target.ID == "a" {
				got, err := e.s.Confirm(ctx, e.sc, e.hh.Admin, turn.ID, append(replaced, ids(turn)...))
				states(t, got, err, ActionApplying, ActionDismissed, ActionDone)
			}
			return nil
		}
		got, err = e.s.Confirm(ctx, e.sc, e.hh.Admin, turn.ID, []string{turn.Actions[0].ID})
		states(t, got, err, ActionDone, ActionDismissed, ActionDone)
		if did := e.did(); did != "apply drop c; apply drop a" {
			t.Errorf("applied %q", did)
		}
	})
}

// Two changes to different fields of one thing are both kept.
func TestPartialProposals(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db, uses(call("patch", `{"id":"a","name":"x"}`), call("patch", `{"id":"a","note":"y"}`), call("patch", `{"id":"a","note":"z"}`)), says("ok"))
		turn := e.ask(t, "go")
		if len(turn.Actions) != 2 || string(turn.Actions[1].Input) != `{"id":"a","note":"z"}` {
			t.Errorf("actions %+v", turn.Actions)
		}
	})
}

// Every confirmed action is checked before the first one runs.
func TestCheckBeforeApply(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db, uses(call("drop", `{"id":"a"}`), call("drop", `{"id":"b"}`)), says("ok"))
		e.onCheck = func(_ context.Context, a Action) error {
			if a.Target.ID == "b" || e.did() != "" {
				return ErrStale
			}
			return nil
		}
		turn := e.ask(t, "go")
		got, err := e.s.Confirm(t.Context(), e.sc, e.hh.Admin, turn.ID, ids(turn))
		if err != nil || got.Actions[0].State != ActionDone || got.Actions[1].ErrorCode != CodeStale || e.did() != "apply drop a" {
			t.Errorf("%+v, %v, ran %q", got.Actions, err, e.did())
		}
	})
}

// A member removed while the model answers changes nothing any more, also
// with a tool that needs no confirmation or one later in the same answer.
func TestRemovedMemberDirectTool(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db, func(context.Context, ai.Request) (ai.Response, error) {
			return response(ai.StopToolUse, "", call("add", `{"n":1}`), call("look", `{}`), call("add", `{"n":2}`)), nil
		})
		e.onCall = func(_ context.Context, name string, _ json.RawMessage) (ToolOutput, error) {
			if name == "look" {
				e.gone.Store(true)
			}
			return ToolOutput{}, nil
		}
		if turn := e.ask(t, "go"); turn.Status != StatusFailed || e.did() != `add {"n":1}; look {}` {
			t.Errorf("turn %+v, ran %q", turn, e.did())
		}
	})
}

func TestPanic(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db, uses(call("look", `{}`)), func(context.Context, ai.Request) (ai.Response, error) { panic("model") }, says("Fine."))
		e.onCall = func(context.Context, string, json.RawMessage) (ToolOutput, error) { panic("tool") }
		turn := e.ask(t, "go")
		if turn.Status != StatusFailed || turn.ErrorCode != ai.CodeInterrupted || turn.Steps[0].State != ai.StepFailed || e.closed.Load() != 1 {
			t.Errorf("panic in a tool: %+v, closed %d", turn, e.closed.Load())
		}
		if turn := e.ask(t, "again"); turn.Status != StatusFailed || turn.ErrorCode != ai.CodeInterrupted {
			t.Errorf("panic in the model: %+v", turn)
		}
		e.onCall = nil
		if turn := e.ask(t, "and now"); turn.Status != StatusDone || turn.Reply != "Fine." {
			t.Errorf("the next turn: %+v", turn)
		}
	})
}

// The token limit holds for tool results the server has not counted yet
// and for servers that count nothing.
func TestInputBudget(t *testing.T) {
	answer := func(u ai.Usage, calls ...ai.ToolCall) reply {
		return func(context.Context, ai.Request) (ai.Response, error) {
			res := response(ai.StopToolUse, "", calls...)
			res.Usage = u
			return res, nil
		}
	}
	look := func() ai.ToolCall { return call("look", `{}`) }
	big := func(context.Context, string, json.RawMessage) (ToolOutput, error) {
		return ToolOutput{Content: strings.Repeat("x", 2*maxToolResult)}, nil
	}
	each(t, func(t *testing.T, db *store.DB) {
		// Sending the same again would just fit; the new results do not.
		e := newEnv(t, db, answer(ai.Usage{InputTokens: maxInputTokens/2 - 2000}, look()), says("no"))
		e.onCall = big
		if turn := e.ask(t, "go"); turn.ErrorCode != ai.CodeLimit || len(e.model.requests()) != 1 {
			t.Errorf("new results are not counted: %+v after %d calls", turn, len(e.model.requests()))
		}

		var script []reply
		for range maxModelCalls {
			script = append(script, answer(ai.Usage{}, look(), look()))
		}
		e = newEnv(t, db, script...)
		e.onCall = big
		turn := e.ask(t, "go")
		sent := 0
		for _, req := range e.model.requests() {
			for _, m := range req.Messages {
				for _, r := range m.ToolResults {
					sent += len(r.Content)
				}
			}
		}
		if turn.ErrorCode != ai.CodeLimit || sent/4 > maxInputTokens || len(e.model.requests()) < 3 {
			t.Errorf("without usage: %+v, %d bytes in %d calls", turn, sent, len(e.model.requests()))
		}

		e = newEnv(t, db, uses(look(), look(), look(), look(), look()), says("ok"))
		e.onCall = big
		if turn := e.ask(t, "go"); turn.Status != StatusDone {
			t.Fatalf("turn %+v", turn)
		}
		total := 0
		for i, r := range e.model.requests()[1].Messages[2].ToolResults {
			total += len(r.Content)
			if len(r.Content) == 0 {
				t.Errorf("result %d is empty", i)
			}
		}
		if total > maxRoundResults+5*minToolResult {
			t.Errorf("%d bytes of results in one round", total)
		}
	})
}
