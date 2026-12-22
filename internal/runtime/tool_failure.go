package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// ToolFailure describes one failed tool call to a ToolFailurePolicy. Err is the
// original error and may contain handler or provider detail that is unsuitable
// for a model; a policy decides what the model may see.
type ToolFailure struct {
	RunID       RunID
	ExecutionID string
	Step        int
	StepID      StepID
	ThreadID    ThreadID
	ToolCallID  string
	ToolID      ToolID
	// State classifies the failure. A not_found, invalid_input, or
	// unauthorized call never reached its handler. For every other state the
	// handler may have started, so an external effect may already have
	// happened.
	State ToolExecutionState
	Err   error
	// Consecutive counts failed calls in a row, including this one. A
	// successful call resets it. It survives a durable approval pause.
	Consecutive int
	Metadata    map[string]string
}

// ToolFailureDecision tells the runtime what to do after a failed tool call.
// Its zero value stops the run.
type ToolFailureDecision struct {
	// Continue returns the failure to the model as a tool result and lets the
	// run carry on with the next call or model step.
	Continue bool
	// Message is the explanation given to the model. Empty uses fixed text for
	// the failure state. The original error is never sent to the model when a
	// run continues, so include any safe detail here.
	Message string
}

// ToolFailurePolicy decides whether a run continues after a failed tool call.
// Without one, any failed call fails the run. The policy is not consulted for a
// cancelled call or after the run's context has ended: those always stop.
// Continuing still consumes steps, so MaxSteps bounds repeated failures.
type ToolFailurePolicy interface {
	EvaluateToolFailure(context.Context, ToolFailure) (ToolFailureDecision, error)
}

// ToolFailurePolicyFunc adapts a function to ToolFailurePolicy.
type ToolFailurePolicyFunc func(context.Context, ToolFailure) (ToolFailureDecision, error)

func (f ToolFailurePolicyFunc) EvaluateToolFailure(ctx context.Context, failure ToolFailure) (ToolFailureDecision, error) {
	if f == nil {
		return ToolFailureDecision{}, nil
	}
	return f(ctx, failure)
}

// recoverToolFailure asks the configured policy about one failed call. It
// returns the tool result that replaces the raw failure when the run may
// continue, or the error that ends the run.
func (a *Agent) recoverToolFailure(ctx context.Context, failure ToolFailure) (Message, *AgentError) {
	stop := toolExecutionAgentError(failure.Step, ToolExecutionResult{ToolID: failure.ToolID, State: failure.State, Err: failure.Err})
	if a.toolFailurePolicy == nil || isNilInterface(a.toolFailurePolicy) || ctx.Err() != nil {
		return Message{}, stop
	}
	failure.Metadata = cloneMetadata(failure.Metadata)
	decision, err := a.toolFailurePolicy.EvaluateToolFailure(ctx, failure)
	if err != nil {
		stop.Err = errors.Join(stop.Err, fmt.Errorf("lebro: evaluate tool failure for %q: %w", failure.ToolID, err))
		return Message{}, stop
	}
	if !decision.Continue {
		return Message{}, stop
	}
	message := decision.Message
	if message == "" {
		message = defaultToolFailureMessage(failure.State)
	}
	return toolNoticeMessage(failure.ToolCallID, failure.ToolID, string(failure.State), message), nil
}

func defaultToolFailureMessage(state ToolExecutionState) string {
	switch state {
	case ToolExecutionInvalidInput:
		return "The arguments do not match the tool's input schema. Correct them or ask for the missing information."
	case ToolExecutionNotFound:
		return "This tool is not available."
	case ToolExecutionUnauthorized:
		return "This tool call is not permitted."
	case ToolExecutionInvalidOutput:
		return "The tool ran but returned an unusable result. It may have taken effect."
	default:
		return "The tool failed. It may have taken effect."
	}
}

const toolDeniedState = "denied"

// denyToolCall answers a call that was refused and never started. It emits a
// tool_finished event without a tool_started event, so a listener that saw the
// request also sees how it ended.
func (a *Agent) denyToolCall(emitter *runEmitter, runID RunID, step int, stepID StepID, call ModelToolCall, byReviewer bool) Message {
	denied := failedToolExecution(call.ToolID, ToolExecutionUnauthorized, ErrToolApprovalDenied)
	emitter.emitToolFinished(runID, step, stepID, a.clock.Now(), call.ID, call.ToolID, denied.State, denied.Err)
	message := "This tool call is not allowed. It did not run."
	if byReviewer {
		message = "The person reviewing this tool call declined it. It did not run. Do not repeat the same request."
	}
	return toolNoticeMessage(call.ID, call.ToolID, toolDeniedState, message)
}

// toolNoticeMessage builds a tool result carrying runtime-controlled text in
// the same shape as toolResultMessage uses for failures.
func toolNoticeMessage(callID string, toolID ToolID, state, message string) Message {
	// Marshalling a map of strings cannot fail.
	encoded, _ := json.Marshal(map[string]string{
		"error":   message,
		"state":   state,
		"tool_id": string(toolID),
	})
	return Message{Role: RoleTool, ToolCallID: callID, Content: string(encoded)}
}
