package geminiapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/tesh254/lebro"
)

// acceptedFunctionName is the strictest combination of the rules Google
// documents for the Gemini API and Vertex AI; see validToolName.
var acceptedFunctionName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_-]{0,63}$`)

type functionNameWire struct {
	Tools []struct {
		FunctionDeclarations []struct {
			Name string `json:"name"`
		} `json:"functionDeclarations"`
	} `json:"tools"`
	Contents []struct {
		Parts []struct {
			FunctionCall     *functionNamePart `json:"functionCall"`
			FunctionResponse *functionNamePart `json:"functionResponse"`
		} `json:"parts"`
	} `json:"contents"`
}

type functionNamePart struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func TestToolNamesAreAcceptedAndRestored(t *testing.T) {
	ids := []lebro.ToolID{
		"web.extract",
		"plain_name",
		"0b8f6a52-6d0e-4a55-9a55-3f5f6b0c7d11", // UUID starting with a digit
		"fb8f6a52-6d0e-4a55-9a55-3f5f6b0c7d11", // UUID starting with a letter
		"-dash",
		lebro.ToolID(strings.Repeat("a", 64)),
		lebro.ToolID(strings.Repeat("b", 65)),
	}
	const retired = lebro.ToolID("knowledge.search")
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", streaming), func(t *testing.T) {
			var wire functionNameWire
			// The server calls every offered function by its offered name.
			model, server := newClientModel(t, "gemini", "m", func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Error(err)
					return
				}
				var parts []string
				for _, tool := range wire.Tools {
					for i, function := range tool.FunctionDeclarations {
						parts = append(parts, fmt.Sprintf(`{"functionCall":{"id":"new-%d","name":%q,"args":{}}}`, i, function.Name))
					}
				}
				body := fmt.Sprintf(`{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[%s]}}]}`, strings.Join(parts, ","))
				if streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					body = "data: " + body + "\n\n"
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				_, _ = io.WriteString(w, body)
			})
			defer server.Close()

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

			if len(wire.Tools) != 1 || len(wire.Tools[0].FunctionDeclarations) != len(ids) {
				t.Fatalf("offered tools = %+v, want %d functions", wire.Tools, len(ids))
			}
			offered := wire.Tools[0].FunctionDeclarations
			for i, function := range offered {
				if !acceptedFunctionName.MatchString(function.Name) {
					t.Errorf("offered function name %q is not accepted by Google", function.Name)
				}
				if acceptedFunctionName.MatchString(string(ids[i])) && function.Name != string(ids[i]) {
					t.Errorf("accepted tool ID %q was renamed to %q", ids[i], function.Name)
				}
			}
			calls, results := map[string]string{}, map[string]string{}
			for _, content := range wire.Contents {
				for _, part := range content.Parts {
					if part.FunctionCall != nil {
						calls[part.FunctionCall.ID] = part.FunctionCall.Name
					}
					if part.FunctionResponse != nil {
						results[part.FunctionResponse.ID] = part.FunctionResponse.Name
					}
				}
			}
			if !strings.HasPrefix(calls["old-1"], "lebro_knowledge_search_") {
				t.Errorf("history call old-1 was sent as %q, want a name derived from %q", calls["old-1"], retired)
			}
			if len(calls) != 2 || calls["old-0"] != offered[0].Name {
				t.Errorf("history calls = %v, want old-0 to use the offered name %q", calls, offered[0].Name)
			}
			if fmt.Sprint(results) != fmt.Sprint(calls) {
				t.Errorf("history results = %v, want the names of their calls %v", results, calls)
			}
			for id, name := range calls {
				if !acceptedFunctionName.MatchString(name) {
					t.Errorf("history call %s name %q is not accepted by Google", id, name)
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

func returnedToolIDs(t *testing.T, model *Model, request lebro.ModelRequest, streaming bool) []lebro.ToolID {
	t.Helper()
	var ids []lebro.ToolID
	if !streaming {
		response, err := model.Generate(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range response.Message.ToolCalls.Values() {
			ids = append(ids, call.ToolID)
		}
		return ids
	}
	reader, err := model.Stream(t.Context(), request)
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
