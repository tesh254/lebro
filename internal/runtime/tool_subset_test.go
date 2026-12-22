package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

// toolSubsetProcessor shows the model only the tools chosen for each step.
type toolSubsetProcessor struct {
	choose func(run ProcessorRun, step int) []ToolID
	extra  []ToolDefinition
}

func (toolSubsetProcessor) Name() string { return "tool-subset" }

func (p toolSubsetProcessor) ProcessModelRequest(_ context.Context, request ProcessorModelRequest) (ProcessorModelRequestResult, error) {
	keep := p.choose(request.Run, request.Step)
	request.Request.Tools = append(slices.DeleteFunc(request.Request.Tools, func(definition ToolDefinition) bool {
		return !slices.Contains(keep, definition.ID)
	}), p.extra...)
	return ProcessorModelRequestResult{Decision: ProcessorDecision{Kind: ProcessorTransform}, Request: request.Request}, nil
}

func requestToolIDs(request ModelRequest) []ToolID {
	ids := []ToolID{}
	for _, definition := range request.Tools {
		ids = append(ids, definition.ID)
	}
	return ids
}

func threeToolRegistry(t *testing.T, executed *[]ToolID) *ToolRegistry {
	t.Helper()
	registry, err := NewToolRegistry(stubSchemaCompiler{compile: func(json.RawMessage) (CompiledSchema, error) { return stubCompiledSchema{}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []ToolID{"find_tools", "read", "write"} {
		tool := agentTestTool{definition: ToolDefinition{ID: id, InputSchema: json.RawMessage(`{"type":"object"}`)}, execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			*executed = append(*executed, id)
			return json.RawMessage(`{}`), nil
		}}
		if err := registry.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	return registry
}

func callTo(id string, tool ToolID) ModelToolCall {
	return ModelToolCall{ID: id, ToolID: tool, Arguments: json.RawMessage(`{}`)}
}

// These tests fix the contract that applications rely on to choose tools per
// step: a processor controls what the model is shown, not what may run.
func TestModelRequestProcessorChoosesToolsPerStep(t *testing.T) {
	t.Parallel()
	for _, mode := range agentRunModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			var executed []ToolID
			// Step 2 calls write, which has not been shown yet.
			model := newScriptedModel(toolCallsResponse(t, callTo("call-1", "find_tools")), toolCallsResponse(t, callTo("call-2", "write")), toolCallsResponse(t, callTo("call-3", "read")), textResponse("answer"))
			pipeline, err := NewProcessorPipeline(toolSubsetProcessor{choose: func(run ProcessorRun, step int) []ToolID {
				switch step {
				case 1:
					return []ToolID{"find_tools"}
				case run.MaxSteps:
					return nil
				default:
					return []ToolID{"find_tools", "read"}
				}
			}})
			if err != nil {
				t.Fatal(err)
			}
			config := AgentConfig{Definition: AgentDefinition{ID: "subset", Tools: []ToolID{"find_tools", "read", "write"}}, Model: model, Tools: threeToolRegistry(t, &executed), Store: NewMemoryStore(), Processors: pipeline, MaxSteps: 4}
			if mode.approval {
				config.ToolApprovalPolicy = ToolApprovalPolicyFunc(requireFirstCall)
			}
			agent, err := NewAgent(config)
			if err != nil {
				t.Fatal(err)
			}
			result, err := mode.run(context.Background(), agent, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
			if err != nil || result.Status != RunStatusSucceeded {
				t.Fatalf("status = %q, err = %v", result.Status, err)
			}
			for i, want := range [][]ToolID{{"find_tools"}, {"find_tools", "read"}, {"find_tools", "read"}, {}} {
				if got := requestToolIDs(model.calls[i]); !slices.Equal(got, want) {
					t.Errorf("step %d tools = %v, want %v", i+1, got, want)
				}
			}
			if want := []ToolID{"find_tools", "write", "read"}; !slices.Equal(executed, want) {
				t.Fatalf("executed = %v, want %v", executed, want)
			}
		})
	}
}

func TestModelRequestProcessorCannotGrantUndeclaredTool(t *testing.T) {
	t.Parallel()
	for _, mode := range agentRunModes[:2] {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			var executed []ToolID
			pipeline, err := NewProcessorPipeline(toolSubsetProcessor{
				choose: func(ProcessorRun, int) []ToolID { return []ToolID{"read"} },
				extra:  []ToolDefinition{{ID: "write", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			})
			if err != nil {
				t.Fatal(err)
			}
			agent, err := NewAgent(AgentConfig{
				// write is registered but not part of this agent.
				Definition: AgentDefinition{ID: "undeclared", Tools: []ToolID{"read"}},
				Model:      newScriptedModel(toolCallsResponse(t, callTo("call-1", "write"))),
				Tools:      threeToolRegistry(t, &executed), Processors: pipeline,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = mode.run(context.Background(), agent, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
			if !errors.Is(err, ErrAgentUnknownTool) || len(executed) != 0 {
				t.Fatalf("err = %v, executed = %v", err, executed)
			}
		})
	}
}
