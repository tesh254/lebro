package acp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tesh254/lebro"
	lebrojsonschema "github.com/tesh254/lebro/jsonschema"
)

// denyTestModel asks for the write tool once, then answers.
type denyTestModel struct{ calls int }

func (m *denyTestModel) Generate(context.Context, lebro.ModelRequest) (lebro.ModelResponse, error) {
	m.calls++
	if m.calls > 1 {
		return lebro.ModelResponse{Message: lebro.Message{Role: lebro.RoleAssistant, Content: "done"}, FinishReason: lebro.FinishReasonStop}, nil
	}
	calls, err := lebro.NewModelToolCalls(lebro.ModelToolCall{ID: "call-1", ToolID: "write", Arguments: json.RawMessage(`{}`)})
	return lebro.ModelResponse{Message: lebro.Message{Role: lebro.RoleAssistant, ToolCalls: calls}, FinishReason: lebro.FinishReasonToolCalls}, err
}

type denyTestTool struct{ executions *int }

func (denyTestTool) Definition() lebro.ToolDefinition {
	return lebro.ToolDefinition{ID: "write", InputSchema: json.RawMessage(`{"type":"object"}`)}
}

func (d denyTestTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	*d.executions++
	return json.RawMessage(`{}`), nil
}

// denyFixture returns a server and an agent suspended on the write tool. The
// agent is configured to continue after denials.
type denyFixture struct {
	server     *Server
	agent      *lebro.Agent
	store      lebro.Store
	model      *denyTestModel
	suspended  lebro.RunResult
	executions int
}

func newDenyFixture(t *testing.T) *denyFixture {
	t.Helper()
	f := &denyFixture{model: &denyTestModel{}, store: lebro.NewMemoryStore()}
	registry, err := lebro.NewToolRegistry(lebrojsonschema.NewCompiler())
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(denyTestTool{executions: &f.executions}); err != nil {
		t.Fatal(err)
	}
	config := lebro.AgentConfig{
		Definition: lebro.AgentDefinition{ID: "deny", Tools: []lebro.ToolID{"write"}}, Model: f.model, Tools: registry, Store: f.store, ToolDenialContinues: true,
		ToolApprovalPolicy: lebro.ToolApprovalPolicyFunc(func(context.Context, lebro.ToolApprovalInvocation) (lebro.ToolApprovalResolution, error) {
			return lebro.ToolApprovalResolution{Outcome: lebro.ToolApprovalRequire}, nil
		}),
	}
	f.agent, err = lebro.NewAgent(config)
	if err != nil {
		t.Fatal(err)
	}
	f.suspended, err = f.agent.Run(t.Context(), lebro.RunInput{Messages: []lebro.Message{{Role: lebro.RoleUser, Content: "go"}}})
	if err != nil || f.suspended.ToolApproval == nil {
		t.Fatalf("suspended = %+v, err = %v", f.suspended, err)
	}
	f.server, err = NewServer(ServerConfig{AgentConfig: &config})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *denyFixture) storedStatus(t *testing.T) lebro.RunStatus {
	t.Helper()
	run, err := f.store.WorkflowRuns().GetWorkflowRun(t.Context(), f.suspended.ID)
	if err != nil {
		t.Fatal(err)
	}
	return run.Status
}

// TestDenySuspendedNeverContinuesTheRun covers a turn that ended before its
// approval request was answered. The denial is cleanup, so an agent that
// continues after denials must still stop.
func TestDenySuspendedNeverContinuesTheRun(t *testing.T) {
	t.Parallel()
	f := newDenyFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := f.server.denySuspended(ctx, f.agent, f.suspended, "session ended")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != lebro.RunStatusFailed || f.storedStatus(t) != lebro.RunStatusFailed || f.model.calls != 1 || f.executions != 0 {
		t.Fatalf("status = %q, stored = %q, model calls = %d, executions = %d, want the run to end", result.Status, f.storedStatus(t), f.model.calls, f.executions)
	}
}

// TestDenySuspendedKeepsLandedApproval asserts late cleanup cannot undo an
// approval that already took effect.
func TestDenySuspendedKeepsLandedApproval(t *testing.T) {
	t.Parallel()
	f := newDenyFixture(t)
	request := f.suspended.ToolApproval
	if _, err := f.agent.ResumeToolApproval(t.Context(), lebro.ToolApprovalDecision{RunID: request.RunID, RequestID: request.ID, Approved: true, DecidedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.server.denySuspended(t.Context(), f.agent, f.suspended, "session ended"); err != nil {
		t.Fatal(err)
	}
	if got := f.storedStatus(t); got != lebro.RunStatusSucceeded || f.executions != 1 {
		t.Fatalf("stored = %q, executions = %d, want the approved run unchanged", got, f.executions)
	}
}
