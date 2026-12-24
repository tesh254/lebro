package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/tesh254/lebro"
)

// acceptedToolName is the rule Anthropic documents for tool names.
var acceptedToolName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// toolNameWire is the part of a Messages API request that carries tool names.
type toolNameWire struct {
	Tools []struct {
		Name string `json:"name"`
	} `json:"tools"`
	Messages []struct {
		Content []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			Name      string `json:"name"`
			ToolUseID string `json:"tool_use_id"`
		} `json:"content"`
	} `json:"messages"`
}

// toolNameServer records the request and answers by calling every offered tool
// by the name it was offered under, as a provider does.
func toolNameServer(t *testing.T, streaming bool, wire *toolNameWire) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(wire); err != nil {
			t.Error(err)
			return
		}
		if !streaming {
			blocks := make([]string, 0, len(wire.Tools))
			for i, tool := range wire.Tools {
				blocks = append(blocks, fmt.Sprintf(`{"type":"tool_use","id":"new-%d","name":%q,"input":{}}`, i, tool.Name))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"msg","type":"message","role":"assistant","model":"m","content":[%s],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`, strings.Join(blocks, ","))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(name, data string) { _, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
		event("message_start", `{"type":"message_start","message":{"id":"msg","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`)
		for i, tool := range wire.Tools {
			event("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":"new-%d","name":%q,"input":{}}}`, i, i, tool.Name))
			event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":"{}"}}`, i))
			event("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
		}
		event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":1}}`)
		event("message_stop", `{"type":"message_stop"}`)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestToolNamesAreAcceptedAndRestored(t *testing.T) {
	ids := []lebro.ToolID{
		"web.extract",
		"memory.write",
		"plain_name",
		"0b8f6a52-6d0e-4a55-9a55-3f5f6b0c7d11",
		lebro.ToolID(strings.Repeat("a", 128)),
		lebro.ToolID(strings.Repeat("b", 129)),
	}
	const retired = lebro.ToolID("knowledge.search")
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", streaming), func(t *testing.T) {
			var wire toolNameWire
			server := toolNameServer(t, streaming, &wire)
			model, err := New(Config{APIKey: "key", Model: "m", BaseURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			// History calls one tool that is still offered and one that is not.
			history, err := lebro.NewModelToolCalls(
				lebro.ModelToolCall{ID: "old-0", ToolID: ids[0], Arguments: json.RawMessage(`{}`)},
				lebro.ModelToolCall{ID: "old-1", ToolID: retired, Arguments: json.RawMessage(`{}`)},
			)
			if err != nil {
				t.Fatal(err)
			}
			request := lebro.ModelRequest{Messages: []lebro.Message{
				{Role: lebro.RoleUser, Content: "go"},
				{Role: lebro.RoleAssistant, ToolCalls: history},
				{Role: lebro.RoleTool, ToolCallID: "old-0", Content: "done"},
				{Role: lebro.RoleTool, ToolCallID: "old-1", Content: "done"},
			}}
			for _, id := range ids {
				request.Tools = append(request.Tools, lebro.ToolDefinition{ID: id, InputSchema: json.RawMessage(`{"type":"object"}`)})
			}

			got := returnedToolIDs(t, model, request, streaming)

			if len(wire.Tools) != len(ids) {
				t.Fatalf("offered %d tools, want %d", len(wire.Tools), len(ids))
			}
			for i, tool := range wire.Tools {
				if !acceptedToolName.MatchString(tool.Name) {
					t.Errorf("offered tool name %q is not accepted by Anthropic", tool.Name)
				}
				if acceptedToolName.MatchString(string(ids[i])) && tool.Name != string(ids[i]) {
					t.Errorf("accepted tool ID %q was renamed to %q", ids[i], tool.Name)
				}
			}
			called := map[string]string{}
			for _, message := range wire.Messages {
				for _, block := range message.Content {
					if block.Type == "tool_use" {
						called[block.ID] = block.Name
					}
				}
			}
			if !strings.HasPrefix(called["old-1"], "lebro_knowledge_search_") {
				t.Errorf("history call old-1 was sent as %q, want a name derived from %q", called["old-1"], retired)
			}
			if len(called) != 2 || called["old-0"] != wire.Tools[0].Name {
				t.Errorf("history calls = %v, want old-0 to use the offered name %q", called, wire.Tools[0].Name)
			}
			for id, name := range called {
				if !acceptedToolName.MatchString(name) {
					t.Errorf("history call %s name %q is not accepted by Anthropic", id, name)
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(ids) {
				t.Errorf("returned tool IDs = %v, want %v", got, ids)
			}
			if request.Tools[0].ID != ids[0] || request.Messages[1].ToolCalls.Values()[1].ToolID != retired {
				t.Error("the caller's request was modified")
			}
		})
	}
}

func returnedToolIDs(t *testing.T, model lebro.StreamingModel, request lebro.ModelRequest, streaming bool) []lebro.ToolID {
	t.Helper()
	var ids []lebro.ToolID
	if !streaming {
		response, err := model.(lebro.Model).Generate(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range response.Message.ToolCalls.Values() {
			ids = append(ids, call.ToolID)
		}
		return ids
	}
	reader, err := model.Stream(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	for {
		delta, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return ids
		}
		if err != nil {
			t.Fatal(err)
		}
		if delta.Err != nil {
			t.Fatal(delta.Err)
		}
		if delta.ToolCall != nil {
			ids = append(ids, delta.ToolCall.ToolID)
		}
	}
}
