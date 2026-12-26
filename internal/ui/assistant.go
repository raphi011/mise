package ui

import (
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// AssistantPath is the chat assistant's page, and the prefix of its routes.
const AssistantPath = "/assistant"

// Reference kinds, as RefView.Kind (assistant.RefKind).
const (
	RefKindRecipe = "recipe"
	RefKindList   = "list"
	RefKindPlan   = "plan"
	RefKindImport = "import"
)

// AssistantWidget is the assistant's button and panel, on the pages of a
// household that has turned it on. It never holds any of the conversation:
// devices keep copies of pages, and the chat only comes over the stream.
type AssistantWidget struct {
	// Current is what the page shows, which messages refer to unless the
	// member removes it.
	Current *RefView
	// OnPage is set on the assistant's own page, which has no widget.
	OnPage bool
}

// RefView is a reference to a recipe, a list or a part of the plan.
type RefView struct {
	Kind  string
	ID    string
	Label string
	// Href is empty for what has no page.
	Href string
}

// Value is the reference as forms send it. The label tells what a message
// meant when the reference no longer exists.
func (r RefView) Value() string { return r.Kind + ":" + r.ID + ":" + r.Label }

// AssistantHref is the assistant's page with refs in the next message.
func AssistantHref(ref *RefView) string {
	if ref == nil {
		return AssistantPath
	}
	return AssistantPath + "?ref=" + ref.Kind + ":" + ref.ID
}

// AssistantPageView is the assistant's page.
type AssistantPageView struct {
	// Off is set when the household has not turned the assistant on; Admin
	// links to the settings that do.
	Off   bool
	Admin bool
	Log   AssistantLogView
	Form  Form
	// Current is the reference the page was opened with.
	Current *RefView
	// Waiting is set while an answer comes in and the page reloads itself
	// without JavaScript. Refused is set when the page answers a message
	// that was not taken.
	Waiting bool
	Refused bool
	// Refs are the references to offer as checked boxes.
	Refs []RefView
}

// assistantPost sends a message. A lost answer is asked for again for some
// 15 seconds; assistant.js ends that when the conversation shows the message.
const assistantPost = "@post('/assistant/messages', {contentType: 'form', retryMaxCount: 4, requestCancellation: el.sending ?? 'auto'})"

// AssistantLogView is the conversation.
type AssistantLogView struct {
	Turns []AssistantTurnView
	// Running is the id of the turn being answered, if any.
	Running string
}

// AssistantTurnView is one message and its answer.
type AssistantTurnView struct {
	ID      string
	Text    string
	Refs    []RefView
	Running bool
	Reply   []ReplyBlock
	// Steps are what the assistant did; Lookups what it only read, listed
	// apart once the turn is over.
	Steps   []AssistantStep
	Lookups []AssistantStep
	Actions []AssistantAction
	// Pending is set while actions wait for the member; Danger when one of
	// them deletes.
	Pending bool
	Danger  bool
	Stopped bool
	Failure *AssistantFailure
}

// AssistantFailure is why an answer broke off, worded for the viewer.
type AssistantFailure struct {
	Text string
	// Detail is the provider's message.
	Detail string
}

// AssistantStep is a tool the assistant used. State is StepRunning,
// StepDone or StepFailed.
type AssistantStep struct {
	Text  string
	Label string
	Href  string
	// Before is what the step replaced.
	Before string
	State  string
}

// Action states, as AssistantAction.State.
const (
	ActionPending   = "pending"
	ActionApplying  = "applying"
	ActionDone      = "done"
	ActionFailed    = "failed"
	ActionDismissed = "dismissed"
)

// AssistantAction is a change that waits for, or got, the member's
// decision.
type AssistantAction struct {
	ID      string
	Title   string
	Label   string
	Href    string
	State   string
	Changes []AssistantChange
	// Recipes is how many recipes the change reaches through a shared item.
	Recipes int
	// Error says why a failed action failed.
	Error string
}

// AssistantChange is one field of an action, before and after, as lines.
type AssistantChange struct {
	Label  string
	Before []string
	After  []string
	// Address is set for web addresses, which always show in full.
	Address bool
}

// changeLines is how many lines of a change show before the rest folds.
const changeLines = 6

// foldedLines splits lines into those shown and those folded away. A web
// address is never folded: seeing it is the point of confirming.
func (c AssistantChange) foldedLines(lines []string) (shown, folded []string) {
	if c.Address || len(lines) <= changeLines+1 ||
		slices.ContainsFunc(lines[changeLines:], func(l string) bool { return strings.Contains(l, "://") }) {
		return lines, nil
	}
	return lines[:changeLines], lines[changeLines:]
}

// ---- Replies ----

// ReplyBlock is a paragraph or list of a reply.
type ReplyBlock struct {
	// List is "", "ul" or "ol"; Start is an ol's first number.
	List  string
	Start int
	// Lines are a paragraph's lines or a list's items.
	Lines [][]ReplySpan
}

// ReplySpan is a run of text in a reply. Href is only ever an address in
// mise.
type ReplySpan struct {
	Text string
	Bold bool
	Href string
}

var (
	replyBullet = regexp.MustCompile(`^\s*[-*•]\s+(.*)$`)
	replyNumber = regexp.MustCompile(`^\s*(\d{1,4})[.)]\s+(.*)$`)
	replyHead   = regexp.MustCompile(`^\s*#{1,6}\s+(.*)$`)
	// replyLink is a link, or an image when it starts with "!".
	replyLink     = regexp.MustCompile(`!?\[([^\[\]\n]+)\]\(([^()\s]*)\)`)
	replyBoldLink = regexp.MustCompile(`\[\*\*([^*\[\]\n]+)\*\*\]\(([^()\s]*)\)`)
	// replyOpenLink is a link at the end of a text that is still coming.
	replyOpenLink = regexp.MustCompile(`!?\[([^\[\]\n]*)(?:\]?|\]\([^()\s]*)$`)
)

// ParseReply reads the small Markdown the assistant writes: paragraphs,
// lists, **bold** and links to things in mise. The text comes from a model
// and is not trusted: whatever else it holds, HTML and addresses included,
// stays plain text for the page to escape. partial is set while more of the
// text is coming, so half-written marks don't flicker.
func ParseReply(text string, partial bool) []ReplyBlock {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if partial {
		text = replyOpenLink.ReplaceAllString(text, "$1")
	}
	text = replyBoldLink.ReplaceAllString(text, "**[$1]($2)**")
	lines := strings.Split(text, "\n")
	var out []ReplyBlock
	gap := true // the next paragraph line starts a block
	add := func(list string, start int, line string, partial bool) {
		last := len(out) - 1
		// Items stay in one list across the empty lines models put between
		// them.
		if last < 0 || out[last].List != list || (gap && list == "") {
			out = append(out, ReplyBlock{List: list, Start: start})
			last++
		}
		out[last].Lines = append(out[last].Lines, replySpans(line, partial))
		gap = false
	}
	for i, line := range lines {
		partial := partial && i == len(lines)-1
		if strings.TrimSpace(line) == "" {
			gap = true
			continue
		}
		if m := replyNumber.FindStringSubmatch(line); m != nil {
			start := 0
			for _, d := range m[1] {
				start = start*10 + int(d-'0')
			}
			add("ol", start, m[2], partial)
			continue
		}
		if m := replyBullet.FindStringSubmatch(line); m != nil {
			add("ul", 0, m[1], partial)
			continue
		}
		if m := replyHead.FindStringSubmatch(line); m != nil {
			gap = true
			add("", 0, "**"+strings.ReplaceAll(m[1], "**", "")+"**", false)
			gap = true
			continue
		}
		add("", 0, strings.TrimSpace(line), partial)
	}
	return out
}

// replySpans splits a line into bold and plain runs, and those into links
// and text.
func replySpans(line string, partial bool) []ReplySpan {
	parts := strings.Split(line, "**")
	if len(parts)%2 == 0 && !partial {
		// The last ** has no partner: it is text.
		n := len(parts)
		parts = append(parts[:n-2], parts[n-2]+"**"+parts[n-1])
	}
	if partial {
		// Half of a ** to come.
		n := len(parts) - 1
		parts[n] = strings.TrimSuffix(parts[n], "*")
	}
	var out []ReplySpan
	for i, p := range parts {
		out = append(out, linkSpans(p, i%2 == 1)...)
	}
	return out
}

func linkSpans(text string, bold bool) []ReplySpan {
	var out []ReplySpan
	add := func(text, href string) {
		if text == "" {
			return
		}
		if n := len(out) - 1; n >= 0 && href == "" && out[n].Href == "" {
			out[n].Text += text
			return
		}
		out = append(out, ReplySpan{Text: text, Bold: bold, Href: href})
	}
	at := 0
	for _, m := range replyLink.FindAllStringSubmatchIndex(text, -1) {
		add(text[at:m[0]], "")
		at = m[1]
		label, target := text[m[2]:m[3]], text[m[4]:m[5]]
		href, ours := miseHref(target)
		switch {
		case text[m[0]] == '!':
			add(label, "")
		case ours:
			add(label, href)
		case target != label:
			// Where it leads is for the member to see and judge.
			add(label+" ("+target+")", "")
		default:
			add(label, "")
		}
	}
	add(text[at:], "")
	return out
}

// miseHref is the page a mise: address stands for. ours reports whether it
// is one at all; href is empty when it leads nowhere.
func miseHref(target string) (href string, ours bool) {
	rest, ours := strings.CutPrefix(target, "mise:")
	if !ours {
		return "", false
	}
	kind, id, _ := strings.Cut(rest, "/")
	u, err := uuid.Parse(id)
	if err != nil || len(id) != 36 {
		return "", true
	}
	return RefHref(kind, u.String()), true
}

// RefHref is the page of what a reference points to, or empty.
func RefHref(kind, id string) string {
	switch kind {
	case RefKindRecipe:
		return RecipeHref(id)
	case RefKindList:
		return ListTab{ID: id}.Href()
	case RefKindImport:
		return ImportHref(id)
	case RefKindPlan, "meal":
		return "/plan"
	}
	return ""
}
