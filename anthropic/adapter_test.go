package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	claude "github.com/anthropics/anthropic-sdk-go"
	"github.com/tesh254/lebro"
	"github.com/tesh254/lebro/internal/testkit"
)

func TestNewValidatesConfig(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("New() error = nil, want API key error")
	}
	if _, err := New(Config{APIKey: "key", MaxTokens: -1}); err == nil {
		t.Fatal("New() error = nil, want max tokens error")
	}
}

func TestStreamSendUnblocksOnClose(t *testing.T) {
	r := &anthropicStream{values: make(chan lebro.StreamDelta), done: make(chan struct{})}
	finished := make(chan bool, 1)
	go func() { finished <- r.send(lebro.StreamDelta{Text: "blocked"}) }()
	close(r.done)
	select {
	case delivered := <-finished:
		if delivered {
			t.Fatal("send reported delivery after close")
		}
	case <-time.After(time.Second):
		t.Fatal("send remained blocked after close")
	}
}

func TestStreamInitializesValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer server.Close()
	model, err := New(Config{APIKey: "key", Model: "fixture-model", BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := model.Stream(context.Background(), lebro.ModelRequest{Messages: []lebro.Message{{Role: lebro.RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	stream, ok := reader.(*anthropicStream)
	if !ok || stream.values == nil {
		t.Fatalf("Stream() reader = %#v, want initialized anthropic stream", reader)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	for {
		_, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

type scriptedAnthropicStream struct {
	events []claude.MessageStreamEventUnion
	next   int
}

func (s *scriptedAnthropicStream) Next() bool {
	if s.next >= len(s.events) {
		return false
	}
	s.next++
	return true
}

func (s *scriptedAnthropicStream) Current() claude.MessageStreamEventUnion {
	return s.events[s.next-1]
}

func (*scriptedAnthropicStream) Err() error   { return nil }
func (*scriptedAnthropicStream) Close() error { return nil }

func anthropicStreamEvent(t *testing.T, raw string) claude.MessageStreamEventUnion {
	t.Helper()
	var event claude.MessageStreamEventUnion
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		t.Fatalf("decode stream event: %v", err)
	}
	return event
}

func TestStreamPreservesOrderedContentParts(t *testing.T) {
	stream := &scriptedAnthropicStream{events: []claude.MessageStreamEventUnion{
		anthropicStreamEvent(t, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`),
		anthropicStreamEvent(t, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"first "}}`),
		anthropicStreamEvent(t, `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`),
		anthropicStreamEvent(t, `{"type":"content_block_stop","index":0}`),
		anthropicStreamEvent(t, `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`),
		anthropicStreamEvent(t, `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"answer"}}`),
		anthropicStreamEvent(t, `{"type":"content_block_stop","index":1}`),
		anthropicStreamEvent(t, `{"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":""}}`),
		anthropicStreamEvent(t, `{"type":"content_block_delta","index":2,"delta":{"type":"thinking_delta","thinking":"second"}}`),
		anthropicStreamEvent(t, `{"type":"content_block_delta","index":2,"delta":{"type":"signature_delta","signature":"sig-2"}}`),
		anthropicStreamEvent(t, `{"type":"content_block_stop","index":2}`),
		anthropicStreamEvent(t, `{"type":"message_stop"}`),
	}}
	r := &anthropicStream{
		stream:  stream,
		values:  make(chan lebro.StreamDelta, 8),
		done:    make(chan struct{}),
		errorFn: func(_ context.Context, err error) error { return err },
	}
	r.start(context.Background(), lebro.ModelRequest{})

	var parts []lebro.StreamContentPart
	for delta := range r.values {
		parts = append(parts, delta.Parts...)
	}
	// Each thinking block closes with a details-only part carrying its
	// signature, positioned before any content from the next block.
	firstDetails := newAnthropicReasoning("", []anthropicReasoningDetail{{Type: "thinking", Thinking: "first ", Signature: "sig-1"}}).Details
	secondDetails := newAnthropicReasoning("", []anthropicReasoningDetail{{Type: "thinking", Thinking: "second", Signature: "sig-2"}}).Details
	want := []lebro.StreamContentPart{
		{Kind: lebro.StreamContentPartReasoning, Text: "first "},
		{Kind: lebro.StreamContentPartReasoning, ReasoningDetails: firstDetails},
		{Kind: lebro.StreamContentPartText, Text: "answer"},
		{Kind: lebro.StreamContentPartReasoning, Text: "second"},
		{Kind: lebro.StreamContentPartReasoning, ReasoningDetails: secondDetails},
	}
	if len(parts) != len(want) {
		t.Fatalf("parts = %#v, want %#v", parts, want)
	}
	for i := range want {
		if parts[i] != want[i] {
			t.Fatalf("part %d = %#v, want %#v", i, parts[i], want[i])
		}
	}
}

func TestProviderContractFixturesBuildRequests(t *testing.T) {
	model, err := New(Config{APIKey: "key", Model: "fixture-model"})
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range testkit.ProviderContractCases() {
		if _, _, err := model.params(fixture.Request); err != nil {
			t.Fatalf("%s: %v", fixture.Name, err)
		}
	}
}

func TestResponseMapsTextToolsAndStructuredOutput(t *testing.T) {
	model, err := New(Config{APIKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("tool", func(t *testing.T) {
		response, err := model.response(lebro.ModelRequest{}, &claude.Message{Content: []claude.ContentBlockUnion{{Type: "text", Text: "checking"}, {Type: "tool_use", ID: "call-1", Name: "lookup", Input: json.RawMessage(`{"city":"Nairobi"}`)}}, StopReason: "tool_use"})
		if err != nil {
			t.Fatal(err)
		}
		if response.FinishReason != lebro.FinishReasonToolCalls || response.Message.Content != "checking" {
			t.Fatalf("response = %#v", response)
		}
		calls := response.Message.ToolCalls.Values()
		if len(calls) != 1 || calls[0].ID != "call-1" {
			t.Fatalf("calls = %#v", calls)
		}
	})
	t.Run("structured", func(t *testing.T) {
		request := lebro.ModelRequest{OutputSchema: &lebro.ModelOutputSchema{Schema: json.RawMessage(`{"type":"object"}`)}}
		response, err := model.response(request, &claude.Message{Content: []claude.ContentBlockUnion{{Type: "text", Text: `{"ok":true}`}}, StopReason: "end_turn"})
		if err != nil {
			t.Fatal(err)
		}
		if got := string(response.Message.StructuredOutput); got != `{"ok":true}` {
			t.Fatalf("structured output = %s", got)
		}
	})
	t.Run("reasoning", func(t *testing.T) {
		response, err := model.response(lebro.ModelRequest{}, &claude.Message{
			Content: []claude.ContentBlockUnion{
				{Type: "thinking", Thinking: "check constraints", Signature: "opaque-signature"},
				{Type: "text", Text: "answer"},
			},
			StopReason: "end_turn",
			Usage: claude.Usage{
				InputTokens: 3, OutputTokens: 8,
				OutputTokensDetails: claude.OutputTokensDetails{ThinkingTokens: 5},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if response.Message.Content != "answer" || response.Message.Reasoning.Text != "check constraints" {
			t.Fatalf("message = %#v", response.Message)
		}
		if got := string(response.Message.Reasoning.Details.Raw()); got != `[{"type":"thinking","thinking":"check constraints","signature":"opaque-signature"}]` {
			t.Fatalf("reasoning details = %s", got)
		}
		if response.Usage.ReasoningTokens != 5 {
			t.Fatalf("usage = %#v", response.Usage)
		}
		if cost := response.Accounting.Costs[0]; cost.Source != lebro.CostUnavailable || cost.Domain != lebro.PricingDomainAnthropic || cost.UnavailableReason != lebro.CostUnavailableProviderOmitted {
			t.Fatalf("accounting = %#v", response.Accounting)
		}
	})
}

func TestReasoningParamsMapBudgetsAndReplayOpaqueBlocks(t *testing.T) {
	model, err := New(Config{APIKey: "key", Model: "fixture-model", MaxTokens: 8000})
	if err != nil {
		t.Fatal(err)
	}
	params, _, err := model.params(lebro.ModelRequest{
		Reasoning: lebro.ReasoningConfig{Effort: lebro.ReasoningMedium},
		Messages: []lebro.Message{{
			Role:      lebro.RoleAssistant,
			Reasoning: lebro.ModelReasoning{Details: lebro.NewModelReasoningDetails(json.RawMessage(`[{"type":"thinking","thinking":"check","signature":"opaque"}]`))},
			Content:   "answer",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if params.Thinking.OfEnabled == nil || params.Thinking.OfEnabled.BudgetTokens != 4000 {
		t.Fatalf("thinking params = %#v", params.Thinking)
	}
	if len(params.Messages) != 1 {
		t.Fatalf("messages = %#v", params.Messages)
	}
	encoded, err := json.Marshal(params.Messages[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"signature":"opaque"`) {
		t.Fatalf("replayed assistant turn lost thinking signature: %s", encoded)
	}

	params, _, err = model.params(lebro.ModelRequest{
		Reasoning: lebro.ReasoningConfig{Effort: lebro.ReasoningOff},
		Messages: []lebro.Message{{
			Role:      lebro.RoleAssistant,
			Reasoning: lebro.ModelReasoning{Details: lebro.NewModelReasoningDetails(json.RawMessage(`[{"type":"thinking","thinking":"check","signature":"opaque"}]`))},
			Content:   "answer",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(params.Messages[0])
	if err != nil {
		t.Fatal(err)
	}
	if params.Thinking.OfDisabled == nil || strings.Contains(string(encoded), `"signature":"opaque"`) {
		t.Fatalf("disabled thinking params = %s", encoded)
	}
}

func TestCancelledContextIsReturnedDirectly(t *testing.T) {
	model, err := New(Config{APIKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(model.error(ctx, context.Canceled), context.Canceled) {
		t.Fatal("cancellation was not preserved")
	}
}
