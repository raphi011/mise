package ai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
)

// openAIModel talks to an OpenAI-compatible chat completions endpoint
// (OpenAI itself, other hosted servers, or Ollama).
type openAIModel struct {
	chat  openai.ChatCompletionService
	model string
	// legacyMaxTokens: OpenAI wants max_completion_tokens; Ollama and most
	// other servers read max_tokens.
	legacyMaxTokens bool
	// noUsage is set once the server has refused stream_options.
	noUsage atomic.Bool
}

func newOpenAI(c Connection, hc *http.Client) *openAIModel {
	// The service is built from explicit options only: openai.NewClient
	// would add OPENAI_* variables from the server's environment.
	opts := []option.RequestOption{
		option.WithHTTPClient(hc),
		option.WithBaseURL(c.Endpoint + "/"),
	}
	if c.APIKey != "" {
		opts = append(opts, option.WithAPIKey(c.APIKey))
	}
	return &openAIModel{
		chat:            openai.NewChatCompletionService(opts...),
		model:           c.Model,
		legacyMaxTokens: c.Provider == ProviderOllama,
	}
}

func (m *openAIModel) Test(ctx context.Context) error {
	_, err := m.Chat(ctx, testRequest)
	return err
}

func (m *openAIModel) Chat(ctx context.Context, req Request) (Response, error) {
	params := openai.ChatCompletionNewParams{
		Model:    m.model,
		Messages: m.messages(req),
	}
	if m.legacyMaxTokens {
		params.MaxTokens = openai.Int(int64(req.MaxTokens))
	} else {
		params.MaxCompletionTokens = openai.Int(int64(req.MaxTokens))
	}
	for _, t := range req.Tools {
		params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name:        t.Name,
			Description: openai.String(t.Description),
			Parameters:  shared.FunctionParameters(t.schema()),
			Strict:      openai.Bool(t.strict()),
		}))
	}
	if len(params.Tools) > 0 {
		params.ToolChoice = openai.ChatCompletionToolChoiceOptionUnionParam{OfAuto: openai.String("auto")}
	}
	if req.OnText != nil {
		return m.stream(ctx, params, req.OnText)
	}
	res, err := m.chat.New(ctx, params)
	if err != nil {
		var apiErr *openai.Error
		if errors.As(err, &apiErr) {
			return Response{}, providerError(ctx, err, m.model, apiErr.StatusCode, apiErr.Message)
		}
		return Response{}, providerError(ctx, err, m.model, 0, "")
	}
	if len(res.Choices) == 0 {
		return Response{}, &ProviderError{Message: "the response has no choices"}
	}
	choice := res.Choices[0]
	out := Response{
		Message: Message{Role: RoleAssistant, Text: choice.Message.Content, raw: choice.Message.ToParam()},
		Usage:   Usage{InputTokens: int(res.Usage.PromptTokens), OutputTokens: int(res.Usage.CompletionTokens)},
	}
	for _, c := range choice.Message.ToolCalls {
		if c.Type == "function" {
			out.Message.ToolCalls = append(out.Message.ToolCalls, ToolCall{ID: c.ID, Name: c.Function.Name, Input: []byte(c.Function.Arguments)})
		}
	}
	if slices.ContainsFunc(out.Message.ToolCalls, func(c ToolCall) bool { return arguments(c.Input) != string(c.Input) }) {
		out.Message.raw = nil // messages builds the turn with arguments that can be sent
	}
	out.Stop = openAIStop(choice.FinishReason, choice.Message.Refusal, len(out.Message.ToolCalls))
	return out, nil
}

func openAIStop(finish, refusal string, calls int) StopReason {
	switch {
	case refusal != "" || finish == "content_filter":
		return StopRefusal
	case finish == "length":
		return StopMaxTokens
	case calls > 0:
		// Some servers answer tool calls with finish_reason "stop".
		return StopToolUse
	}
	return StopEnd
}

// stream sends the request as a stream, passing text on as it arrives.
// It puts the chunks together itself: the SDK's accumulator refuses
// chunks whose ids differ and joins tool calls that share an index, and
// some compatible servers send both.
func (m *openAIModel) stream(ctx context.Context, params openai.ChatCompletionNewParams, onText func(string)) (Response, error) {
	// Without stream_options the stream carries no token counts, but not
	// every compatible server knows them. Each has its own words for that,
	// so any refusal of the request is tried once without.
	asked := !m.noUsage.Load()
	if asked {
		params.StreamOptions = openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)}
	}
	res, err := m.readStream(ctx, params, onText)
	var pe *ProviderError
	if asked && errors.As(err, &pe) && (pe.Status == http.StatusBadRequest || pe.Status == http.StatusUnprocessableEntity) {
		params.StreamOptions = openai.ChatCompletionStreamOptionsParam{}
		if res, err = m.readStream(ctx, params, onText); err == nil {
			m.noUsage.Store(true)
		}
	}
	return res, err
}

func (m *openAIModel) readStream(ctx context.Context, params openai.ChatCompletionNewParams, onText func(string)) (Response, error) {
	st := m.chat.NewStreaming(ctx, params)
	defer func() { _ = st.Close() }()
	out := Response{Message: Message{Role: RoleAssistant}}
	var text, refusal strings.Builder
	var finish string
	type call struct {
		index    int64
		id, name string
		args     strings.Builder
	}
	var calls []*call
	for st.Next() {
		chunk := st.Current()
		if chunk.Usage.TotalTokens > 0 {
			out.Usage = Usage{InputTokens: int(chunk.Usage.PromptTokens), OutputTokens: int(chunk.Usage.CompletionTokens)}
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if choice.FinishReason != "" {
			finish = choice.FinishReason
		}
		refusal.WriteString(choice.Delta.Refusal)
		if choice.Delta.Content != "" {
			text.WriteString(choice.Delta.Content)
			onText(choice.Delta.Content)
		}
		for _, d := range choice.Delta.ToolCalls {
			// The latest call with the index goes on, unless the delta has
			// both another id and a name: some servers put every call at
			// index 0, and others give each delta of a call a new id.
			var c *call
			for _, have := range calls {
				if have.index == d.Index {
					c = have
				}
			}
			if c == nil || (d.ID != "" && c.id != "" && d.ID != c.id && d.Function.Name != "") {
				c = &call{index: d.Index}
				calls = append(calls, c)
			}
			if c.id == "" {
				c.id = d.ID
			}
			if d.Function.Name != "" {
				c.name = d.Function.Name
			}
			c.args.WriteString(d.Function.Arguments)
		}
	}
	if err := st.Err(); err != nil {
		var apiErr *openai.Error
		if errors.As(err, &apiErr) {
			return Response{}, providerError(ctx, err, m.model, apiErr.StatusCode, apiErr.Message)
		}
		return Response{}, providerError(ctx, err, m.model, 0, "")
	}
	if ctx.Err() != nil {
		return Response{}, ctx.Err()
	}
	if finish == "" {
		return Response{}, errStreamCut
	}
	out.Message.Text = text.String()
	for i, c := range calls {
		if c.id == "" {
			c.id = "call_" + strconv.Itoa(i)
		}
		out.Message.ToolCalls = append(out.Message.ToolCalls, ToolCall{ID: c.id, Name: c.name, Input: json.RawMessage(c.args.String())})
	}
	out.Stop = openAIStop(finish, refusal.String(), len(calls))
	return out, nil
}

// arguments is a call's input as it can be sent back: servers refuse a
// conversation in which the model's arguments are no JSON object.
func arguments(in json.RawMessage) string {
	var v map[string]json.RawMessage
	if err := json.Unmarshal(in, &v); err != nil || v == nil {
		return "{}"
	}
	return string(in)
}

func (m *openAIModel) messages(req Request) []openai.ChatCompletionMessageParamUnion {
	var out []openai.ChatCompletionMessageParamUnion
	if req.System != "" {
		out = append(out, openai.SystemMessage(req.System))
	}
	for _, msg := range req.Messages {
		if raw, ok := msg.raw.(openai.ChatCompletionMessageParamUnion); ok {
			out = append(out, raw)
			continue
		}
		if msg.Role == RoleAssistant {
			a := openai.ChatCompletionAssistantMessageParam{}
			if msg.Text != "" {
				a.Content.OfString = openai.String(msg.Text)
			}
			for _, c := range msg.ToolCalls {
				a.ToolCalls = append(a.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
					ID:       c.ID,
					Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{Name: c.Name, Arguments: arguments(c.Input)},
				}})
			}
			out = append(out, openai.ChatCompletionMessageParamUnion{OfAssistant: &a})
			continue
		}
		for _, r := range msg.ToolResults {
			content := r.Content
			if r.IsError {
				content = "Error: " + content
			}
			out = append(out, openai.ToolMessage(content, r.CallID))
		}
		switch {
		case len(msg.Images) > 0:
			out = append(out, openai.UserMessage(imageParts(msg)))
		case msg.Text != "":
			out = append(out, openai.UserMessage(msg.Text))
		}
	}
	return out
}

// imageParts is a user turn with images. Turns without any stay plain
// strings, which every compatible server takes.
func imageParts(msg Message) []openai.ChatCompletionContentPartUnionParam {
	parts := make([]openai.ChatCompletionContentPartUnionParam, 0, len(msg.Images)+1)
	for _, img := range msg.Images {
		parts = append(parts, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
			URL: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(img.JPEG)}))
	}
	if msg.Text != "" {
		parts = append(parts, openai.TextContentPart(msg.Text))
	}
	return parts
}
