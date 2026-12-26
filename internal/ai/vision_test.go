package ai_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/raphi011/mise/internal/ai"
)

func TestNoImages(t *testing.T) {
	for _, c := range []struct {
		status  int
		message string
		want    bool
	}{
		{400, "Invalid content type. image_url is only supported by certain models.", true},
		{404, "No endpoints found that support image input", true},
		{422, "unknown variant `image_url`, expected `text`", true},
		{400, "llama3 is not a multimodal model", true},
		{400, "messages[1].content must be a string", true},
		{500, "image input is not supported - hint: if this is unexpected, you may need to provide the mmproj", true},
		{400, "messages.0.content.0.image: image exceeds 5 MB maximum", false},
		{400, "Could not process image", false},
		{400, "messages: too many images", false},
		{400, "max_tokens is too large", false},
		{400, "this model does not support images", true},
		{400, "This model doesn't support the image content block that you provided.", true},
		{400, "The model `qwen3` does not support 'image_url' content", true},
		{400, "Image input is not enabled for this model", true},
		{400, "vision is not supported by this model", true},
		{400, "This model only supports text input.", true},
		{400, "gpt-3.5-turbo is a text-only model", true},
		{400, "Invalid value: 'image_url'. Supported values are: 'text'.", true},
		{400, "At most 0 image(s) may be provided in one request.", true},
		{500, "this model is missing data required for image input", true},
		{401, "no access to vision models", false},
		{404, `model "llama3.2-vision" not found, try pulling it first`, false},
		{404, "The model `gpt-4-vision-preview` has been deprecated, learn more here", false},
		{400, "Your input image may contain content that is not allowed by our safety system.", false},
		{400, "The image was rejected: this content is not supported by our usage policy", false},
		{400, "Invalid image: unsupported format", false},
		{400, "Unsupported image format, only JPEG and PNG are supported", false},
		{400, "The model does not support the image format webp", false},
		{400, "Image type is not supported", false},
		{500, "model runner has unexpectedly stopped while processing image", false},
		{400, "Your credit balance is too low to access the API, vision tokens included", false},
		{400, "This model does not support image generation", false},
		{400, "tools are not supported by images-are-not-supported", false},
		{429, "image rate limit", false},
	} {
		if got := ai.NoImages(fmt.Errorf("chat: %w", &ai.ProviderError{Status: c.status, Message: c.message, Model: "images-are-not-supported"})); got != c.want {
			t.Errorf("%d %q: %v", c.status, c.message, got)
		}
	}
	if ai.NoImages(errors.New("image")) {
		t.Error("an error of another kind")
	}
	code, detail := ai.ErrorCodeOf(fmt.Errorf("%w: %w", ai.ErrNoImages, &ai.ProviderError{Status: 400, Message: "no vision"}))
	if code != ai.CodeNoImages || detail != "no vision" {
		t.Errorf("code %q, detail %q", code, detail)
	}
}

func userContent(t *testing.T, body []byte) any {
	t.Helper()
	var req struct {
		Messages []struct {
			Role    string
			Content any
		}
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	for _, m := range req.Messages {
		if m.Role == "user" {
			return m.Content
		}
	}
	t.Fatalf("no user message in %s", body)
	return nil
}

// Each provider gets the photos in its own form, before the text.
func TestImagesSent(t *testing.T) {
	type obj = map[string]any
	text := obj{"type": "text", "text": "What is it?"}
	srv, bodies := sseServer(t, events(msgStart, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`, msgStop),
		chunks(`{"id":"1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"Dal."},"finish_reason":"stop"}]}`))
	local, err := ai.Clients{}.New(ai.Connection{Provider: ai.ProviderOpenAI, Endpoint: srv.URL + "/v1", Model: "m", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		m    ai.Model
		want any
	}{
		{anthropicAt(t, srv.URL), []any{obj{"type": "image", "source": obj{"type": "base64", "media_type": "image/jpeg", "data": "SlBFRw=="}}, text}},
		{local, []any{obj{"type": "image_url", "image_url": obj{"url": "data:image/jpeg;base64,SlBFRw=="}}, text}},
	} {
		req := ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Text: "What is it?", Images: []ai.Image{{JPEG: []byte("JPEG")}}}}, MaxTokens: 100, OnText: func(string) {}}
		if _, err := c.m.Chat(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		got := userContent(t, (*bodies)[i])
		if parts, ok := got.([]any); ok {
			for _, p := range parts {
				delete(p.(obj), "cache_control")
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("sent %v, want %v", got, c.want)
		}
	}
}

// What a server that takes text only answers is recognised through the
// client, with the retry for its other limits in between.
func TestNoImagesThroughClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"this model does not support image input","type":"invalid_request_error"}}`))
	}))
	defer srv.Close()
	m, err := ai.Clients{}.New(ai.Connection{Provider: ai.ProviderOpenAI, Endpoint: srv.URL + "/v1", Model: "m", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Chat(t.Context(), ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Images: []ai.Image{{JPEG: []byte("x")}}}}, MaxTokens: 1, OnText: func(string) {}})
	var pe *ai.ProviderError
	if !ai.NoImages(err) || !errors.As(err, &pe) || pe.Model != "m" {
		t.Errorf("%v", err)
	}
}
