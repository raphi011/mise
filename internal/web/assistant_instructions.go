package web

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
)

const toolInstructions = "update_instructions"

// instructionsTool changes the standing instructions of the member who is
// chatting. They steer every later answer, and text the model has read
// could try to plant something in them, so it never runs without their
// confirmation. It is not one of the MCP server's tools, and nothing in its
// input names a member.
var instructionsTool = assistant.ToolDef{
	Tool: ai.Tool{
		Name: toolInstructions,
		Description: "Propose a change to the member's own standing instructions, which you get with every message. The member confirms it first. " +
			"One call per answer, with everything in it.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"add": map[string]any{"type": "string", "description": "short text to add, in the member's words and language, such as \"I don't like coriander.\"; " +
					"it goes to the end, or in the place of remove"},
				"remove": map[string]any{"type": "string", "description": "text to take out, exactly as it stands in the instructions; what is left must still make sense"},
			},
			"additionalProperties": false,
		},
	},
	Destructive: true,
}

type instructionsIn struct {
	Add    string `json:"add"`
	Remove string `json:"remove"`
}

// instructionsEdit returns the member's instructions as they are and as
// the call would leave them.
func (s *Server) instructionsEdit(ctx context.Context, sc store.Scoped, in json.RawMessage) (before, after string, err error) {
	var v instructionsIn
	if err := decodeInput(in, &v); err != nil {
		return "", "", err
	}
	if before, err = s.assistant.Instructions(ctx, sc, ctxIdentity(ctx).UserID); err != nil {
		return "", "", err
	}
	after, err = assistant.InstructionsEdit{Remove: v.Remove, Add: v.Add}.Apply(before)
	return before, after, err
}

func (s *Server) previewInstructions(ctx context.Context, sc store.Scoped, in json.RawMessage) (assistant.Action, error) {
	before, after, err := s.instructionsEdit(ctx, sc, in)
	if err != nil {
		return assistant.Action{}, err
	}
	if before == after {
		return assistant.Action{}, noChange("The instructions say this already; nothing would change.")
	}
	was, is := changedLines(before, after)
	return assistant.Action{
		Target:  assistant.Ref{Kind: assistant.RefInstructions, Label: i18n.T(ctx, "instructions.title")},
		Changes: []assistant.Change{{Field: changeInstructions, Before: was, After: is}},
		Guard:   fingerprint(before),
	}, nil
}

// applyInstructions makes a confirmed change, unless the text is no longer
// the one it was shown with.
func (s *Server) applyInstructions(ctx context.Context, a assistant.Action) error {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return err
	}
	now, err := s.assistant.Instructions(ctx, sc, ctxIdentity(ctx).UserID)
	if err != nil {
		return err
	}
	if fingerprint(now) != a.Guard {
		return assistant.ErrStale
	}
	before, after, err := s.instructionsEdit(ctx, sc, a.Input)
	if err != nil {
		return err
	}
	if before != now {
		return assistant.ErrStale
	}
	return s.assistant.SwapInstructions(ctx, sc, ctxIdentity(ctx).UserID, now, after)
}

// repeatsPrivate lists the texts of a call that repeat the member's
// instructions, although their message does not have those words, and that
// others would get to see: in what the call writes, or as a search on other
// websites.
func (b *toolbox) repeatsPrivate(name string, in json.RawMessage, userTexts []string) []string {
	if b.private == "" || name == toolInstructions || b.readOnly[name] && name != toolSearchWeb && name != toolSearchPhotos {
		return nil
	}
	var message string
	if len(userTexts) > 0 {
		message = userTexts[0]
	}
	var v any
	if json.Unmarshal(in, &v) != nil {
		return nil // the call itself reports it
	}
	return assistant.RepeatsPrivate(b.private, message, inputTexts(v, foodField[name], nil))
}

// foodField is the field of a tool that names an item. Those of recipes are
// the texts of their ingredients.
var foodField = map[string]string{"add_to_shopping_list": "text", "update_entry": "name"}

// inputTexts appends the texts in a tool's input to out, without ids. food
// is the field at this level that names food.
func inputTexts(v any, food string, out []assistant.WrittenText) []assistant.WrittenText {
	switch v := v.(type) {
	case string:
		if uuid.Validate(v) != nil {
			out = append(out, assistant.WrittenText{Text: v})
		}
	case []any:
		for _, e := range v {
			out = inputTexts(e, food, out)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			below := ""
			if k == "ingredients" {
				below = "text"
			}
			from := len(out)
			out = inputTexts(v[k], below, out)
			if _, ok := v[k].(string); ok && k == food && len(out) > from {
				out[from].Food = true
			}
		}
	}
	return out
}

// changedLines returns the lines of two texts between those they start and
// end with in common.
func changedLines(before, after string) (was, is string) {
	a, b := textLines(before), textLines(after)
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	return strings.Join(a, "\n"), strings.Join(b, "\n")
}
