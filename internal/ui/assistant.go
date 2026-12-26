package ui

import (
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// AssistantPath is the list of the member's chats, and the prefix of the
// assistant's routes.
const AssistantPath = "/assistant"

const (
	// ChatNewPath starts a chat.
	ChatNewPath = AssistantPath + "/new"
	// ChatCurrentPath leads to the latest chat, or to a new one. Pages link
	// there because devices keep copies of them, which name no chat.
	ChatCurrentPath = AssistantPath + "/current"
	// ChatPath is the prefix of the chats' pages.
	ChatPath = AssistantPath + "/chats"
)

// ChatHref is a chat's page.
func ChatHref(id string) string { return ChatPath + "/" + id }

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
	// Sites is set when the household searches recipe sites.
	Sites bool
	// InHeader is set when the page has the button in its own header.
	InHeader bool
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

// AssistantHref is the current chat's page with ref in the next message.
func AssistantHref(ref *RefView) string {
	if ref == nil {
		return ChatCurrentPath
	}
	return ChatCurrentPath + "?ref=" + ref.Kind + ":" + ref.ID
}

// ChatLink is a chat in the list, or one that is pointed to.
type ChatLink struct {
	ID    string
	Title string
	// When is the time or day of its last message.
	When string
	// Open marks the chat beside the list; Running one being answered.
	Open    bool
	Running bool
}

// ChatListView is the list of the member's chats.
type ChatListView struct {
	Chats []ChatLink
	// Open is the id of the chat beside the list, if any.
	Open string
	// More is how many chats to ask for to see further ones, 0 when these
	// are all.
	More int
	// Closed lists chats that can only be deleted: the assistant is off.
	Closed bool
}

// ChatMoreView leads to a chat's older messages, if there are any.
type ChatMoreView struct {
	Chat string
	// Before is the turn they come before, empty for none.
	Before string
}

// Href is the page of the older messages.
func (v ChatMoreView) Href() string { return ChatHref(v.Chat) + "?before=" + v.Before }

// ChatDeleteView asks before deleting a chat.
type ChatDeleteView struct {
	ID    string
	Title string
	// Running is set while the assistant answers in it.
	Running bool
	// From is the chat whose page asks, which is shown again unless it is
	// the deleted one.
	From string
}

// chatReturnHref is where asking about a chat leads back to: the chat from,
// or the list.
func chatReturnHref(from string) string {
	if from == "" {
		return AssistantPath
	}
	return ChatHref(from)
}

func chatDeleteHref(id, from string) string {
	if from == "" {
		return ChatHref(id) + "/delete"
	}
	return ChatHref(id) + "/delete?from=" + from
}

// chatListHref is the same page with more chats in the list.
func chatListHref(v ChatListView) string {
	return chatReturnHref(v.Open) + "?chats=" + itoa(v.More)
}

// AssistantPageView is the page of a chat, with the list of all beside it.
type AssistantPageView struct {
	// Chat is its id, made for it when it is New: not started yet.
	Chat string
	New  bool
	// Home is set on the list's own page: phones show only the list, wider
	// screens a new chat beside it.
	Home bool
	// Older is set on a page of older messages, which has no form.
	Older bool
	List  ChatListView
	// Limit is how many chats List was asked for.
	Limit int
	More  ChatMoreView
	Log   AssistantLogView
	// Elsewhere is the other chat being answered, if any.
	Elsewhere *ChatLink
	Form      Form
	// Current is the reference the page was opened with.
	Current *RefView
	// Sites is set when the household searches recipe sites.
	Sites bool
	// Waiting is set while an answer comes in and the page reloads itself
	// without JavaScript. Refused is set when the page answers a message
	// that was not taken.
	Waiting bool
	Refused bool
	// Refs are the references to offer as checked boxes.
	Refs []RefView
	// Photos are those of a message that was not taken, as checked boxes.
	Photos []SentPhoto
}

// assistantPost sends a message. A lost answer is asked for again for some
// 15 seconds; assistant.js ends that when the conversation shows the message.
const assistantPost = "@post('/assistant/messages', {contentType: 'form', retryMaxCount: 4, requestCancellation: el.sending ?? 'auto'})"

// AssistantLogView is a conversation, or its latest part.
type AssistantLogView struct {
	// Chat is its id, empty when there is none yet.
	Chat string
	// Gone is set when it was deleted.
	Gone  bool
	Turns []AssistantTurnView
	// Running is the id of the turn being answered, if any.
	Running string
}

// AssistantTurnView is one message and its answer.
type AssistantTurnView struct {
	ID   string
	Text string
	Refs []RefView
	// SentPhotos are the photos in the message; Photos below were found.
	SentPhotos []SentPhoto
	Running    bool
	Reply      []ReplyBlock
	// Steps are what the assistant did; Lookups what it only read, listed
	// apart once the turn is over.
	Steps   []AssistantStep
	Lookups []AssistantStep
	Actions []AssistantAction
	// Photos are what photo searches found, one entry per recipe.
	Photos []AssistantPhotos
	// Pending is set while actions wait for the member; Danger when one of
	// them deletes.
	Pending bool
	Danger  bool
	Stopped bool
	Failure *AssistantFailure
}

// SentPhoto is a photo in a message of the member. Width and Height are
// those of its full size.
type SentPhoto struct {
	ID            string
	Width, Height int
}

// Sizes of a SentPhoto.
const (
	PhotoFull  = "full"
	PhotoThumb = "thumb"
)

// Src is the photo's address in a size, for its member only.
func (p SentPhoto) Src(size string) string { return AssistantPath + "/photos/" + p.ID + "/" + size }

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

// AssistantPhotos are the photos found for a recipe, for the member to
// choose from.
type AssistantPhotos struct {
	// ID is unique on the page.
	ID         string
	Recipe     string
	RecipeHref string
	// Current is the photo the recipe has, or "". It goes with the choice,
	// which is refused when it has changed since the member was shown it.
	Current string
	// Chosen is the one the member took. Photos are the others then.
	Chosen *AssistantPhoto
	Photos []AssistantPhoto
	// Gone is set when the recipe does not exist any more, Expired when
	// photos can't be shown any more.
	Gone, Expired bool
}

// AssistantPhoto is a photo that was found.
type AssistantPhoto struct {
	// Value names it in the form.
	Value string
	// Src is its preview through mise, or "" when it has expired.
	Src    string
	Title  string
	Credit CreditView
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
	// Whole changes are shown in full, however long.
	Whole bool
}

// changeLines is how many lines of a change show before the rest folds.
const changeLines = 6

// foldedLines splits lines into those shown and those folded away. A web
// address is never folded, nor is a Whole change: seeing it is the point of
// confirming.
func (c AssistantChange) foldedLines(lines []string) (shown, folded []string) {
	if c.Address || c.Whole || len(lines) <= changeLines+1 ||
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
	case "instructions":
		return InstructionsPath
	}
	return ""
}

// maxCreditTitle is how much of a photo's title its credit shows; the page
// it links to has all of it.
const maxCreditTitle = 48

func clipTitle(s string) string {
	r := []rune(s)
	if len(r) <= maxCreditTitle {
		return s
	}
	cut := string(r[:maxCreditTitle-1])
	// At a word, unless that leaves too little.
	if i := strings.LastIndexByte(cut, ' '); i > len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.-–") + "…"
}
