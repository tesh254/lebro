# Agent run recovery

By default one failed or denied tool call ends an agent run, and a failed run
leaves nothing in its thread. The options below let a run continue and keep the
conversation intact. All are off unless you set them, and all behave the same
for `Run`, `RunStream`, and `ResumeToolApproval`.

## Continue after a tool failure

`AgentConfig.ToolFailurePolicy` receives each failed call and decides whether
the run continues.

```go
policy := lebro.ToolFailurePolicyFunc(func(_ context.Context, failure lebro.ToolFailure) (lebro.ToolFailureDecision, error) {
	if failure.Consecutive >= 3 {
		return lebro.ToolFailureDecision{}, nil // stop the run
	}
	switch failure.State {
	case lebro.ToolExecutionInvalidInput, lebro.ToolExecutionNotFound:
		// The handler never ran, so the model can safely try again.
		return lebro.ToolFailureDecision{Continue: true}, nil
	}
	if readOnly[failure.ToolID] {
		return lebro.ToolFailureDecision{Continue: true, Message: "The lookup failed. Try again later or answer without it."}, nil
	}
	return lebro.ToolFailureDecision{}, nil // a write may have taken effect
})
```

When the run continues, the model receives `Message` as the tool result, or
fixed text for the failure state when it is empty. It never receives the
original error, which can contain internal addresses or provider detail. The
`tool_finished` event keeps the failure state and error.

For any state other than `invalid_input`, `not_found`, and `unauthorized`, the
handler may have started. Continue after a failed write only when repeating it
is safe.

`Consecutive` counts failed calls in a row and carries across an approval pause.
A cancelled call always stops the run, and `MaxSteps` still limits the total.
If the policy itself returns an error, the run fails with both errors.

## Continue after a denial

Set `AgentConfig.ToolDenialContinues` to return a denied call to the model as a
tool result. It covers a `ToolApprovalDeny` from the policy and a person's
decision passed to `ResumeToolApproval`. The handler never starts. The stored
decision stays denied, and a second decision for the request is stale. The run
emits `tool_finished` with the state `unauthorized` and no `tool_started`.

An expired request still fails the run. Set `ToolApprovalDecision.StopRun` when
you record a denial for someone who has left, such as a closed session, so the
agent does not keep working for nobody.

If the process stops after a reviewer's denial is stored but before the run
finishes, the run is not resumed and later decisions are stale. Repeating it
automatically could run later tools twice, so start a new run.

## Keep a failed request in the thread

A failed run stores no messages, so a later "try again" has nothing to refer
to. Once your application has given up on a run, record it:

```go
err := agent.RecordFailedExchange(ctx, lebro.FailedExchange{
	ThreadID: threadID,
	RunID:    runID,
	Messages: input.Messages,
	Note:     "The report service was unavailable.",
})
```

This stores the user messages and the note as an assistant message. The model
reads the note on later runs, so leave internal detail out of it. Call it after
the last attempt. Repeating the call is safe, and it does nothing if the run
already stored messages. The built-in SQLite and Postgres stores do not keep
`Annotations` on messages.

## Choose tools for each step

A `ModelRequestProcessor` can shorten `Request.Tools` before each model call.
This keeps a large toolset out of every request and lets a tool-search tool add
matches for the next step.

The processor controls what the model is shown. It does not change what the
agent may run:

- A tool that is in the agent's definition but left out of the request still
  executes if the model calls it.
- A tool outside the definition never executes, even when a processor adds it.

To prevent a tool from running, leave it out of the definition or deny it with
a `Policy`.

`ProcessorRun.MaxSteps` identifies the last step. Removing every tool when
`Step` equals `MaxSteps` asks the model to answer instead of failing with
`ErrAgentStepLimitExhausted`. Some providers may reject a request whose history
contains tool calls but which lists no tools, so test this with yours.
