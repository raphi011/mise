package ai_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/ai"
)

// sseServer answers each request with the next of streams and keeps the
// raw request bodies.
func sseServer(t *testing.T, streams ...string) (*httptest.Server, *[][]byte) {
	t.Helper()
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if len(bodies) >= len(streams) {
			t.Error("unexpected request")
			http.Error(w, "no more streams", http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, streams[len(bodies)])
		bodies = append(bodies, raw)
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

// events formats Anthropic events, each named by its type.
func events(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		var e struct{ Type string }
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			panic(err)
		}
		b.WriteString("event: " + e.Type + "\ndata: " + l + "\n\n")
	}
	return b.String()
}

// chunks formats chat completion chunks.
func chunks(lines ...string) string {
	return "data: " + strings.Join(append(lines, "[DONE]"), "\n\ndata: ") + "\n\n"
}

var looseTool = ai.Tool{Name: "plan_meal", Description: "Plan.", Schema: map[string]any{
	"type": "object", "required": []any{"date"}, "additionalProperties": false, "title": "Plan", "description": "d",
	"properties": map[string]any{"date": map[string]any{"type": "string"}, "servings": map[string]any{"type": "integer"}},
}}

const (
	msgStart = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":100,"cache_read_input_tokens":700,"cache_creation_input_tokens":12,"output_tokens":1}}}`
	msgStop  = `{"type":"message_stop"}`
)

func streamRequest(got *[]string) ai.Request {
	return ai.Request{System: "Help.", Messages: []ai.Message{{Role: ai.RoleUser, Text: "Plan dal."}}, Tools: []ai.Tool{looseTool},
		MaxTokens: 16000, Cache: true, OnText: func(d string) { *got = append(*got, d) }}
}

func anthropicAt(t *testing.T, url string) ai.Model {
	t.Helper()
	m, err := ai.Clients{AnthropicURL: url}.New(ai.Connection{Provider: ai.ProviderAnthropic, Model: "claude-opus-5-5", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAnthropicStream(t *testing.T) {
	srv, bodies := sseServer(t, events(msgStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"On "}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"it."}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"plan_meal","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"date\":"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"2026-12-27\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":42}}`, msgStop),
		events(msgStart,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Done."}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`, msgStop))
	m := anthropicAt(t, srv.URL)
	var got []string
	req := streamRequest(&got)
	res, err := m.Chat(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"On ", "it."}) || res.Message.Text != "On it." || res.Stop != ai.StopToolUse {
		t.Errorf("deltas %q, response %+v", got, res)
	}
	if res.Usage != (ai.Usage{InputTokens: 812, OutputTokens: 42}) {
		t.Errorf("usage %+v", res.Usage)
	}
	if len(res.Message.ToolCalls) != 1 || string(res.Message.ToolCalls[0].Input) != `{"date":"2026-12-27"}` {
		t.Fatalf("calls %+v", res.Message.ToolCalls)
	}
	req.Messages = append(req.Messages, res.Message, ai.Message{Role: ai.RoleUser, ToolResults: []ai.ToolResult{{CallID: "toolu_1", Content: "ok"}}})
	if res, err = m.Chat(t.Context(), req); err != nil || res.Message.Text != "Done." || res.Stop != ai.StopEnd {
		t.Errorf("second turn %+v, %v", res, err)
	}

	var first, second struct {
		Stream       bool
		CacheControl map[string]any `json:"cache_control"`
		System       json.RawMessage
		Tools        json.RawMessage
		Messages     []json.RawMessage
	}
	for i, v := range []any{&first, &second} {
		if err := json.Unmarshal((*bodies)[i], v); err != nil {
			t.Fatal(err)
		}
	}
	if !first.Stream || first.CacheControl["type"] != "ephemeral" {
		t.Errorf("request %s", (*bodies)[0])
	}
	// What is the same for every message is cached by itself.
	var system []map[string]any
	if err := json.Unmarshal(first.System, &system); err != nil || len(system) != 1 || get(system[0], "cache_control", "type") != "ephemeral" {
		t.Errorf("system %s, %v", first.System, err)
	}
	var tools []map[string]any
	if err := json.Unmarshal(first.Tools, &tools); err != nil {
		t.Fatal(err)
	}
	if _, strict := tools[0]["strict"]; strict || mustJSON(tools[0]["input_schema"]) != mustJSON(looseTool.Schema) {
		t.Errorf("tool %v", tools[0])
	}
	// The prefix is the same bytes in the next call, so caching and the
	// thinking check hold.
	if string(first.Tools) != string(second.Tools) || string(first.System) != string(second.System) ||
		string(first.Messages[0]) != string(second.Messages[0]) {
		t.Errorf("prefix changed:\n%s\n%s", (*bodies)[0], (*bodies)[1])
	}
	var turn map[string]any
	if err := json.Unmarshal(second.Messages[1], &turn); err != nil {
		t.Fatal(err)
	}
	if get(turn, "content", 0, "signature") != "sig-1" || get(turn, "content", 2, "input", "date") != "2026-12-27" {
		t.Errorf("replayed turn %v", turn)
	}
}

// A model that declines partway leaves tool calls and thinking behind:
// they are neither run nor sent back, its text stays.
func TestAnthropicStreamFallback(t *testing.T) {
	end := events(msgStart, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"ok"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`, msgStop)
	srv, bodies := sseServer(t, events(msgStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":"old"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Half a "}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_old","name":"plan_meal","input":{}}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"fallback","from":{"model":"claude-opus-5-5"},"to":{"model":"claude-opus-4-8"},"trigger":{"type":"refusal","category":"cyber"}}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"text_delta","text":"sentence."}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"content_block_start","index":5,"content_block":{"type":"tool_use","id":"toolu_new","name":"plan_meal","input":{"date":"x"}}}`,
		`{"type":"content_block_stop","index":5}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":42}}`, msgStop), end)
	m := anthropicAt(t, srv.URL)
	var got []string
	req := streamRequest(&got)
	res, err := m.Chat(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Message.Text != "Half a sentence." || strings.Join(got, "") != res.Message.Text {
		t.Errorf("text %q, deltas %q", res.Message.Text, got)
	}
	if len(res.Message.ToolCalls) != 1 || res.Message.ToolCalls[0].ID != "toolu_new" {
		t.Errorf("calls %+v", res.Message.ToolCalls)
	}
	req.Messages = append(req.Messages, res.Message, ai.Message{Role: ai.RoleUser, ToolResults: []ai.ToolResult{{CallID: "toolu_new", Content: "ok"}}})
	if _, err := m.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var second map[string]any
	if err := json.Unmarshal((*bodies)[1], &second); err != nil {
		t.Fatal(err)
	}
	var types []string
	blocks, _ := get(second, "messages", 1, "content").([]any)
	for _, b := range blocks {
		types = append(types, get(b, "type").(string))
	}
	if !slices.Equal(types, []string{"text", "fallback", "text", "tool_use"}) {
		t.Errorf("replayed blocks %v", types)
	}
}

func TestStreamErrors(t *testing.T) {
	cut := events(msgStart, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Hal"}}`)
	failed := cut + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
	srv, _ := sseServer(t, cut, failed)
	m := anthropicAt(t, srv.URL)
	for _, want := range []string{"ended early", "Overloaded"} {
		var got []string
		_, err := m.Chat(t.Context(), streamRequest(&got))
		var pe *ai.ProviderError
		if !errors.As(err, &pe) || !strings.Contains(pe.Message, want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	srv, _ = sseServer(t, chunks(`{"id":"1","choices":[{"index":0,"delta":{"content":"Hal"},"finish_reason":null}]}`))
	o, err := ai.Clients{}.New(ai.Connection{Provider: ai.ProviderOpenAI, Endpoint: srv.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if _, err := o.Chat(t.Context(), streamRequest(&got)); err == nil || !strings.Contains(err.Error(), "ended early") {
		t.Errorf("cut chat completion: %v", err)
	}
}

func TestOpenAIStream(t *testing.T) {
	for _, p := range []ai.Provider{ai.ProviderOpenAI, ai.ProviderOllama} {
		t.Run(string(p), func(t *testing.T) {
			// Two calls share an index and the chunk ids differ, as some
			// compatible servers send them.
			srv, bodies := sseServer(t, chunks(
				`{"id":"a","choices":[{"index":0,"delta":{"role":"assistant","content":"On "},"finish_reason":null}]}`,
				`{"id":"b","choices":[{"index":0,"delta":{"content":"it."},"finish_reason":null}]}`,
				`{"id":"b","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"plan_meal","arguments":"{\"date\":"}}]},"finish_reason":null}]}`,
				`{"id":"b","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]},"finish_reason":null}]}`,
				`{"id":"b","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c2","type":"function","function":{"name":"plan_meal","arguments":"{}"}}]},"finish_reason":null}]}`,
				`{"id":"b","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
				`{"id":"b","choices":[],"usage":{"prompt_tokens":700,"completion_tokens":20,"total_tokens":720}}`),
				chunks(`{"id":"c","choices":[{"index":0,"delta":{"content":"Done."},"finish_reason":"stop"}]}`),
				chunks(`{"id":"d","choices":[{"index":0,"delta":{"refusal":"No."},"finish_reason":"stop"}]}`))
			m, err := ai.Clients{}.New(ai.Connection{Provider: p, Endpoint: srv.URL, Model: "m"})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			req := streamRequest(&got)
			res, err := m.Chat(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			calls := res.Message.ToolCalls
			if !slices.Equal(got, []string{"On ", "it."}) || res.Message.Text != "On it." || res.Stop != ai.StopToolUse ||
				res.Usage != (ai.Usage{InputTokens: 700, OutputTokens: 20}) {
				t.Errorf("deltas %q, response %+v", got, res)
			}
			if len(calls) != 2 || calls[0].ID != "c1" || string(calls[0].Input) != `{"date":"x"}` || calls[1].ID != "c2" || string(calls[1].Input) != `{}` {
				t.Errorf("calls %+v", calls)
			}
			req.Messages = append(req.Messages, res.Message, ai.Message{Role: ai.RoleUser,
				ToolResults: []ai.ToolResult{{CallID: "c1", Content: "ok"}, {CallID: "c2", Content: "no", IsError: true}}})
			if res, err := m.Chat(t.Context(), req); err != nil || res.Stop != ai.StopEnd || res.Message.Text != "Done." {
				t.Errorf("second turn %+v, %v", res, err)
			}
			if res, err := m.Chat(t.Context(), req); err != nil || res.Stop != ai.StopRefusal {
				t.Errorf("refusal %+v, %v", res, err)
			}
			var b map[string]any
			if err := json.Unmarshal((*bodies)[1], &b); err != nil {
				t.Fatal(err)
			}
			fn := get(b, "tools", 0, "function")
			if b["stream"] != true || get(b, "stream_options", "include_usage") != true || get(fn, "strict") != false ||
				mustJSON(get(fn, "parameters")) != mustJSON(looseTool.Schema) {
				t.Errorf("request %s", (*bodies)[1])
			}
			if get(b, "messages", 2, "content") != "On it." || get(b, "messages", 2, "tool_calls", 1, "id") != "c2" || get(b, "messages", 4, "tool_call_id") != "c2" {
				t.Errorf("replay %v", b["messages"])
			}
		})
	}
}

func openAIAt(t *testing.T, url string, p ai.Provider) ai.Model {
	t.Helper()
	m, err := ai.Clients{}.New(ai.Connection{Provider: p, Endpoint: url, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Ollama refuses a conversation whose tool calls have arguments that are
// no JSON object, so the model's slip must not end the conversation.
func TestReplayedArguments(t *testing.T) {
	bad := []string{``, `{\"date\":`, `null`, `[1]`}
	want := []string{``, `{"date":`, `null`, `[1]`}
	var deltas, calls []string
	for i, args := range bad {
		c := fmt.Sprintf(`{"index":%d,"id":"c%d","type":"function","function":{"name":"plan_meal","arguments":"%s"}}`, i, i, args)
		deltas, calls = append(deltas, c), append(calls, c)
	}
	all := strings.Join(calls, ",")
	check := func(t *testing.T, res ai.Response, err error, replayed func() []byte, again func(ai.Message)) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for i, c := range res.Message.ToolCalls {
			// Whoever runs the call still sees what was wrong with it.
			if string(c.Input) != want[i] {
				t.Errorf("call %d: %q", i, c.Input)
			}
		}
		again(res.Message)
		var b map[string]any
		if err := json.Unmarshal(replayed(), &b); err != nil {
			t.Fatal(err)
		}
		for i := range bad {
			if got := get(b, "messages", 2, "tool_calls", i, "function", "arguments"); got != "{}" {
				t.Errorf("replayed call %d: %v", i, got)
			}
		}
	}
	results := ai.Message{Role: ai.RoleUser}
	for i := range bad {
		results.ToolResults = append(results.ToolResults, ai.ToolResult{CallID: fmt.Sprintf("c%d", i), Content: "invalid", IsError: true})
	}
	t.Run("stream", func(t *testing.T) {
		srv, bodies := sseServer(t, chunks(`{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[`+strings.Join(deltas, ",")+`]},"finish_reason":"tool_calls"}]}`),
			chunks(`{"id":"b","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
		m := openAIAt(t, srv.URL, ai.ProviderOllama)
		var got []string
		req := streamRequest(&got)
		res, err := m.Chat(t.Context(), req)
		check(t, res, err, func() []byte { return (*bodies)[1] }, func(turn ai.Message) {
			req.Messages = append(req.Messages, turn, results)
			if _, err := m.Chat(t.Context(), req); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("whole", func(t *testing.T) {
		rp, srv := newReplay(t, recorded{200, `{"id":"a","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[` + all + `]}}]}`},
			recorded{200, openAIEndTurn})
		m := openAIAt(t, srv.URL, ai.ProviderOllama)
		req := streamRequest(new([]string))
		req.OnText = nil
		res, err := m.Chat(t.Context(), req)
		check(t, res, err, func() []byte { return []byte(mustJSON(rp.requests[1].body)) }, func(turn ai.Message) {
			req.Messages = append(req.Messages, turn, results)
			if _, err := m.Chat(t.Context(), req); err != nil {
				t.Fatal(err)
			}
		})
	})
}

// Older vLLM gives every delta of a call a new id.
func TestStreamVaryingCallIDs(t *testing.T) {
	srv, _ := sseServer(t, chunks(
		`{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"x1","type":"function","function":{"name":"plan_meal"}}]},"finish_reason":null}]}`,
		`{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"x2","type":"function","function":{"arguments":"{\"date\":"}}]},"finish_reason":null}]}`,
		`{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"x3","type":"function","function":{"arguments":"\"x\"}"}}]},"finish_reason":null}]}`,
		`{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"y1","type":"function","function":{"name":"plan_meal","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
	res, err := openAIAt(t, srv.URL, ai.ProviderOpenAI).Chat(t.Context(), streamRequest(new([]string)))
	if err != nil {
		t.Fatal(err)
	}
	c := res.Message.ToolCalls
	if len(c) != 2 || c[0].ID != "x1" || string(c[0].Input) != `{"date":"x"}` || c[1].ID != "y1" {
		t.Errorf("calls %+v", c)
	}
}

// A server that refuses stream_options is asked again without, and not
// offered them again.
func TestStreamOptionsRefused(t *testing.T) {
	var with, without int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "stream_options") {
			with++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"error":{"message":"Extra inputs are not permitted"}}`)
			return
		}
		without++
		if strings.Contains(string(raw), "bad request") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"no such model"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chunks(`{"id":"b","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(srv.Close)
	m := openAIAt(t, srv.URL, ai.ProviderOpenAI)
	for range 2 {
		var got []string
		if res, err := m.Chat(t.Context(), streamRequest(&got)); err != nil || res.Message.Text != "ok" || len(got) != 1 {
			t.Fatalf("%+v, %v", res, err)
		}
	}
	if with != 1 || without != 2 {
		t.Errorf("%d requests with stream_options, %d without", with, without)
	}
	req := streamRequest(new([]string))
	req.Messages[0].Text = "bad request"
	if _, err := openAIAt(t, srv.URL, ai.ProviderOpenAI).Chat(t.Context(), req); err == nil || !strings.Contains(err.Error(), "no such model") {
		t.Errorf("a request that is wrong anyway: %v", err)
	}
}
