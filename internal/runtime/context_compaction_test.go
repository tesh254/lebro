package runtime

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type memorySummaryStore struct {
	mu   sync.Mutex
	item ContextSummary
}

func (s *memorySummaryStore) LoadContextSummary(_ context.Context, threadID ThreadID) (ContextSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.item.ThreadID != threadID {
		return ContextSummary{ThreadID: threadID}, nil
	}
	return s.item, nil
}

func (s *memorySummaryStore) CompareAndSwapContextSummary(_ context.Context, next ContextSummary, expected int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.item.Version != expected {
		return false, nil
	}
	next.Version = expected + 1
	s.item = next
	return true, nil
}

func TestContextCompactionSummarizesDurablePrefixWithoutChangingTranscript(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Threads().CreateThread(ctx, ThreadRecord{ID: "compact-thread", CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	records := make([]MessageRecord, 0, 6)
	for i := 0; i < 6; i++ {
		records = append(records, MessageRecord{ID: "old-" + string(rune('a'+i)), ThreadID: "compact-thread", Message: Message{Role: RoleUser, Content: strings.Repeat("x", 220)}, CreatedAt: time.Now()})
	}
	if err := store.Messages().AppendMessages(ctx, records); err != nil {
		t.Fatal(err)
	}
	model := newScriptedModel(textResponse("rolling summary"), textResponse("answer"))
	summaries := &memorySummaryStore{}
	agent, err := NewAgent(AgentConfig{Definition: AgentDefinition{ID: "compact-agent", Instructions: "help"}, Model: model, Store: store, ContextCompaction: &ContextCompactionConfig{Store: summaries, Budget: ContextBudget{ContextWindowTokens: 1500, OutputReserveTokens: 64, FutureToolReserveTokens: 64, TriggerFraction: .2, TargetFraction: .1, SummaryMaxOutputTokens: 32}}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(ctx, RunInput{ThreadID: "compact-thread", Messages: []Message{{Role: RoleUser, Content: "new request"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != RunStatusSucceeded {
		t.Fatalf("status = %s", result.Status)
	}
	if summaries.item.Version != 1 || summaries.item.CoveredThroughMessageID == "" {
		t.Fatalf("summary = %#v", summaries.item)
	}
	if len(model.calls) != 2 || model.calls[0].MaxOutputTokens != 32 {
		t.Fatalf("calls = %#v", model.calls)
	}
	if model.calls[1].MaxOutputTokens != 64 {
		t.Fatalf("normal output bound = %d", model.calls[1].MaxOutputTokens)
	}
	found := false
	for _, message := range model.calls[1].Messages {
		if message.Content == summaryMessage("rolling summary").Content {
			found = true
		}
	}
	if !found {
		t.Fatal("compacted request omitted summary")
	}
	page, err := store.Messages().ListMessages(ctx, "compact-thread", PageRequest{})
	if err != nil || len(page.Records) != 8 {
		t.Fatalf("canonical transcript changed: %d %v", len(page.Records), err)
	}
	for i, want := range records {
		got := page.Records[i]
		if got.ID != want.ID || got.Message != want.Message {
			t.Fatalf("canonical record %d changed: got %#v want %#v", i, got, want)
		}
	}
}

func TestContextCompactionNeverSplitsToolInteraction(t *testing.T) {
	records := []MessageRecord{{ID: "a", Message: Message{Role: RoleAssistant, ToolCalls: mustToolCalls(t, ModelToolCall{ID: "call", ToolID: "tool", Arguments: []byte(`{}`)})}}, {ID: "b", Message: Message{Role: RoleTool, ToolCallID: "call", Content: "done"}}}
	if !safeCompactionBoundary(records) {
		t.Fatal("completed tool pair rejected")
	}
	if safeCompactionBoundary(records[:1]) {
		t.Fatal("tool request split accepted")
	}
}

func mustToolCalls(t *testing.T, calls ...ModelToolCall) ModelToolCalls {
	t.Helper()
	value, err := NewModelToolCalls(calls...)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// reportedUsageModel answers every request and reports the given usage.
type reportedUsageModel struct {
	mu        sync.Mutex
	usage     ModelUsage
	responses []scriptedResponse
	calls     []ModelRequest
}

func (m *reportedUsageModel) Generate(_ context.Context, request ModelRequest) (ModelResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	response := m.responses[min(len(m.calls), len(m.responses)-1)].response
	m.calls = append(m.calls, request)
	response.Usage = m.usage
	return response, nil
}

func userText(content string) []Message { return []Message{{Role: RoleUser, Content: content}} }

func TestContextEstimateAcceptsRequestsThatFit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		bytes   int
		refused bool
	}{
		// About 37,500 tokens of English, well inside a 128,000 token window.
		{name: "fits", bytes: 150_000},
		// About 150,000 tokens.
		{name: "too large", bytes: 600_000, refused: true},
	} {
		for _, mode := range agentRunModes[:2] {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				model := newScriptedModel(textResponse("answer"))
				agent, err := NewAgent(AgentConfig{Definition: AgentDefinition{ID: "fit"}, Model: model, Store: NewMemoryStore(), ContextCompaction: &ContextCompactionConfig{Store: &memorySummaryStore{}, Budget: ContextBudget{ContextWindowTokens: 128_000}}})
				if err != nil {
					t.Fatal(err)
				}
				result, err := mode.run(context.Background(), agent, RunInput{ThreadID: "fit", Messages: userText(strings.Repeat("word ", tc.bytes/5))})
				var compaction *ContextCompactionError
				if tc.refused {
					if !errors.As(err, &compaction) || compaction.Kind != ContextCompactionInputTooLarge || len(model.calls) != 0 {
						t.Fatalf("err = %v, model calls = %d, want refusal", err, len(model.calls))
					}
					return
				}
				if err != nil || result.Status != RunStatusSucceeded {
					t.Fatalf("status = %q, err = %v", result.Status, err)
				}
			})
		}
	}
}

func TestContextEstimateDoesNotCountEncodedMediaAsText(t *testing.T) {
	t.Parallel()
	data := base64.StdEncoding.EncodeToString(make([]byte, 3_000_000))
	parts := func(part MessageContentPart) ModelRequest {
		encoded, err := NewMessageContentParts(part)
		if err != nil {
			t.Fatal(err)
		}
		return ModelRequest{Messages: []Message{{Role: RoleUser, ContentParts: encoded}}}
	}
	image := estimateContext(parts(MessageContentPart{Type: ContentPartImage, MimeType: "image/png", Data: data}))
	if image < contextImageTokens || image > contextImageTokens+200 {
		t.Fatalf("image estimate = %d", image)
	}
	document := estimateContext(parts(MessageContentPart{Type: ContentPartDocument, MimeType: DocumentMimeTypePDF, Filename: "a.pdf", Data: data}))
	if want := int64(contextDocumentTokens + 3_000_000/contextDocumentBytesPerToken); document < want || document > want+200 {
		t.Fatalf("document estimate = %d, want about %d", document, want)
	}
}

func TestContextEstimateLearnsFromReportedUsage(t *testing.T) {
	t.Parallel()
	request := ModelRequest{Messages: userText(strings.Repeat("x", 30_000))}
	base := estimateContext(request)
	for _, tc := range []struct {
		name  string
		usage ModelUsage
		want  int64
	}{
		{name: "input tokens", usage: ModelUsage{InputTokens: base * 2}, want: base * 2},
		// Anthropic reports cached input outside InputTokens. Reading only
		// InputTokens would make a nearly full request look almost empty.
		{name: "cached input reported separately", usage: ModelUsage{InputTokens: 10, OutputTokens: 50, CacheReadTokens: base*2 - 10, TotalTokens: base*2 + 50}, want: base * 2},
		{name: "no usage", want: base},
		{name: "implausibly low", usage: ModelUsage{InputTokens: 1}, want: base / 2},
		{name: "implausibly high", usage: ModelUsage{InputTokens: base * 100}, want: base * 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compactor := &contextCompactor{budget: ContextBudget{ContextWindowTokens: 1_000_000}}
			compactor.observeUsage(request, tc.usage)
			if got := compactor.estimate(request); got < tc.want-1 || got > tc.want+1 {
				t.Fatalf("estimate = %d, want %d", got, tc.want)
			}
		})
	}
	var disabled *contextCompactor
	disabled.observeUsage(request, ModelUsage{InputTokens: 1})
}

func TestContextEstimateLearnsTextCostOnly(t *testing.T) {
	t.Parallel()
	image, err := NewMessageContentParts(MessageContentPart{Type: ContentPartImage, MimeType: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("image"))})
	if err != nil {
		t.Fatal(err)
	}
	text := ModelRequest{Model: "a", Messages: userText(strings.Repeat("x", 30_000))}
	withImage := ModelRequest{Model: "a", Messages: append(userText(strings.Repeat("x", 30_000)), Message{Role: RoleUser, ContentParts: image})}
	textBase, imageBase := estimateContext(text), estimateContext(withImage)

	compactor := &contextCompactor{budget: ContextBudget{ContextWindowTokens: 1_000_000}}
	// An image that costs far more than its allowance says nothing about text.
	compactor.observeUsage(withImage, ModelUsage{InputTokens: imageBase * 4})
	if got := compactor.estimate(text); got != textBase {
		t.Fatalf("text estimate after an image request = %d, want %d", got, textBase)
	}
	// What text taught is applied to text, and the image keeps its allowance.
	compactor.observeUsage(text, ModelUsage{InputTokens: textBase * 2})
	if got, want := compactor.estimate(withImage), imageBase+textBase; got < want-100 || got > want+100 {
		t.Fatalf("mixed estimate = %d, want about %d", got, want)
	}
	// Another model has another tokenizer.
	other := text
	other.Model = "b"
	if got := compactor.estimate(other); got != textBase {
		t.Fatalf("other model estimate = %d, want %d", got, textBase)
	}
}

func TestContextEstimateLearningStaysWithinOneRun(t *testing.T) {
	t.Parallel()
	for _, mode := range agentRunModes[:2] {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			registry, _ := newAgentTestRegistry(t)
			// The first call reports far more tokens than estimated, so the
			// second step of the same run no longer fits.
			model := &reportedUsageModel{usage: ModelUsage{InputTokens: 1_000_000}, responses: []scriptedResponse{toolCallsResponse(t, lookupCall("call-1")), textResponse("unreachable")}}
			agent, err := NewAgent(AgentConfig{
				Definition: AgentDefinition{ID: "learn", Tools: []ToolID{"lookup"}}, Model: model, Tools: registry, Store: NewMemoryStore(),
				ContextCompaction: &ContextCompactionConfig{Store: &memorySummaryStore{}, Summarizer: model, Budget: ContextBudget{ContextWindowTokens: 20_000}},
			})
			if err != nil {
				t.Fatal(err)
			}
			input := RunInput{ThreadID: "learn", Messages: userText(strings.Repeat("x", 12_000))}
			_, err = mode.run(context.Background(), agent, input)
			var compaction *ContextCompactionError
			if !errors.As(err, &compaction) || compaction.Kind != ContextCompactionInputTooLarge || len(model.calls) != 1 {
				t.Fatalf("err = %v, model calls = %d, want the second step refused", err, len(model.calls))
			}
			if agent.contextCompactor.usageRatio != 0 {
				t.Fatal("one run changed the estimate used by others")
			}
		})
	}
}

func TestContextEstimatorOverride(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tokens  int64
		refused bool
	}{{tokens: 1_000_000, refused: true}, {tokens: 0}, {tokens: -1}, {tokens: 10}} {
		t.Run(fmt.Sprint(tc.tokens), func(t *testing.T) {
			t.Parallel()
			model := newScriptedModel(textResponse("answer"))
			agent, err := NewAgent(AgentConfig{Definition: AgentDefinition{ID: "override"}, Model: model, Store: NewMemoryStore(), ContextCompaction: &ContextCompactionConfig{
				Store: &memorySummaryStore{}, Budget: ContextBudget{ContextWindowTokens: 128_000},
				EstimateTokens: func(ModelRequest) int64 { return tc.tokens },
			}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = agent.Run(context.Background(), RunInput{ThreadID: "override", Messages: userText("hi")})
			if refused := err != nil; refused != tc.refused {
				t.Fatalf("err = %v, want refused = %v", err, tc.refused)
			}
		})
	}
}

func TestContextSummarySourceOmitsMediaData(t *testing.T) {
	t.Parallel()
	data := base64.StdEncoding.EncodeToString([]byte("private image bytes"))
	encoded, err := NewMessageContentParts(
		MessageContentPart{Type: ContentPartText, Text: "compare these"},
		MessageContentPart{Type: ContentPartImage, MimeType: "image/png", Data: data},
		MessageContentPart{Type: ContentPartDocument, MimeType: DocumentMimeTypePDF, Filename: "report.pdf", Data: data},
	)
	if err != nil {
		t.Fatal(err)
	}
	records := []MessageRecord{{ID: "m1", Message: Message{Role: RoleUser, ContentParts: encoded}}}
	source := (&contextCompactor{}).summaryRequest("", records).Messages[1].Content
	if strings.Contains(source, data) {
		t.Fatal("summary source contains encoded media")
	}
	for _, want := range []string{"compare these", "image/png", "report.pdf"} {
		if !strings.Contains(source, want) {
			t.Errorf("summary source omits %q", want)
		}
	}
	if records[0].Message.ContentParts != encoded {
		t.Fatal("stored record was changed")
	}
}
