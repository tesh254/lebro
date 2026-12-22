package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// agentRunModes drives the same agent through every loop that executes tools:
// the buffered loop, the streaming loop, and the approval continuation. Each
// must treat a failed or denied call the same way.
var agentRunModes = []struct {
	name string
	// approval suspends the first tool call and approves it.
	approval bool
	run      func(context.Context, *Agent, RunInput) (RunResult, error)
}{
	{name: "run", run: func(ctx context.Context, a *Agent, in RunInput) (RunResult, error) { return a.Run(ctx, in) }},
	{name: "stream", run: func(ctx context.Context, a *Agent, in RunInput) (RunResult, error) {
		stream, err := a.RunStream(ctx, in)
		if err != nil {
			return RunResult{}, err
		}
		defer stream.Cancel()
		return stream.Drain()
	}},
	{name: "resume", approval: true, run: func(ctx context.Context, a *Agent, in RunInput) (RunResult, error) {
		suspended, err := a.Run(ctx, in)
		if err != nil || suspended.ToolApproval == nil {
			return suspended, fmt.Errorf("run did not suspend: %+v: %w", suspended, err)
		}
		return a.ResumeToolApproval(ctx, ToolApprovalDecision{RunID: suspended.ID, RequestID: suspended.ToolApproval.ID, Approved: true, DecidedAt: time.Now().UTC()})
	}},
}

// requireFirstCall suspends only the call named "call-1".
func requireFirstCall(_ context.Context, call ToolApprovalInvocation) (ToolApprovalResolution, error) {
	if call.ToolCallID == "call-1" {
		return ToolApprovalResolution{Outcome: ToolApprovalRequire}, nil
	}
	return ToolApprovalResolution{Outcome: ToolApprovalAllow}, nil
}

func lookupCall(id string) ModelToolCall {
	return ModelToolCall{ID: id, ToolID: "lookup", Arguments: json.RawMessage(`{}`)}
}

func toolCallsResponse(t *testing.T, calls ...ModelToolCall) scriptedResponse {
	t.Helper()
	return scriptedResponse{response: ModelResponse{Message: Message{Role: RoleAssistant, ToolCalls: mustToolCalls(t, calls...)}, FinishReason: FinishReasonToolCalls}}
}

// toolResults decodes the tool messages of a transcript, keyed by call ID.
func toolResults(t *testing.T, messages []Message) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, message := range messages {
		if message.Role != RoleTool {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(message.Content), &decoded); err != nil {
			t.Fatalf("tool message %q: %v", message.Content, err)
		}
		if _, dup := out[message.ToolCallID]; dup {
			t.Fatalf("call %q has two results", message.ToolCallID)
		}
		out[message.ToolCallID] = decoded
	}
	return out
}

func continueWith(message string) ToolFailurePolicy {
	return ToolFailurePolicyFunc(func(context.Context, ToolFailure) (ToolFailureDecision, error) {
		return ToolFailureDecision{Continue: true, Message: message}, nil
	})
}

func TestAgentContinuesAfterToolFailure(t *testing.T) {
	t.Parallel()
	for _, mode := range agentRunModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			registry, handler := newAgentTestRegistry(t)
			executions := 0
			handler.execute = func(context.Context, json.RawMessage) (json.RawMessage, error) {
				executions++
				if executions == 1 {
					return nil, errors.New("dial tcp 10.0.0.7:443: secret-host refused")
				}
				return json.RawMessage(`{"ok":true}`), nil
			}
			// The failed call is followed by another in the same step, which
			// must still run and keep its own result.
			model := newScriptedModel(toolCallsResponse(t, lookupCall("call-1"), lookupCall("call-2")), textResponse("recovered"))
			recorder := NewRunRecorder()
			store := NewMemoryStore()
			config := AgentConfig{
				Definition:        AgentDefinition{ID: "recovering", Tools: []ToolID{"lookup"}},
				Model:             model,
				Tools:             registry,
				Store:             store,
				Listener:          recorder,
				ToolFailurePolicy: continueWith("The service is unavailable."),
			}
			if mode.approval {
				config.ToolApprovalPolicy = ToolApprovalPolicyFunc(requireFirstCall)
			}
			agent, err := NewAgent(config)
			if err != nil {
				t.Fatal(err)
			}
			result, err := mode.run(context.Background(), agent, RunInput{ThreadID: "thread", Messages: []Message{{Role: RoleUser, Content: "go"}}})
			if err != nil || result.Status != RunStatusSucceeded {
				t.Fatalf("status = %q, err = %v", result.Status, err)
			}
			if executions != 2 {
				t.Fatalf("executions = %d, want 2", executions)
			}
			results := toolResults(t, model.calls[1].Messages)
			if results["call-1"]["error"] != "The service is unavailable." || results["call-1"]["state"] != "handler_error" || results["call-2"]["ok"] != true {
				t.Fatalf("results = %v", results)
			}
			page, err := store.Messages().ListMessages(context.Background(), "thread", PageRequest{})
			if err != nil || len(page.Records) != 5 {
				t.Fatalf("stored = %d messages, err = %v, want 5", len(page.Records), err)
			}
			for _, record := range page.Records {
				if strings.Contains(record.Message.Content, "secret-host") {
					t.Fatalf("raw error reached the transcript: %q", record.Message.Content)
				}
			}
			var states []ToolExecutionState
			for _, event := range recorder.Events() {
				if event.Type == RunEventToolFinished {
					states = append(states, event.ToolState)
				}
			}
			if !slices.Equal(states, []ToolExecutionState{ToolExecutionHandlerError, ToolExecutionSucceeded}) {
				t.Fatalf("finished states = %v, want the failure to stay visible", states)
			}
		})
	}
}

func TestAgentToolFailurePolicyCanStop(t *testing.T) {
	t.Parallel()
	policyErr := errors.New("policy store offline")
	for _, mode := range agentRunModes {
		for name, policy := range map[string]ToolFailurePolicyFunc{
			"stop": func(context.Context, ToolFailure) (ToolFailureDecision, error) { return ToolFailureDecision{}, nil },
			"policy error": func(context.Context, ToolFailure) (ToolFailureDecision, error) {
				return ToolFailureDecision{Continue: true}, policyErr
			},
			"nil func": nil,
		} {
			t.Run(mode.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				registry, handler := newAgentTestRegistry(t)
				handler.execute = func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, errors.New("boom") }
				model := newScriptedModel(toolCallsResponse(t, lookupCall("call-1")), textResponse("unreachable"))
				config := AgentConfig{Definition: AgentDefinition{ID: "stopping", Tools: []ToolID{"lookup"}}, Model: model, Tools: registry, Store: NewMemoryStore(), ToolFailurePolicy: policy}
				if mode.approval {
					config.ToolApprovalPolicy = ToolApprovalPolicyFunc(requireFirstCall)
				}
				agent, err := NewAgent(config)
				if err != nil {
					t.Fatal(err)
				}
				result, err := mode.run(context.Background(), agent, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
				if result.Status != RunStatusFailed || !errors.Is(err, ErrAgentToolFailure) {
					t.Fatalf("status = %q, err = %v, want tool failure", result.Status, err)
				}
				if name == "policy error" && !errors.Is(err, policyErr) {
					t.Fatalf("err = %v, want the policy error included", err)
				}
				if len(model.calls) != 1 {
					t.Fatalf("model calls = %d, want 1", len(model.calls))
				}
			})
		}
	}
}

func TestAgentToolFailurePolicySeesEveryRecoverableState(t *testing.T) {
	t.Parallel()
	for _, mode := range agentRunModes[:2] {
		for _, tc := range []struct {
			state   ToolExecutionState
			call    ModelToolCall
			output  json.RawMessage
			schema  stubCompiledSchema
			execute func(context.Context, json.RawMessage) (json.RawMessage, error)
			policy  Policy
			want    string
		}{
			{state: ToolExecutionInvalidInput, call: lookupCall("call-1"), schema: stubCompiledSchema{validationErr: &ValidationError{}}, want: "input schema"},
			{state: ToolExecutionNotFound, call: ModelToolCall{ID: "call-1", ToolID: "missing", Arguments: json.RawMessage(`{}`)}, want: "not available"},
			{state: ToolExecutionHandlerError, call: lookupCall("call-1"), execute: func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, errors.New("boom") }, want: "may have taken effect"},
			{state: ToolExecutionPanicked, call: lookupCall("call-1"), execute: func(context.Context, json.RawMessage) (json.RawMessage, error) { panic("boom") }, want: "may have taken effect"},
			{state: ToolExecutionInvalidOutput, call: lookupCall("call-1"), output: json.RawMessage(`{"type":"string"}`), want: "unusable result"},
			{state: ToolExecutionUnauthorized, call: lookupCall("call-1"), policy: denyToolCalls{}, want: "not permitted"},
		} {
			t.Run(mode.name+"/"+string(tc.state), func(t *testing.T) {
				t.Parallel()
				execute := tc.execute
				if execute == nil {
					execute = func(context.Context, json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`{}`), nil }
				}
				registry, err := NewToolRegistry(stubSchemaCompiler{compile: func(schema json.RawMessage) (CompiledSchema, error) {
					if string(schema) == `{"type":"string"}` {
						return stubCompiledSchema{validationErr: &ValidationError{}}, nil
					}
					return tc.schema, nil
				}})
				if err != nil {
					t.Fatal(err)
				}
				if err := registry.Register(agentTestTool{definition: ToolDefinition{ID: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: tc.output}, execute: execute}); err != nil {
					t.Fatal(err)
				}
				var seen ToolFailure
				model := newScriptedModel(toolCallsResponse(t, tc.call), textResponse("done"))
				agent, err := NewAgent(AgentConfig{
					Definition: AgentDefinition{ID: "states", Tools: []ToolID{"lookup"}}, Model: model, Tools: registry, Policy: tc.policy,
					ToolFailurePolicy: ToolFailurePolicyFunc(func(_ context.Context, failure ToolFailure) (ToolFailureDecision, error) {
						seen = failure
						return ToolFailureDecision{Continue: true}, nil
					}),
				})
				if err != nil {
					t.Fatal(err)
				}
				result, err := mode.run(context.Background(), agent, RunInput{RunID: "run-states", ThreadID: "t", ExecutionID: "exec", Metadata: map[string]string{"k": "v"}, Messages: []Message{{Role: RoleUser, Content: "go"}}})
				if err != nil || result.Status != RunStatusSucceeded {
					t.Fatalf("status = %q, err = %v", result.Status, err)
				}
				if seen.State != tc.state || seen.Err == nil || seen.Consecutive != 1 || seen.RunID != "run-states" || seen.ExecutionID != "exec" || seen.ThreadID != "t" || seen.Step != 1 || seen.StepID == "" || seen.ToolCallID != "call-1" || seen.ToolID != tc.call.ToolID || seen.Metadata["k"] != "v" {
					t.Fatalf("failure = %+v", seen)
				}
				if got, _ := toolResults(t, model.calls[1].Messages)["call-1"]["error"].(string); !strings.Contains(got, tc.want) {
					t.Fatalf("message = %q, want it to mention %q", got, tc.want)
				}
			})
		}
	}
}

type denyToolCalls struct{}

func (denyToolCalls) Authorize(_ context.Context, _ Identity, action Action, _ Resource) Decision {
	return Decision{Allowed: action != ActionToolCall, Reason: "no"}
}

func TestAgentToolFailureCountIsConsecutive(t *testing.T) {
	t.Parallel()
	for _, mode := range agentRunModes[:2] {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			registry, handler := newAgentTestRegistry(t)
			outcomes := []bool{false, false, true, false, false, false}
			next := 0
			handler.execute = func(context.Context, json.RawMessage) (json.RawMessage, error) {
				ok := outcomes[next]
				next++
				if ok {
					return json.RawMessage(`{}`), nil
				}
				return nil, errors.New("boom")
			}
			var counts []int
			responses := make([]scriptedResponse, 0, len(outcomes))
			for i := range outcomes {
				responses = append(responses, toolCallsResponse(t, lookupCall(fmt.Sprint("c", i))))
			}
			agent, err := NewAgent(AgentConfig{
				Definition: AgentDefinition{ID: "count", Tools: []ToolID{"lookup"}}, Model: newScriptedModel(responses...), Tools: registry,
				ToolFailurePolicy: ToolFailurePolicyFunc(func(_ context.Context, failure ToolFailure) (ToolFailureDecision, error) {
					counts = append(counts, failure.Consecutive)
					return ToolFailureDecision{Continue: failure.Consecutive < 3}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = mode.run(context.Background(), agent, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
			if !errors.Is(err, ErrAgentToolFailure) {
				t.Fatalf("err = %v, want tool failure on the third in a row", err)
			}
			if !slices.Equal(counts, []int{1, 2, 1, 2, 3}) {
				t.Fatalf("counts = %v", counts)
			}
		})
	}
}

func TestAgentToolFailureCountSurvivesApprovalPause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	registry, handler := newAgentTestRegistry(t)
	handler.execute = func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, errors.New("boom") }
	var counts []int
	agent, err := NewAgent(AgentConfig{
		Definition: AgentDefinition{ID: "pause", Tools: []ToolID{"lookup"}},
		Model:      newScriptedModel(toolCallsResponse(t, lookupCall("c1")), toolCallsResponse(t, lookupCall("review")), toolCallsResponse(t, lookupCall("c3")), textResponse("done")),
		Tools:      registry, Store: NewMemoryStore(),
		ToolApprovalPolicy: ToolApprovalPolicyFunc(func(_ context.Context, call ToolApprovalInvocation) (ToolApprovalResolution, error) {
			if call.ToolCallID == "review" {
				return ToolApprovalResolution{Outcome: ToolApprovalRequire}, nil
			}
			return ToolApprovalResolution{}, nil
		}),
		ToolFailurePolicy: ToolFailurePolicyFunc(func(_ context.Context, failure ToolFailure) (ToolFailureDecision, error) {
			counts = append(counts, failure.Consecutive)
			return ToolFailureDecision{Continue: true}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := agent.RunStream(ctx, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	suspended, err := stream.Drain()
	if err != nil || suspended.ToolApproval == nil {
		t.Fatalf("suspended = %+v, err = %v", suspended, err)
	}
	result, err := agent.ResumeToolApproval(ctx, ToolApprovalDecision{RunID: suspended.ID, RequestID: suspended.ToolApproval.ID, Approved: true, DecidedAt: time.Now().UTC()})
	if err != nil || result.Status != RunStatusSucceeded {
		t.Fatalf("status = %q, err = %v", result.Status, err)
	}
	if !slices.Equal(counts, []int{1, 2, 3}) {
		t.Fatalf("counts = %v, want the pause to keep counting", counts)
	}
}

func TestAgentCancelledToolIgnoresFailurePolicy(t *testing.T) {
	t.Parallel()
	for _, mode := range agentRunModes[:2] {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			registry, handler := newAgentTestRegistry(t)
			handler.execute = func(context.Context, json.RawMessage) (json.RawMessage, error) {
				cancel()
				return nil, context.Canceled
			}
			consulted := false
			model := newScriptedModel(toolCallsResponse(t, lookupCall("call-1")), textResponse("unreachable"))
			agent, err := NewAgent(AgentConfig{
				Definition: AgentDefinition{ID: "cancel", Tools: []ToolID{"lookup"}}, Model: model, Tools: registry,
				ToolFailurePolicy: ToolFailurePolicyFunc(func(context.Context, ToolFailure) (ToolFailureDecision, error) {
					consulted = true
					return ToolFailureDecision{Continue: true}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := mode.run(ctx, agent, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
			if result.Status != RunStatusCancelled || !errors.Is(err, ErrAgentCancelled) || consulted || len(model.calls) != 1 {
				t.Fatalf("status = %q, err = %v, consulted = %v, model calls = %d", result.Status, err, consulted, len(model.calls))
			}
		})
	}
}

func TestAgentContinuesAfterPolicyDenial(t *testing.T) {
	t.Parallel()
	for _, mode := range agentRunModes[:2] {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			registry, handler := newAgentTestRegistry(t)
			executions := 0
			handler.execute = func(context.Context, json.RawMessage) (json.RawMessage, error) {
				executions++
				return json.RawMessage(`{"ok":true}`), nil
			}
			model := newScriptedModel(toolCallsResponse(t, lookupCall("denied"), lookupCall("allowed")), textResponse("done"))
			recorder := NewRunRecorder()
			agent, err := NewAgent(AgentConfig{
				Definition: AgentDefinition{ID: "denials", Tools: []ToolID{"lookup"}}, Model: model, Tools: registry, Listener: recorder, ToolDenialContinues: true,
				ToolApprovalPolicy: ToolApprovalPolicyFunc(func(_ context.Context, call ToolApprovalInvocation) (ToolApprovalResolution, error) {
					if call.ToolCallID == "denied" {
						return ToolApprovalResolution{Outcome: ToolApprovalDeny}, nil
					}
					return ToolApprovalResolution{}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := mode.run(context.Background(), agent, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
			if err != nil || result.Status != RunStatusSucceeded || executions != 1 {
				t.Fatalf("status = %q, err = %v, executions = %d", result.Status, err, executions)
			}
			results := toolResults(t, model.calls[1].Messages)
			if results["denied"]["state"] != "denied" || results["allowed"]["ok"] != true {
				t.Fatalf("results = %v", results)
			}
			assertDeniedEvent(t, recorder.Events(), "denied")
		})
	}
}

// assertDeniedEvent checks that a denied call is reported as finished without
// ever having started.
func assertDeniedEvent(t *testing.T, events []RunEvent, callID string) {
	t.Helper()
	finished := 0
	for _, event := range events {
		if event.ToolCallID != callID {
			continue
		}
		switch event.Type {
		case RunEventToolStarted:
			t.Fatalf("denied call %q was started", callID)
		case RunEventToolFinished:
			finished++
			if event.ToolState != ToolExecutionUnauthorized || !errors.Is(event.Error, ErrToolApprovalDenied) {
				t.Fatalf("finish event = %+v", event)
			}
		}
	}
	if finished != 1 {
		t.Fatalf("finish events for %q = %d, want 1", callID, finished)
	}
}

func TestAgentContinuesAfterReviewerDenial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := NewMemoryStore()
	registry, handler := newAgentTestRegistry(t)
	handler.execute = func(context.Context, json.RawMessage) (json.RawMessage, error) {
		t.Error("denied tool executed")
		return json.RawMessage(`{}`), nil
	}
	model := newScriptedModel(toolCallsResponse(t, lookupCall("call-1"), lookupCall("call-2")), textResponse("I will leave it as it is."))
	recorder := NewRunRecorder()
	agent, err := NewAgent(AgentConfig{
		Definition: AgentDefinition{ID: "reviewer", Tools: []ToolID{"lookup"}}, Model: model, Tools: registry, Store: store, Listener: recorder, ToolDenialContinues: true,
		// The second call in the batch is refused by policy after the pause.
		ToolApprovalPolicy: ToolApprovalPolicyFunc(func(_ context.Context, call ToolApprovalInvocation) (ToolApprovalResolution, error) {
			if call.ToolCallID == "call-1" {
				return ToolApprovalResolution{Outcome: ToolApprovalRequire}, nil
			}
			return ToolApprovalResolution{Outcome: ToolApprovalDeny}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	suspended, err := agent.Run(ctx, RunInput{ThreadID: "thread", Messages: []Message{{Role: RoleUser, Content: "delete it"}}})
	if err != nil || suspended.ToolApproval == nil {
		t.Fatalf("suspended = %+v, err = %v", suspended, err)
	}
	decision := ToolApprovalDecision{RunID: suspended.ID, RequestID: suspended.ToolApproval.ID, Decider: "wanjiru", DecidedAt: time.Now().UTC()}
	result, err := agent.ResumeToolApproval(ctx, decision)
	if err != nil || result.Status != RunStatusSucceeded {
		t.Fatalf("status = %q, err = %v", result.Status, err)
	}
	results := toolResults(t, model.calls[1].Messages)
	if text, _ := results["call-1"]["error"].(string); !strings.Contains(text, "declined") {
		t.Fatalf("reviewer denial = %q", text)
	}
	if results["call-2"]["state"] != "denied" {
		t.Fatalf("policy denial = %v", results["call-2"])
	}
	assertDeniedEvent(t, recorder.Events(), "call-1")
	assertDeniedEvent(t, recorder.Events(), "call-2")

	// Approving later must not revive the call, and the record keeps the
	// original decision even though the run itself succeeded.
	decision.Approved = true
	if _, err := agent.ResumeToolApproval(ctx, decision); !errors.Is(err, ErrToolApprovalStale) {
		t.Fatalf("second decision err = %v, want stale", err)
	}
	snapshots, err := store.WorkflowSnapshots().ListWorkflowSnapshots(ctx, suspended.ID, PageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var persisted toolApprovalSnapshot
	if err := json.Unmarshal(snapshots.Records[len(snapshots.Records)-1].State, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.State != toolApprovalDenied || persisted.Decision == nil || persisted.Decision.Approved || persisted.Decision.Decider != "wanjiru" {
		t.Fatalf("persisted = %+v", persisted)
	}
	run, err := store.WorkflowRuns().GetWorkflowRun(ctx, suspended.ID)
	if err != nil || run.Status != RunStatusSucceeded {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
}

func TestToolApprovalStopRunEndsContinuingAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	registry, _ := newAgentTestRegistry(t)
	model := newScriptedModel(toolCallsResponse(t, lookupCall("call-1")), textResponse("unreachable"))
	agent, err := NewAgent(AgentConfig{
		Definition: AgentDefinition{ID: "stop-run", Tools: []ToolID{"lookup"}}, Model: model, Tools: registry, Store: NewMemoryStore(), ToolDenialContinues: true,
		ToolApprovalPolicy: ToolApprovalPolicyFunc(requireFirstCall),
	})
	if err != nil {
		t.Fatal(err)
	}
	suspended, err := agent.Run(ctx, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
	if err != nil || suspended.ToolApproval == nil {
		t.Fatalf("suspended = %+v, err = %v", suspended, err)
	}
	result, err := agent.ResumeToolApproval(ctx, ToolApprovalDecision{RunID: suspended.ID, RequestID: suspended.ToolApproval.ID, StopRun: true, DecidedAt: time.Now().UTC()})
	if result.Status != RunStatusFailed || !errors.Is(err, ErrToolApprovalDenied) || len(model.calls) != 1 {
		t.Fatalf("status = %q, err = %v, model calls = %d", result.Status, err, len(model.calls))
	}
}

func TestExpiredApprovalStillFailsContinuingAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	registry, _ := newAgentTestRegistry(t)
	model := newScriptedModel(toolCallsResponse(t, lookupCall("call-1")), textResponse("unreachable"))
	agent, err := NewAgent(AgentConfig{
		Definition: AgentDefinition{ID: "expired", Tools: []ToolID{"lookup"}}, Model: model, Tools: registry, Store: NewMemoryStore(), ToolDenialContinues: true,
		ToolApprovalPolicy: ToolApprovalPolicyFunc(approvalPolicyRequire),
	})
	if err != nil {
		t.Fatal(err)
	}
	suspended, err := agent.Run(ctx, RunInput{Messages: []Message{{Role: RoleUser, Content: "go"}}})
	if err != nil || suspended.ToolApproval == nil {
		t.Fatalf("suspended = %+v, err = %v", suspended, err)
	}
	_, err = agent.ResumeToolApproval(ctx, ToolApprovalDecision{RunID: suspended.ID, RequestID: suspended.ToolApproval.ID, DecidedAt: time.Now().UTC().Add(2 * time.Hour)})
	if !errors.Is(err, ErrToolApprovalExpired) || len(model.calls) != 1 {
		t.Fatalf("err = %v, model calls = %d", err, len(model.calls))
	}
}
