// Package assistant is the chat assistant: a member writes a message, and
// a run in the background lets the household's model answer it with mise's
// tools. Runs outlive the request that started them, so a conversation
// survives navigation; pages show it from Turns and refresh on
// live.AssistantChanged.
//
// Tools act as the member who wrote. Reads and additions run right away.
// Anything that overwrites or deletes becomes a pending Action, which runs
// only when the member confirms it (Confirm), without the model.
//
// A member has any number of conversations, private to them and kept until
// they delete them, and one running answer at a time. Every method takes a
// store.Scoped and the user, and filters every query on both. Runs live in
// this process: mise runs as a single instance.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/live"
	"github.com/raphi011/mise/internal/photos"
	"github.com/raphi011/mise/internal/store"
)

// Limits.
const (
	// MaxText is the longest message, in characters.
	MaxText = 4000
	// MaxRefs is how many references a message can carry.
	MaxRefs = 8
	// PageTurns is how many turns a page of a conversation has.
	PageTurns = 20

	maxModelCalls   = 12
	maxToolCalls    = 40
	maxOutputTokens = 16000
	// maxInputTokens bounds what one run sends to the model, all calls
	// together.
	maxInputTokens = 300_000
	maxToolResult  = 50 << 10
	// maxRoundResults bounds the results of one model call's tools.
	maxRoundResults = 100 << 10
	// minToolResult is left for a result once the round's room is used up:
	// enough to tell whether the call worked.
	minToolResult = 200
	runTimeout    = 5 * time.Minute
	// confirmTimeout stays below the HTTP server's write timeout.
	confirmTimeout = 45 * time.Second
	// publishEvery spaces the events of a streaming reply.
	publishEvery = 120 * time.Millisecond
)

// Errors.
var (
	// ErrBusy: a message of the member is still being answered, maybe in
	// another conversation; Running tells which.
	ErrBusy = errors.New("assistant: a turn is running")
	// ErrNotFound: no such turn of this member.
	ErrNotFound = errors.New("assistant: turn not found")
	// ErrNoConversation: no such conversation of this member (any more).
	ErrNoConversation = errors.New("assistant: conversation not found")
	// ErrStale: what an action changes has changed since it was proposed.
	// A Toolbox returns it from Apply; the action then has CodeStale.
	ErrStale = errors.New("assistant: changed since the action was proposed")
	// ErrTooMany: the member sent too many messages in a short time.
	ErrTooMany = errors.New("assistant: too many messages")
	errClosed  = errors.New("assistant: shutting down")
)

// FieldErrors maps form field names ("text", "refs", "photos") to what is wrong with
// them.
type FieldErrors map[string]i18n.Key

func (e FieldErrors) Error() string {
	fields := make([]string, 0, len(e))
	for f := range e {
		fields = append(fields, f)
	}
	slices.Sort(fields)
	return "assistant: invalid " + strings.Join(fields, ", ")
}

// Fields returns the messages by field.
func (e FieldErrors) Fields() map[string]i18n.Key { return e }

// RefKind is what a reference points to.
type RefKind string

// Reference kinds. RefMeal, RefEntry and RefImport only occur in steps and
// actions; messages refer to recipes, lists and the plan.
const (
	RefRecipe RefKind = "recipe"
	RefList   RefKind = "list"
	RefPlan   RefKind = "plan"
	RefMeal   RefKind = "meal"
	RefEntry  RefKind = "entry"
	RefImport RefKind = "import"
	// RefInstructions are the member's own; there is one of them, without id.
	RefInstructions RefKind = "instructions"
)

// Plan periods: the IDs of a RefPlan.
const (
	PlanToday    = "today"
	PlanWeek     = "week"
	PlanNextWeek = "next-week"
)

// Ref is a reference to something in mise.
type Ref struct {
	Kind RefKind `json:"kind"`
	// ID is a UUID, or a plan period.
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Status is a turn's state.
type Status string

// Turn statuses.
const (
	StatusRunning  Status = "running"
	StatusDone     Status = "done"
	StatusFailed   Status = "failed"
	StatusCanceled Status = "canceled"
)

// StepRef is the Tool of a step that records a reference the message named
// but that does not exist (any more). Its state is ai.StepFailed.
const StepRef = "reference"

// Step is a tool the assistant used.
type Step struct {
	Tool string `json:"tool"`
	// Label is the variable part: a name, a query, a line of text.
	Label string       `json:"label,omitempty"`
	State ai.StepState `json:"state"`
	// Ref is what the tool returned or changed, if it is one thing.
	Ref *Ref `json:"ref,omitempty"`
	// Before is what the tool replaced, such as the name a list had.
	Before string `json:"before,omitempty"`
	// Photos are what a photo search found for the recipe Ref, for the
	// member to choose from; Chosen is the ID of the one they took and
	// ChosenPhoto the recipe's photo it became, which may have changed since.
	Photos      []photos.Photo `json:"photos,omitempty"`
	Chosen      string         `json:"chosen,omitempty"`
	ChosenPhoto string         `json:"chosen_photo,omitempty"`
}

// Change is one line of an action's before/after summary. Field is a code
// the page translates; see internal/web/assistant_tools.go for the codes.
type Change struct {
	Field  string `json:"field"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// ActionState is an action's state.
type ActionState string

// Action states.
const (
	ActionPending   ActionState = "pending"
	ActionApplying  ActionState = "applying"
	ActionDone      ActionState = "done"
	ActionFailed    ActionState = "failed"
	ActionDismissed ActionState = "dismissed"
)

// ActionCode says why an action failed.
type ActionCode string

// Action error codes.
const (
	// CodeStale: its target changed since; nothing was done.
	CodeStale ActionCode = "stale"
	// CodeRejected: the tool refused; Error says why.
	CodeRejected ActionCode = "rejected"
	// CodeInterrupted: the server stopped meanwhile; it may have been done.
	CodeInterrupted ActionCode = "interrupted"
)

// Action is a tool call that waits for, or got, the member's decision.
type Action struct {
	ID     string          `json:"id"`
	Tool   string          `json:"tool"`
	Input  json.RawMessage `json:"input"`
	Target Ref             `json:"target"`
	// Changes is what confirming changes.
	Changes []Change `json:"changes,omitempty"`
	// Guard stands for everything Changes was made from, or is empty when
	// that is Input alone.
	Guard string      `json:"guard,omitempty"`
	State ActionState `json:"state"`
	// ErrorCode is set when State is ActionFailed; Error is the tool's
	// message in the member's language, for CodeRejected.
	ErrorCode ActionCode `json:"error_code,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// Turn is one message and its answer.
type Turn struct {
	ID           uuid.UUID
	Conversation uuid.UUID
	Text         string
	Refs         []Ref
	Attachments  []Attachment
	Status       Status
	// Reply is the answer so far, in the small Markdown the system prompt
	// asks for. It is the model's text: never render it as HTML.
	Reply   string
	Steps   []Step
	Actions []Action
	// ErrorCode and ErrorDetail (the provider's message) are set when
	// Status is StatusFailed.
	ErrorCode    ai.ErrorCode
	ErrorDetail  string
	InputTokens  int
	OutputTokens int
	CreatedAt    time.Time
}

// Pending reports whether the turn has actions to confirm or dismiss.
func (t Turn) Pending() bool {
	return slices.ContainsFunc(t.Actions, func(a Action) bool { return a.State == ActionPending })
}

func (t Turn) clone() Turn {
	t.Refs, t.Steps, t.Actions = slices.Clone(t.Refs), slices.Clone(t.Steps), slices.Clone(t.Actions)
	return t
}

// SendInput is a submitted message.
type SendInput struct {
	// ID is made by the client, so sending a message again after a lost
	// answer does not run it twice.
	ID uuid.UUID
	// Conversation is where it goes. Without one it goes to the latest, or
	// starts one if there is none or New is set.
	Conversation uuid.UUID
	// New lets the message start Conversation, whose id the client made.
	// Without it a conversation that was deleted stays deleted.
	New bool
	// Text may be empty when there are Attachments.
	Text string
	Refs []Ref
	// Attachments are photos from Attach that were not sent yet.
	Attachments []uuid.UUID
}

// ToolDef is a tool the model can use.
type ToolDef struct {
	ai.Tool
	// ReadOnly tools change nothing.
	ReadOnly bool
	// Partial tools change only the fields they are given, so a later call
	// adds to an earlier one for the same target instead of replacing it.
	Partial bool
	// Destructive tools can overwrite or delete; NeedsConfirm decides
	// which calls wait.
	Destructive bool
}

// ToolOutput is a tool's answer.
type ToolOutput struct {
	Content string
	IsError bool
	// Label, when set, replaces the step's label; Ref is what the tool
	// returned or changed.
	Label string
	Ref   *Ref
	// Before is the value the call replaced, if it replaced one.
	Before string
	// Photos are offered to the member for the recipe Ref.
	Photos []photos.Photo
}

// Toolbox is one run's tools, acting as the member in the context it was
// opened with. Its methods are not called concurrently.
type Toolbox interface {
	Tools() []ToolDef
	// Label names a call for the activity list before it has run.
	Label(name string, in json.RawMessage) string
	// Call runs a tool. Failures the model should read are outputs with
	// IsError; an error ends the run.
	Call(ctx context.Context, name string, in json.RawMessage) (ToolOutput, error)
	// NeedsConfirm reports whether the member must confirm the call.
	// userTexts are the messages they wrote themselves, the one being
	// answered first.
	NeedsConfirm(ctx context.Context, name string, in json.RawMessage, userTexts []string) bool
	// Preview checks a call and describes it without running it. The model
	// reads its error, unless ctx has ended.
	Preview(ctx context.Context, name string, in json.RawMessage, userTexts []string) (Action, error)
	// Check reports whether a confirmed action would still do what the
	// member was shown: ErrStale when its guard no longer holds; the member
	// reads the text of any other error.
	Check(ctx context.Context, a Action) error
	// Apply runs an action that Check let through. Its errors are Check's.
	Apply(ctx context.Context, a Action) error
	Close()
}

// UserPublisher delivers events to one user's open pages.
type UserPublisher interface {
	PublishUser(userID uuid.UUID, e live.Event)
}

// Config configures a Service. The functions get contexts that carry the
// member's identity; Model, Open and Resolve are required.
type Config struct {
	// Model returns the household's model, or ai.ErrDisabled.
	Model func(ctx context.Context, sc store.Scoped) (ai.Model, error)
	// Open returns the tools for one run.
	Open func(ctx context.Context) (Toolbox, error)
	// Resolve looks refs up: known are those that exist, with their current
	// labels, and content is what they hold, for the model.
	Resolve func(ctx context.Context, refs []Ref) (known []Ref, content string, err error)
	// Preamble is what the model should know about the moment and the
	// member, such as today's date. It goes into the user turn.
	Preamble func(ctx context.Context) (string, error)
	// Alive reports whether the member may still act; it is asked before
	// every model call and before confirmed actions run.
	Alive func(ctx context.Context) (bool, error)
	// Allow spends one message of the user's rate limit.
	Allow     func(user uuid.UUID) bool
	Publisher UserPublisher
	// Now defaults to time.Now and Log to discarding.
	Now func() time.Time
	Log *slog.Logger
}

// Service runs the assistant.
type Service struct {
	cfg     Config
	log     *slog.Logger
	timeout time.Duration

	mu     sync.Mutex
	runs   map[runKey]*run
	closed bool
	// applying counts the calls of Confirm at work on a turn.
	applying map[uuid.UUID]int
	wg       sync.WaitGroup
}

type runKey struct{ user, household uuid.UUID }

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Service{cfg: cfg, log: cfg.Log, timeout: runTimeout, runs: map[runKey]*run{}, applying: map[uuid.UUID]int{}}
}

func (s *Service) now() store.Time { return store.T(s.cfg.Now()) }

// publish tells the member's pages that the running answer went on or
// ended.
func (s *Service) publish(user uuid.UUID) {
	if s.cfg.Publisher != nil {
		s.cfg.Publisher.PublishUser(user, live.Event{Kind: live.AssistantChanged, UserID: user})
	}
}

// changed tells them that more than the running answer changed.
func (s *Service) changed(user uuid.UUID) {
	if s.cfg.Publisher != nil {
		s.cfg.Publisher.PublishUser(user, live.Event{Kind: live.AssistantChanged, UserID: user, Whole: true})
	}
}

func (s *Service) alive(ctx context.Context) error {
	if s.cfg.Alive == nil {
		return nil
	}
	ok, err := s.cfg.Alive(ctx)
	if err == nil && !ok {
		err = errGone
	}
	return err
}

// errGone ends the run of a member who was signed out or removed.
var errGone = errors.New("assistant: the member's session has ended")

// clean checks and normalises in.
func (in *SendInput) clean() error {
	errs := FieldErrors{}
	// Postgres stores no NUL characters.
	in.Text = strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(in.Text, "\uFFFD"), "\x00", ""))
	switch {
	case in.Text == "" && len(in.Attachments) == 0:
		errs["text"] = "form.error.required"
	case utf8.RuneCountInString(in.Text) > MaxText:
		errs["text"] = "form.error.tooLong"
	}
	if len(in.Refs) > MaxRefs {
		errs["refs"] = "form.error.tooMany"
	}
	var once []uuid.UUID
	for _, id := range in.Attachments {
		if !slices.Contains(once, id) {
			once = append(once, id)
		}
	}
	in.Attachments = once
	if len(in.Attachments) > MaxAttachments {
		errs["photos"] = "assistant.photo.tooMany"
	}
	if in.ID == uuid.Nil {
		in.ID = store.NewID()
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

// Send starts answering a message in the background and returns its turn.
// A message sent before returns its existing turn. It fails with
// FieldErrors, ErrBusy, ErrTooMany, ErrNoConversation, or ai.ErrDisabled
// when the assistant is off.
func (s *Service) Send(ctx context.Context, sc store.Scoped, user uuid.UUID, in SendInput) (Turn, error) {
	if err := in.clean(); err != nil {
		return Turn{}, err
	}
	key := runKey{user, sc.HouseholdID()}
	if t, err := s.turn(ctx, sc, user, in.ID); !errors.Is(err, ErrNotFound) {
		return t, err
	}
	m, err := s.cfg.Model(ctx, sc)
	if err != nil {
		return Turn{}, err
	}
	if in.Conversation == uuid.Nil && in.New {
		in.Conversation = store.NewID()
	}
	if in.Conversation == uuid.Nil {
		switch c, err := s.Latest(ctx, sc, user); {
		case errors.Is(err, ErrNoConversation):
			in.Conversation, in.New = store.NewID(), true
		case err != nil:
			return Turn{}, err
		default:
			in.Conversation = c.ID
		}
	}

	// The run is registered before its row exists and unregistered after
	// the row's last write, so a running row without a run was interrupted.
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.timeout)
	r := &run{s: s, sc: sc, key: key, cancel: cancel, done: make(chan struct{}),
		turn: Turn{ID: in.ID, Conversation: in.Conversation, Text: in.Text, Status: StatusRunning, CreatedAt: s.now().Time}}
	if have, err := s.register(r); err != nil {
		cancel()
		if have.ID == in.ID {
			return have, nil
		}
		return Turn{}, err
	}
	t, err := s.start(ctx, runCtx, r, m, in)
	if err != nil {
		s.unregister(r)
		if store.IsUniqueViolation(err) {
			// Sent twice at once, or the id belongs to someone else.
			return s.turn(ctx, sc, user, in.ID)
		}
		return Turn{}, err
	}
	s.changed(user)
	return t, nil
}

// start stores r's turn and starts its goroutine.
func (s *Service) start(ctx, runCtx context.Context, r *run, m ai.Model, in SendInput) (Turn, error) {
	if s.cfg.Allow != nil && !s.cfg.Allow(r.key.user) {
		return Turn{}, ErrTooMany
	}
	known, content, err := s.cfg.Resolve(ctx, in.Refs)
	if err != nil {
		return Turn{}, err
	}
	// The model sees this conversation only, and no more turns than are
	// ever replayed.
	prev, _, err := s.Turns(ctx, r.sc, r.key.user, in.Conversation, Page{Limit: replayTurns})
	if err != nil {
		return Turn{}, err
	}
	attached, err := s.Unsent(ctx, r.sc, r.key.user, in.Attachments)
	if err != nil {
		return Turn{}, err
	}
	if len(attached) < len(in.Attachments) {
		return Turn{}, errAttachmentGone
	}
	s.mu.Lock()
	r.turn.Refs, r.turn.Attachments = known, attached
	for _, ref := range in.Refs {
		if !slices.ContainsFunc(known, func(k Ref) bool { return k.Kind == ref.Kind && k.ID == ref.ID }) {
			r.turn.Steps = append(r.turn.Steps, Step{Tool: StepRef, Label: truncate(ref.Label, maxLabel), State: ai.StepFailed})
		}
	}
	t := r.turn.clone()
	s.mu.Unlock()
	if err := s.insert(ctx, r.sc, r.key.user, t, in.New); err != nil {
		return Turn{}, err
	}
	go r.work(runCtx, m, prev, content)
	return t, nil
}

// register adds r unless its member has a run, which it returns with
// ErrBusy.
func (s *Service) register(r *run) (Turn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Turn{}, errClosed
	}
	if have, ok := s.runs[r.key]; ok {
		return have.turn.clone(), ErrBusy
	}
	s.runs[r.key] = r
	s.wg.Add(1)
	return Turn{}, nil
}

func (s *Service) unregister(r *run) {
	r.cancel()
	s.mu.Lock()
	delete(s.runs, r.key)
	s.mu.Unlock()
	close(r.done)
	s.wg.Done()
}

// Running returns the member's running turn as it is now.
func (s *Service) Running(user, household uuid.UUID) (Turn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runKey{user, household}]
	if !ok {
		return Turn{}, false
	}
	return r.turn.clone(), true
}

// Page picks turns of a conversation: the latest Limit ones, of those
// before the turn Before if it is set. With Since they are that turn and
// all after it, however many; a Since that is not in the conversation is
// ignored.
type Page struct {
	Before uuid.UUID
	Since  uuid.UUID
	Limit  int
}

// Turns returns turns of a conversation, oldest first, with the running
// turn as it is now, and whether older ones were left out by p.Limit. A
// conversation that does not exist has none.
func (s *Service) Turns(ctx context.Context, sc store.Scoped, user, conversation uuid.UUID, p Page) (turns []Turn, older bool, err error) {
	out, older, err := s.list(ctx, sc, user, conversation, p)
	if err != nil {
		return nil, false, err
	}
	for i := range out {
		out[i], err = s.current(ctx, sc, user, out[i])
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil // the conversation was just deleted
		}
		if err != nil {
			return nil, false, err
		}
	}
	return out, older, nil
}

// turn returns one turn as it is now.
func (s *Service) turn(ctx context.Context, sc store.Scoped, user, id uuid.UUID) (Turn, error) {
	t, _, err := s.get(ctx, sc, user, id)
	if err != nil {
		return Turn{}, err
	}
	return s.current(ctx, sc, user, t)
}

// current brings a stored turn up to date with what this process is doing.
// What is stored as going on but is not going on here was interrupted by a
// restart.
func (s *Service) current(ctx context.Context, sc store.Scoped, user uuid.UUID, t Turn) (Turn, error) {
	for again := range 2 {
		if t.Status != StatusRunning && !slices.ContainsFunc(t.Actions, applying) {
			return t, nil
		}
		s.mu.Lock()
		if r, ok := s.runs[runKey{user, sc.HouseholdID()}]; ok && r.turn.ID == t.ID {
			t = r.turn.clone()
			s.mu.Unlock()
			return t, nil
		}
		busy := s.applying[t.ID] > 0
		s.mu.Unlock()
		if busy {
			return t, nil
		}
		if again == 0 {
			// It may have finished since t was read.
			var err error
			if t, _, err = s.get(ctx, sc, user, t.ID); err != nil {
				return t, err
			}
		}
	}
	if t.Status == StatusRunning {
		t.Status, t.ErrorCode = StatusFailed, ai.CodeInterrupted
		for i := range t.Steps {
			if t.Steps[i].State == ai.StepRunning {
				t.Steps[i].State = ai.StepFailed
			}
		}
	}
	for i := range t.Actions {
		if applying(t.Actions[i]) {
			t.Actions[i].State, t.Actions[i].ErrorCode = ActionFailed, CodeInterrupted
		}
	}
	return t, nil
}

func applying(a Action) bool { return a.State == ActionApplying }

// Stop ends the member's run in the conversation, if any, and waits for
// it. The reply so far and what the assistant already did stay.
func (s *Service) Stop(ctx context.Context, sc store.Scoped, user, conversation uuid.UUID) error {
	s.mu.Lock()
	r, ok := s.runs[runKey{user, sc.HouseholdID()}]
	if ok = ok && r.turn.Conversation == conversation; ok {
		r.stopped = true
		r.cancel()
	}
	s.mu.Unlock()
	if !ok {
		return nil
	}
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Delete deletes a conversation for good, and stops the run in it. It
// fails with ErrNoConversation.
func (s *Service) Delete(ctx context.Context, sc store.Scoped, user, conversation uuid.UUID) error {
	if err := s.Stop(ctx, sc, user, conversation); err != nil {
		return err
	}
	if err := s.deleteConversation(ctx, sc, user, conversation); err != nil {
		return err
	}
	s.changed(user)
	// A message sent in between would be answered for nobody.
	return s.Stop(ctx, sc, user, conversation)
}

// Confirm runs those of a turn's pending actions whose Action.ID is in
// actions, the ones the member was shown, and returns the turn with their
// outcomes: a failed action does not fail the call. Unknown and replaced
// ids, and actions that were decided before or are being decided by another
// call, are left alone; other pending actions stay pending. ErrBusy means
// the turn is still running.
func (s *Service) Confirm(ctx context.Context, sc store.Scoped, user, turn uuid.UUID, actions []string) (Turn, error) {
	if err := s.alive(ctx); err != nil {
		return Turn{}, err
	}
	s.mu.Lock()
	s.applying[turn]++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.applying[turn]--; s.applying[turn] == 0 {
			delete(s.applying, turn)
		}
		s.mu.Unlock()
		s.changed(user)
	}()

	t, claimed, err := s.decide(ctx, sc, user, turn, actions, ActionApplying)
	if err != nil || len(claimed) == 0 {
		return t, err
	}
	s.changed(user)

	// The member decided: a closed tab does not stop half of it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), confirmTimeout)
	defer cancel()
	s.apply(ctx, claimed)
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer wcancel()
	return s.saveOutcomes(wctx, sc, user, t, claimed)
}

// apply runs the claimed actions and records their outcomes in them.
func (s *Service) apply(ctx context.Context, claimed []Action) {
	fail := func(a *Action, err error) {
		a.State = ActionFailed
		switch {
		case errors.Is(err, ErrStale):
			a.ErrorCode = CodeStale
		case ctx.Err() != nil:
			a.ErrorCode = CodeInterrupted
		default:
			a.ErrorCode, a.Error = CodeRejected, err.Error()
		}
	}
	box, err := s.cfg.Open(ctx)
	if err != nil {
		s.log.ErrorContext(ctx, "open assistant tools", slog.Any("err", err))
		for i := range claimed {
			claimed[i].State, claimed[i].ErrorCode = ActionFailed, CodeRejected
		}
		return
	}
	defer box.Close()
	// Every action is checked before any runs: the member saw them
	// together, and one may change what another was shown with.
	for i := range claimed {
		if err := box.Check(ctx, claimed[i]); err != nil {
			fail(&claimed[i], err)
		}
	}
	for i := range claimed {
		a := &claimed[i]
		if a.State != ActionApplying {
			continue
		}
		if err := box.Apply(ctx, *a); err != nil {
			fail(a, err)
			continue
		}
		a.State = ActionDone
	}
}

// Dismiss drops those of a turn's pending actions whose Action.ID is in
// actions and returns the turn. It leaves the same actions alone as
// Confirm.
func (s *Service) Dismiss(ctx context.Context, sc store.Scoped, user, turn uuid.UUID, actions []string) (Turn, error) {
	t, dismissed, err := s.decide(ctx, sc, user, turn, actions, ActionDismissed)
	if err == nil && len(dismissed) > 0 {
		s.changed(user)
	}
	return t, err
}

// swapTries bounds how often a change to a turn's actions starts over
// because another one came first.
const swapTries = 20

// decide moves the pending actions with the given ids to state and returns
// the turn and those actions. Of several callers at once only one gets an
// action.
func (s *Service) decide(ctx context.Context, sc store.Scoped, user, turn uuid.UUID, ids []string, state ActionState) (Turn, []Action, error) {
	if r, ok := s.Running(user, sc.HouseholdID()); ok && r.ID == turn {
		return Turn{}, nil, ErrBusy
	}
	for range swapTries {
		t, stored, err := s.get(ctx, sc, user, turn)
		if err != nil {
			return Turn{}, nil, err
		}
		var decided []Action
		for i := range t.Actions {
			if a := &t.Actions[i]; a.State == ActionPending && slices.Contains(ids, a.ID) {
				a.State = state
				decided = append(decided, *a)
			}
		}
		if len(decided) == 0 {
			t, err = s.current(ctx, sc, user, t)
			return t, nil, err
		}
		ok, err := s.swapActions(ctx, sc, user, t, stored)
		if err != nil {
			return Turn{}, nil, err
		}
		if ok {
			return t, decided, nil
		}
	}
	return Turn{}, nil, errContended
}

var errContended = errors.New("assistant: the actions keep changing")

// saveOutcomes stores what became of the claimed actions of t, next to
// what other calls decide meanwhile, and returns the turn.
func (s *Service) saveOutcomes(ctx context.Context, sc store.Scoped, user uuid.UUID, t Turn, claimed []Action) (Turn, error) {
	merge := func(t *Turn) {
		for i := range t.Actions {
			if j := slices.IndexFunc(claimed, func(a Action) bool { return a.ID == t.Actions[i].ID }); j >= 0 {
				t.Actions[i] = claimed[j]
			}
		}
	}
	for range swapTries {
		now, stored, err := s.get(ctx, sc, user, t.ID)
		if errors.Is(err, ErrNotFound) {
			// The member deleted the conversation meanwhile.
			merge(&t)
			return t, nil
		}
		if err != nil {
			return Turn{}, err
		}
		merge(&now)
		if ok, err := s.swapActions(ctx, sc, user, now, stored); err != nil || ok {
			return now, err
		}
	}
	return Turn{}, errContended
}

// Close cancels every run, waits for them to record that they were
// interrupted, and refuses new ones.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	for _, r := range s.runs {
		r.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}
