package ai

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"
)

// anthropicModel talks to the Anthropic Messages API: adaptive thinking at
// the model's default effort, tool_choice auto (current models reject
// forced tool use), and the server-side refusal fallback.
type anthropicModel struct {
	client anthropic.Client
	model  string
}

func newAnthropic(c Connection, baseURL string, hc *http.Client) *anthropicModel {
	opts := []option.RequestOption{
		// The household's key only: never ANTHROPIC_API_KEY, profiles or a
		// base URL from the server's environment.
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(c.APIKey),
		option.WithHTTPClient(hc),
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return &anthropicModel{client: anthropic.NewClient(opts...), model: c.Model}
}

func (m *anthropicModel) Test(ctx context.Context) error {
	_, err := m.Chat(ctx, testRequest)
	return err
}

func (m *anthropicModel) Chat(ctx context.Context, req Request) (Response, error) {
	params := anthropic.BetaMessageNewParams{
		Model:      m.model,
		MaxTokens:  int64(req.MaxTokens),
		Messages:   m.messages(req.Messages),
		Thinking:   anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{}},
		ToolChoice: anthropic.BetaToolChoiceUnionParam{OfAuto: &anthropic.BetaToolChoiceAutoParam{}},
		Fallbacks:  anthropic.BetaFallbacksParamOfDefault(),
		Betas:      []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	}
	if req.System != "" {
		params.System = []anthropic.BetaTextBlockParam{{Text: req.System}}
	}
	for _, t := range req.Tools {
		tool := &anthropic.BetaToolParam{Name: t.Name, Description: anthropic.String(t.Description), InputSchema: inputSchema(t)}
		if t.strict() {
			tool.Strict = anthropic.Bool(true)
		}
		params.Tools = append(params.Tools, anthropic.BetaToolUnionParam{OfTool: tool})
	}
	if req.Cache {
		// The messages of a new turn don't continue the last one's, so what
		// stays the same (tools, system prompt) is cached by itself too.
		if len(params.System) > 0 {
			params.System[0].CacheControl = anthropic.NewBetaCacheControlEphemeralParam()
		}
		params.CacheControl = anthropic.NewBetaCacheControlEphemeralParam()
	}
	if len(params.Tools) == 0 {
		params.ToolChoice = anthropic.BetaToolChoiceUnionParam{}
	}
	var msg *anthropic.BetaMessage
	var text string
	var err error
	if req.OnText != nil {
		msg, text, err = m.stream(ctx, params, req.OnText)
	} else if msg, err = m.client.Beta.Messages.New(ctx, params); err == nil {
		text = blockText(msg.Content)
	}
	if err != nil {
		if pe := (*ProviderError)(nil); errors.As(err, &pe) {
			return Response{}, err
		}
		var apiErr *anthropic.Error
		if errors.As(err, &apiErr) {
			return Response{}, providerError(ctx, err, m.model, apiErr.StatusCode, apiErr.Message)
		}
		return Response{}, providerError(ctx, err, m.model, 0, "")
	}
	msg.Content = afterFallback(msg.Content)
	out := Response{
		Message: Message{Role: RoleAssistant, Text: text, raw: msg.ToParam()},
		Usage: Usage{
			InputTokens:  int(msg.Usage.InputTokens + msg.Usage.CacheCreationInputTokens + msg.Usage.CacheReadInputTokens),
			OutputTokens: int(msg.Usage.OutputTokens),
		},
	}
	for _, b := range msg.Content {
		if b.Type == "tool_use" {
			out.Message.ToolCalls = append(out.Message.ToolCalls, ToolCall{ID: b.ID, Name: b.Name, Input: b.Input})
		}
	}
	switch msg.StopReason {
	case anthropic.BetaStopReasonToolUse:
		out.Stop = StopToolUse
	case anthropic.BetaStopReasonMaxTokens, anthropic.BetaStopReasonModelContextWindowExceeded:
		out.Stop = StopMaxTokens
	case anthropic.BetaStopReasonRefusal:
		out.Stop = StopRefusal
	default:
		out.Stop = StopEnd
	}
	return out, nil
}

// inputSchema is the tool's schema in the SDK's form. Whole schemas go
// through as one value: the SDK writes extra fields in random order, which
// would change the prompt from call to call and defeat caching.
func inputSchema(t Tool) anthropic.BetaToolInputSchemaParam {
	s := t.schema()
	if !t.strict() {
		return param.Override[anthropic.BetaToolInputSchemaParam](s)
	}
	return anthropic.BetaToolInputSchemaParam{
		Properties:  s["properties"],
		Required:    s["required"].([]string),
		ExtraFields: map[string]any{"additionalProperties": false},
	}
}

func blockText(blocks []anthropic.BetaContentBlockUnion) string {
	var text []string
	for _, b := range blocks {
		if b.Type == "text" {
			text = append(text, b.Text)
		}
	}
	return strings.Join(text, "\n")
}

// stream sends the request as a stream, passing text on as it arrives,
// and returns the whole message and its text.
func (m *anthropicModel) stream(ctx context.Context, params anthropic.BetaMessageNewParams, onText func(string)) (*anthropic.BetaMessage, string, error) {
	st := m.client.Beta.Messages.NewStreaming(ctx, params)
	defer func() { _ = st.Close() }()
	var msg anthropic.BetaMessage
	var text strings.Builder
	// sep goes between text blocks. A fallback model picks up the first
	// model's text where it stopped, so nothing goes between those.
	sep, done := "", false
	emit := func(s string) {
		if s == "" {
			return
		}
		if text.Len() > 0 {
			s = sep + s
		}
		sep = ""
		text.WriteString(s)
		onText(s)
	}
	for st.Next() {
		ev := st.Current()
		if err := msg.Accumulate(ev); err != nil {
			return nil, "", &ProviderError{Message: err.Error()}
		}
		switch ev.Type {
		case "content_block_start":
			switch ev.ContentBlock.Type {
			case "text":
				emit(ev.ContentBlock.Text)
			case "fallback":
				sep = ""
			}
		case "content_block_delta":
			if ev.Delta.Type == "text_delta" {
				emit(ev.Delta.Text)
			}
		case "content_block_stop":
			if int(ev.Index) < len(msg.Content) && msg.Content[ev.Index].Type == "text" {
				sep = "\n"
			}
		case "message_stop":
			done = true
		}
	}
	if err := st.Err(); err != nil {
		return nil, "", err
	}
	if !done {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", errStreamCut
	}
	return &msg, text.String(), nil
}

// afterFallback drops what a model that declined partway through a stream
// left behind and must not be run or sent back: its tool calls and
// thinking. Its text and the fallback blocks stay where they are. Without
// a fallback, or when the whole answer came after it, nothing changes.
func afterFallback(blocks []anthropic.BetaContentBlockUnion) []anthropic.BetaContentBlockUnion {
	last := -1
	for i, b := range blocks {
		if b.Type == "fallback" {
			last = i
		}
	}
	out := make([]anthropic.BetaContentBlockUnion, 0, len(blocks))
	for i, b := range blocks {
		if i < last {
			switch b.Type {
			case "tool_use", "thinking", "redacted_thinking", "connector_text":
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

// messages converts the conversation. Assistant turns that came from this
// client are replayed unchanged, thinking blocks included.
func (m *anthropicModel) messages(in []Message) []anthropic.BetaMessageParam {
	out := make([]anthropic.BetaMessageParam, 0, len(in))
	for _, msg := range in {
		if raw, ok := msg.raw.(anthropic.BetaMessageParam); ok {
			out = append(out, raw)
			continue
		}
		var blocks []anthropic.BetaContentBlockParamUnion
		for _, r := range msg.ToolResults {
			blocks = append(blocks, anthropic.NewBetaToolResultBlock(r.CallID, r.Content, r.IsError))
		}
		for _, img := range msg.Images {
			blocks = append(blocks, anthropic.NewBetaImageBlock(anthropic.BetaBase64ImageSourceParam{
				Data: base64.StdEncoding.EncodeToString(img.JPEG), MediaType: anthropic.BetaBase64ImageSourceMediaTypeImageJPEG}))
		}
		if msg.Text != "" {
			blocks = append(blocks, anthropic.NewBetaTextBlock(msg.Text))
		}
		for _, c := range msg.ToolCalls {
			blocks = append(blocks, anthropic.NewBetaToolUseBlock(c.ID, c.Input, c.Name))
		}
		if msg.Role == RoleAssistant {
			out = append(out, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}})
		} else {
			out = append(out, anthropic.NewBetaUserMessage(blocks...))
		}
	}
	return out
}
