# Changelog

All notable changes to this project are documented in this file.

## Unreleased

- Add precise model cost accounting with OpenRouter-reported streaming and
  response costs, explicit unavailable outcomes for OpenAI, Anthropic, Gemini,
  Vertex AI, and compatible endpoints, an opt-in dated official pricing
  resolver, exact aggregation, durable store support, and cost-aware metrics
  and traces.

### Added

- Agent runs can recover from failed and denied tool calls.
  `AgentConfig.ToolFailurePolicy` decides whether a run continues after a
  failed call and what the model is told in place of the raw error.
  `AgentConfig.ToolDenialContinues` returns a denied call to the model, and
  `ToolApprovalDecision.StopRun` ends the run for a single decision. All three
  tool loops behave the same, and both options are off by default. The ACP
  adapter also continues when its client rejects a request, but ends the run
  when a request is cancelled or the client is lost. See
  `docs/agent-run-recovery.md`.

- `Agent.RecordFailedExchange` stores a failed request and a short note in its
  thread, so later runs can refer to it.

- `ProcessorRun.MaxSteps` tells processors the run's step limit. Choosing the
  tools shown at each step with a `ModelRequestProcessor` is now documented and
  tested behavior.

- `ContextCompactionConfig.EstimateTokens` supplies an application's own input
  token estimate.

- Add the optional ACP stdio agent adapter and an example with session
  history, streamed updates, cancellation, durable tool approval, and
  session-scoped client-provided stdio MCP servers. Approval continuations
  route their completed content through the stream-delta processor pipeline,
  the adapter timestamps approval decisions from the agent's configured clock
  (`Agent.Clock`, `lebro.SystemClock`), and a cancelled turn or dropped
  connection records a terminal denial for any pending persisted approval.

- BYOK decision models. A new `lebro.DecisionModel` contract evaluates
  application state against named questions and returns typed answers:
  `NoulQuestion` for a probability, `ChoiceQuestion` for a selected option and
  its distribution, and `ScoreQuestion` for an ordered level. The surface sits
  beside `Model.Generate` instead of inside it, so existing generative clients
  need no change. New root types include `DecisionRequest`,
  `DecisionResponse`, `DecisionCapabilities`, `DecisionImage`,
  `DecisionUsage`, `DecisionGate`, and the `DecisionError` taxonomy with
  `ErrDecision*` sentinels. `ScoreAnswer` keeps a selected level and a
  probability-weighted expected level apart, and a provider-reported
  confidence or distribution is only surfaced when the provider actually
  reported one, so a value is never fabricated. `DecisionGate.Noul` turns a
  binary answer into a deterministic `select`, `review`, or `escalate`
  recommendation and never authorizes an action on the application's behalf.

  The answer contract carries what a provider needs to be understood without
  being re-interpreted. `RefusalAnswer` is a first-class answer: a provider
  that declines a question said so, which is not a false answer and not a
  failure to reach the provider. `PredicateQuestion` and `PredicateAnswer` are
  aliases for the binary judgment, so a provider's own name for it needs no
  second meaning. Every reported confidence carries the metric it was
  computed with (`DecisionConfidenceMetric`), because two providers report a
  confidence in the same range and mean different things by it;
  `DecisionGate.ConfidenceMetric` binds a threshold to the measure it was
  written against, and an answer that reports a different measure never
  selects. `DecisionUncertainty` describes the distribution and the
  confidence of each question kind separately, so an adapter no longer
  claims a confidence for a kind its provider does not report one for.
  `DecisionResponse` separates the requested model from the resolved one and
  reports the upstream provider when a gateway names it. `DecisionTopProbability`,
  `DecisionTopTwoMargin`, and `ScoreAnswer.ExpectedIndex` compute derived
  quantities from a reported distribution without ever replacing a reported
  value.

  The new `decisions` package adapts three System One providers:
  `decisions.NewTypeSafe` (TypeSafe Jev), `decisions.NewFastino` (Fastino
  GLiDE), and `decisions.NewSubQ` (SubQ Snap-preview), and the OpenAI
  Decisions API: `decisions.NewOpenAI`. The OpenAI endpoint is a different
  protocol, with array-shaped questions and answers, a message-list input,
  and a refusal on any question, so it has its own request and response codec
  and shares only the transport. Each provider is configured
  with its own endpoint, credential, model, HTTP client, timeout, and retry
  policy, and every credential is redacted from errors, logs, and fixtures.
  The same package exposes the generic form, `decisions.NewSystemOne`, for
  providers whose System One wire schema matches this adapter: the endpoint,
  the credential placement, the model, the score field names, the
  capabilities, the retryable statuses, and the image style are all supplied
  as data, so a provider with no named adapter is reachable by configuration.
  A provider with a different wire contract needs its own adapter. The named
  constructors and the generic one return the same `*decisions.SystemOneModel`.
  Retries are bounded, honor `Retry-After`, and never switch providers.
  Capabilities belong to a model rather than to an adapter:
  `SystemOneConfig.Profiles` binds each model the adapter may serve to the
  contract it was verified against, `DecisionModel.CapabilitiesFor` reports
  it, and a request that names a model with no profile is rejected rather
  than answered under another model's rules. A reported distribution must
  cover every requested outcome and add up to one, and
  `SystemOneConfig.DistributionTolerance` covers a provider that rounds.
  SubQ image inputs are capability-gated: raw PNG, JPEG, or WebP bytes are
  encoded as one line of base64 at the HTTP boundary only, at most four images
  of at most 4 MiB each and 8 MiB in total, and an unsupported or over-limit
  image fails locally without a request. The decision surface is additive and
  requires no store migration. Opt-in live runs against a real provider use
  `LEBRO_TYPESAFE_API_KEY`, `LEBRO_FASTINO_API_KEY`, or
  `LEBRO_SUBQ_API_KEY` and are skipped without it. See `docs/decisions.md` for
  the contract and the provider capability matrix, and
  `docs/decisions-cloud-handoff.md` for the hosted deployment handoff.
  `DecisionUsage` carries a total token count for a provider that reports one
  separately.

- Anthropic-compatible endpoints. `anthropic.Config` adds `AuthToken`
  (Authorization Bearer, as OpenRouter and many gateways expect, as an
  alternative to `APIKey`), `Headers`, `Timeout`, `MaxRetries`, `ProviderID`,
  and `PricingDomain`. Both default from the `BaseURL` host. `ProviderID` is
  `openrouter` for openrouter.ai and `anthropic` otherwise. `PricingDomain` is
  `anthropic_api` only for api.anthropic.com, `openrouter` for openrouter.ai,
  and the new unpriced `anthropic_compatible`
  (`PricingDomainAnthropicCompatible`) for any other host, so a gateway is never
  estimated at Anthropic list prices. Thinking
  streamed without a signature is kept as display-only reasoning instead of
  failing the stream, and is not replayed. Non-streaming requests the SDK
  would refuse as too long now fail as invalid requests rather than
  unavailable ones. Behavior change: the adapter no longer reads
  `ANTHROPIC_BASE_URL` or other `ANTHROPIC_*` environment variables; pass
  `BaseURL` explicitly.

- Durable agent tool approvals. `AgentConfig.ToolApprovalPolicy` can allow,
  deny, or require human approval for each model-requested tool call. Required
  calls suspend before the handler starts and persist an immutable
  `ToolApprovalRequest` in the existing workflow-state contract, so Memory,
  SQLite, Postgres, and compatible runtime stores can reload the exact tool ID
  and canonical arguments after a restart. `PendingToolApproval` renders that
  request; `ResumeToolApproval` takes a `ToolApprovalDecision` (approval,
  decider, reason, and decision time) bound to that request's `RunID` and
  `ID`, so a decision cannot replace the persisted tool input. An approved call
  executes at most once: rejection, expiry, stale decisions, and an action left
  uncertain after a crash are typed errors, and uncertain actions are
  deliberately never replayed. This is an additive public API requiring the
  next minor release.

- Retry-safe execution identity for durable diagnostics. `RunInput.ExecutionID`
  distinguishes separate external executions of one logical run (queue retries,
  for example): model attempts, run events, and tool executions embed the
  value in their generated IDs and carry an `ExecutionID` field, so two
  executions sharing one logical `RunID` persist distinct, queryable rows
  while repeated persistence of one execution stays idempotent. Attempt
  indices and event sequences stay scoped per execution, filters gained an
  `ExecutionID` scope, and listings order deterministically across tied
  sequences. Memory, SQLite, and Postgres persist records in this shape (additive
  `execution_id` columns for the SQL stores); an empty value keeps the
  single-execution format and behavior unchanged.

- Opt-in tool-result capture. `AgentConfig.ToolObserver` receives a
  `ToolExecutionObservation` for every tool invocation at the actual execution
  boundary, synchronously and in execution order — including when a later
  model step fails the run. Arguments and results are immutable snapshots;
  delivery cannot re-execute a tool, observer panics are recovered,
  and nil leaves the content-free lifecycle events and diagnostics unchanged.

- Request-scoped MCP exposures can now register durable task entries:
  `RequestExposure` accepts `AsyncAgents` and `AsyncWorkflows`, each wrapping
  the synchronous adapter with `AsyncEntryOptions`. The per-request server
  registers them through the existing Tasks extension, so stateless HTTP
  deployments get the same long-running task handles as statically exposed
  servers. The new fields require `ServerConfig.Tasks` to be configured —
  resolving an exposure that uses them without it fails the request. Unlike
  statically exposed entries, task records left working by a stopped process
  are not re-launched by `RecoverTasks` (entries register per request, so
  there is nothing to recover against at boot); applications should reconcile
  working records from their own durable execution on the next
  `tasks/get`, or bound the gap with `TaskConfig.TTL`.

- Streamable HTTP MCP client lifecycle support. `mcp.Client` now offers
  `ConnectStreamableHTTP`, `ConnectionHealth`, and `Reconnect`, negotiating
  modern 2026-07-28 stateless servers and legacy initialized sessions through
  the Go MCP SDK. Stateful calls retain the SDK-managed session only for one
  client, serialize related operations, support explicit close or optional idle
  expiry, and surface missing/404 sessions as `ErrRemoteSessionLost` without
  replaying the failed operation. Application-owned tenant/principal partition
  and legacy `/sse` + `/message` remain outside this API.

- Add independent image/video/transcription/speech contracts, OpenAI and OpenRouter media adapters, image/video agent tools, and a bridge to voice sessions.
- Add bounded asset I/O, application storage hooks, optional durable video-job repositories for Memory/SQLite/Postgres, tenant scoping and safe attempt metadata. SQL stores require migration. Existing Model/Store interfaces and transcripts remain compatible.
- Add media examples and application integration guidance. Credential-free fixtures cover the adapters; live-provider verification remains opt-in. Additive public APIs require the next minor release.

- Native image and PDF message parts. A user `Message` can carry ordered
  `ContentParts` — text, image, and document (PDF) parts built with
  `NewTextPart`, `NewImagePart`, `NewDocumentPart`, and
  `NewMessageContentParts` — instead of a single content string. Every adapter
  maps parts to its provider's native input (OpenAI `image_url` and `file`
  blocks, Anthropic base64 `image` and `document` sources, Gemini and Vertex AI
  `inlineData` blobs), preserves part order and payloads, and fails with a
  normalized `*lebro.ModelError` rather than dropping a part its endpoint
  cannot represent. `Content` and `ContentParts` are mutually exclusive, only
  user messages may carry parts, and persisted transcripts keep every part
  byte-faithfully while older text-only records replay unchanged. Text file
  attachments travel as ordinary text wrapped in an XML attachment element via
  `NewTextAttachmentPart`, which XML-escapes filenames and contents, rejects
  input that cannot be represented as valid XML, and marks the span as
  user-provided attachment data without granting it instruction priority.
- Capability-based pluggable runtime storage through the new `RuntimeStore`
  contract. Applications can attach an adapter over their own database, API,
  event store, or document store and let Lebro read and write the runtime data
  it needs without adopting Lebro's schema, migrations, or full built-in
  `Store`. Advertisements (`StoreCapabilities`) must match the implemented
  capability interfaces exactly and are validated at attach time; configured
  features that need an unsupported capability fail early with a typed
  `*StoreCapabilityError` (sentinel `ErrCapabilityMissing`) instead of
  silently falling back. Reads and writes are explicit per capability —
  `TranscriptStore` (thread records plus ordered messages),
  `WorkingMemoryStore`, `WorkflowStateStore`, `ScheduleStore`,
  `ObservabilityStore`, and optional `TransactionalStore` for atomic coupled
  writes — over the existing neutral, versioned JSON record types. Adapters
  without transactions get documented sequential fallback semantics (ordered
  writes, no rollback, no `ErrConflict`). Built-in Memory, SQLite, and
  Postgres stores implement the new contract unchanged and keep every existing
  API. Agent runs attach adapters through the new `AgentConfig.RuntimeStore`
  field; see `docs/custom-storage.md` and `examples/custom-store`.
- First-class Google Vertex AI model adapter (`github.com/tesh254/lebro/vertexai`)
  for calling Vertex-hosted Gemini models through the stable v1 endpoint using
  Google Application Default Credentials. No API key is accepted or logged; the
  caller must enable the Vertex AI API and grant `roles/aiplatform.user`. The
  adapter supports text, system instructions, multi-turn messages, tool
  definitions and results, JSON-schema output, streaming, and the same Gemini
  reasoning controls as the Developer API adapter. Vertex response metadata is
  exposed through `ModelResponse.Extension`. The Gemini request/response mapping
  shared between the Developer API and Vertex AI adapters now lives in
  `internal/geminiapi`, keeping the two adapters' authentication and endpoint
  configuration independent. Deterministic unit tests use a fake HTTP transport
  with no GCP credentials.
- Durable run observability records across Memory, SQLite, and Postgres
  stores. Store-bound agent runs now persist one `ModelAttemptRecord` per
  provider attempt (provider and model identity, routed target, attempt status
  including a new `cancelled` value, token usage, finish reason, timestamps,
  safe error classification, produced message IDs, and optional
  cost/request-ID fields), one `ToolExecutionRecord` per tool invocation
  (lifecycle state, timing, redacted error data — never arguments or results),
  and every non-delta `RunEvent` as an ordered `RunEventRecord` with typed
  plugin attribution, so transcripts, attempts, tool calls, and events
  correlate through stable IDs. Records live behind an opt-in
  `ObservabilityRepositories` capability interface: existing custom `Store`
  implementations keep compiling and behave unchanged until they add support,
  built-in adapters persist observability records transactionally with the
  transcript on success, and failed or cancelled runs retain safe diagnostics
  without claiming a completed transcript. New namespaced, size- and
  depth-bounded `Metadata` attaches validated application annotations at run,
  message, attempt, tool-execution, and event scopes (`RunInput.Annotations`,
  `MessageRecord.Annotations`). Delta text, tool arguments/results, raw
  prompts, secrets, and opaque reasoning replay data are never persisted by
  default; see `docs/run-records.md`. SQLite and Postgres migrations are
  append-only (three new tables plus indexes). A runnable walkthrough lives in
  `examples/run-timeline`.

- First-class reasoning and thinking support across model calls, agent runs,
  streams, durable transcripts, observability, and HTTP. `ReasoningConfig`
  provides `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`, or an
  exact token budget; unsupported provider mappings fail loudly. Assistant
  reasoning text streams in order and is preserved with the final message;
  opaque provider replay details are stored unchanged and never exposed by
  HTTP/AI SDK transport. OpenAI-compatible/OpenRouter, Anthropic extended
  thinking, and Gemini thinking adapters map their current native controls and
  reasoning usage counters. Existing Memory, SQLite, and Postgres message JSON
  records are forward-compatible, so no SQL migration is required.

- Tool-call and JSON-schema structured-output support in the OpenAI-compatible
  chat-completions adapter (`openai`). `ModelRequest.Tools` maps to function
  tools, assistant tool-call turns and tool results map to `tool_calls` and
  `tool_call_id` continuations, `ModelRequest.OutputSchema` maps to
  `response_format: json_schema`, and streaming surfaces complete tool calls
  before the terminal delta. The adapter previously rejected every request
  carrying tools or an output schema. Request-body keys derived from the
  neutral protocol (`model`, `messages`, `stream`, `tools`, `response_format`)
  are now reserved and cannot be overridden through `ModelRequest.Extension`.

- Eight product-shaped example builds, each a standalone runnable directory
  with its own README and an adoption guide in `docs/product-builds.md`:
  `docs-support-agent` (fixed-scope RAG support bot with per-customer durable
  threads), `document-extraction` (schema-validated extraction behind one HTTP
  endpoint with typed loud failures), `refund-approval` (suspend/resume refund
  workflow gated by an approver capability), `morning-digest` (persisted cron
  with parallel fan-out joined into one brief), `helpdesk-router` (bounded
  triage network with auditable route records), `multitenant-platform` (policy
  enforcement at all four authorization points plus streamed tool-call argument
  redaction), `voice-booking` (voice turns with per-caller thread memory), and
  `ci-gated-releases` (content-hashed eval dataset where `Compare` names the
  exact regressed cases). Every example is deterministic, needs no network or
  API key, and imports no internal package, so a copied build compiles against
  the public module alone.

- Publishing notes: `docs/releasing.md` describes first-tag indexing on
  `pkg.go.dev`, including the request-indexing fallback and when to swap the
  README's relative links for versioned pkg.go.dev URLs.

- Recursive and sliding-window RAG chunkers. `NewRecursiveChunker` preserves
  text while preferring paragraph, line, then word boundaries before a rune
  fallback; `NewSlidingWindowChunker` publishes existing rune-safe fixed-window
  behavior under an explicit strategy name. Both preserve document validation,
  stable chunk IDs, provenance, metadata isolation, cancellation, and UTF-8
  rejection. `examples/rag-chunkers` demonstrates both strategies.

- Bounded agent networks. `Network` coordinates named specialist workflows via
  a provider-neutral router with explicit completion, required task and output
  handoffs,
  hop/deadline budgets, cycle detection, identity and policy propagation, typed
  route failures, route-decision events, and durable route records through the
  existing workflow-run storage contracts. Memory, SQLite, and Postgres require
  no migration. `examples/agent-network` demonstrates one deterministic route.

- Root SDK API is organized into domain files (`agent.go`, `network.go`,
  `storage.go`, `workflow.go`, `tools.go`, and related files); `api_types.go`
  holds shared aliases and constants. Public symbols and the
  `github.com/tesh254/lebro` import path remain unchanged.

- Voice integration points. A new optional `voice` package adds optional speech
  input and output around an agent without changing core orchestration: a spoken
  utterance is transcribed to a canonical user turn, the agent runs through the
  ordinary streaming pipeline, and the final reply is synthesized back to audio.
  It is off by default — nothing in the root module imports it, and the root
  module gains no provider dependency. The package supplies the provider-neutral
  edges and leaves the provider-specific work to optional adapters that implement
  `Recognizer` (speech-to-text) and/or `Synthesizer` (text-to-speech); a `Voice`
  bundles the two optional halves. A `Session`, built with `NewSession`, drives
  one voice turn end to end through `Turn` (or the separate `Transcribe` and
  `Synthesize` halves), starting the run from the final transcript via
  `TranscriptMessage` and projecting the reply with `AssistantText`. Recognition
  and synthesis stream with cancellation through `RecognitionStream` and
  `SynthesisStream`, mirroring the agent runtime's stream contract; cancelling
  the context stops the active transcription, run, or synthesis and joins its
  goroutine. Voice provider failures are a distinct `*VoiceError` (kinds
  `Recognition`, `Synthesis`, `Unsupported`, matchable with `ErrRecognition`,
  `ErrSynthesis`, `ErrUnsupported`) and are never confused with an agent
  `*AgentError`. The public surface adds the `voice` package (`Session`,
  `SessionConfig`, `Voice`, `Recognizer`, `Synthesizer`, `Speaker`, `AudioChunk`,
  `AudioFormat`, `Transcript`, `SynthesisRequest`, `TurnInput`, `TurnResult`,
  `RecognitionStream`, `SynthesisStream`, `VoiceError`, and their constructors);
  no new module dependency is introduced.
- Messaging channel adapters. A new optional `channels` package connects agents
  to conversational platforms: a platform delivers an inbound message to a
  webhook, the agent runs through the ordinary streaming pipeline, and the
  streamed reply is delivered back to the same conversation. It is off by
  default — nothing in the root module imports it, and the root module gains no
  provider dependency. The package supplies the provider-neutral edges and
  leaves the platform-specific edges to an `Adapter` (`Platform`, `Verify`,
  `Decode`, `Send`); `NewWebhookAdapter` is a generic HMAC-SHA256 webhook
  adapter that needs no platform SDK. A `Server`, built with `NewServer` and
  populated with `ExposeAgent(agent, adapters...)`, routes each agent-adapter
  pair at `/agents/{id}/channels/{platform}/webhook`. An inbound message maps
  deterministically to a durable thread through a `ThreadMapper`
  (`NamespaceThreadMapper` by default), so every message in one conversation
  lands on one persisted transcript; the sender is mapped onto a
  `lebro.Identity` and carried on the run context so a configured `Policy`
  authorizes the run, and inbound content is always a user turn. Redelivery is
  made safe by a `Deduplicator`, scoped per agent-platform route:
  `StoreDeduplicator` persists a marker per key through a `Store` (the default
  whenever a store is configured) so redelivery is recognized across a restart,
  and `MemoryDeduplicator` keeps a bounded in-process window. The
  webhook handler returns status codes a platform's retry logic can act on. The
  public surface adds the `channels` package (`Server`, `Config`, `ExposeAgent`,
  `Adapter`, `InboundMessage`, `OutboundMessage`, `ChannelIdentity`,
  `ConversationRef`, `TextFormat`, `ThreadMapper`, `NamespaceThreadMapper`,
  `Deduplicator`, `MemoryDeduplicator`, `StoreDeduplicator`, `NewWebhookAdapter`,
  and their config types); no new module dependency is introduced.
- Local Studio-style developer UI. A new optional `studio` package serves a
  local UI for exercising agents, tools, workflows, threads, and run traces
  without writing one-off debugging programs. It is off by default: nothing in
  the root module imports it, and the UI is unreachable until a caller builds
  `Studio.Handler` or calls `studio.Start`, so UI state is never a runtime
  requirement. A `Studio`, built with `studio.New`, composes the surfaces lebro
  already has rather than reimplementing them — agent runs, workflow runs,
  streaming, and thread reads are served by `httpapi` mounted under `/api`, and
  ordered run events (the run, step, model, and tool spans that record what
  happened and in what order, including tool calls, their results, and the path
  a workflow took) are read from an observability `Repository` through the new
  `studio.TraceLister` contract, which `obsv.MemoryRepository` satisfies with no
  adapter. Studio adds read-only `GET /api/studio/traces` and `GET
  /api/studio/traces/{id}`; the trace-detail route returns a run's spans as a
  timeline ordered by start time so a client renders the events top to bottom.
  The web UI is served as a static bundle embedded at build time, with a
  placeholder page when no bundle is present, so a from-source build still
  serves a usable API. `studio.Start` owns a listener and shuts down cleanly on
  context cancellation. The public surface adds the `studio` package (`Config`,
  `Studio`, `New`, `Start`, `TraceLister`, and the trace response types); no new
  module dependency is introduced. The developer UI itself lives in the separate
  `lebro-studio` project.
- Human approval gates for protected workflow steps. A new `ApprovalGate`,
  built with `NewApprovalGate`, wraps a protected `StepHandler` (typically a
  `ToolStep`) in two generated steps: a request step that suspends the run with
  a typed `ApprovalRequest` (action, resource, reason, expiry, and the reviewed
  arguments) and a guard step that resumes only with an `ApprovalDecision` and
  invokes the protected handler solely on approval. The gate reuses the existing
  durable suspend/resume machinery — the request is the suspend payload and the
  decision is the resume input — so a pending approval survives a process
  restart, and reject, approve, timeout, and invalid-decision outcomes are all
  recorded through the existing run events. The guard loads the authoritative
  request from the durable snapshot and requires the decision to echo it exactly,
  so an approved resume cannot execute arguments the approver never reviewed; the
  decision is validated against the requirement's `DecisionSchema` (compiled by
  the workflow's `SchemaCompiler`) before any protected work runs. Expiry is
  enforced deterministically at resume by comparing the decision against the
  request's TTL-derived `ExpiresAt` (a zero TTL never expires) and is evaluated
  before the approval outcome, so a late decision is always a timeout; no
  background timer is introduced. A denial fails the run with
  `ErrApprovalRejected`, a late decision with `ErrApprovalExpired`, and an
  unusable, schema-invalid, or tampered decision with
  `ErrApprovalInvalidDecision`. To let a step suspend for free-form input like an
  approval decision, the workflow executor now treats an empty suspend contract
  as "no pinned resume value" and validates only the resume input against the
  `SuspendSchema`; every existing caller publishes a non-empty contract and is
  unaffected. The public surface adds `ApprovalGate`, `NewApprovalGate`,
  `ApprovalRequest`, `ApprovalDecision`, `ApprovalRequirement`, and the three
  sentinels; no new module dependency is introduced.
- Durable schedules and recurring workflow runs. A new `Scheduler` fires
  persisted schedules whose next fire time has arrived, reusing
  `LinearWorkflow.Run` for each execution, so recurring work survives a process
  restart: due schedules are reloaded from the `Store` on every tick rather than
  held in memory. A `ScheduleRecord` carries a cron or `@every` spec (compiled by
  the standard-library-only `ParseCronSpec` — five fields plus fixed intervals),
  a `ConcurrencyPolicy` (`ConcurrencyAllow` or `ConcurrencySkip`), the workflow
  input, and the persisted `NextFireAt`/`LastFireAt`; each fire appends a
  `ScheduleExecutionRecord` to durable history with a `succeeded`, `failed`,
  `skipped`, or `missed` status, so overlapping runs dropped by the concurrency
  policy and fires elapsed during an outage are both visible after the fact.
  `Scheduler.Tick(ctx, now)` is the deterministic core (testable with a fixed
  `Clock`); `Scheduler.Start`/`Stop` wrap it in a background loop. Two new
  repositories, `ScheduleRepository` and `ScheduleExecutionRepository`, join the
  `Store` contract and are implemented by the memory, SQLite, and PostgreSQL
  adapters (append-only migrations) and enforced by `NewPolicyStore`. The public
  surface adds `Scheduler`, `SchedulerConfig`, `NewScheduler`, `TickResult`,
  `ScheduleRecord`, `ScheduleExecutionRecord`, `ScheduleFilter`, `CronSchedule`,
  `ParseCronSpec`, `WorkflowResolver`/`WorkflowMap`, and the concurrency and
  execution-status constants; no new module dependency is introduced.
- Pluggable authentication and authorization hooks. A new `Policy` contract lets
  an application allow or deny an agent run, a tool call, a workflow run, or a
  storage operation against a caller `Identity` (subject, tenant, capabilities,
  and attributes) that flows through the run context via `WithIdentity` /
  `IdentityFromContext`. The library ships no identity provider and no concrete
  policy engine — only the hook: `AgentConfig.Policy` and
  `LinearWorkflowConfig.Policy` authorize runs and their tool calls, and
  `NewPolicyStore` wraps any `Store` to authorize every repository read and write
  at method granularity. A denied operation returns a typed, auditable
  `*PolicyDenial` (matched by `errors.Is(err, ErrPolicyDenied)`) that preserves
  the caller, action, resource, and reason; agent and workflow denials are
  recorded in the run result and the terminal run event via the new
  `AgentErrorUnauthorized` / `WorkflowErrorUnauthorized` kinds and the
  `ToolExecutionUnauthorized` tool state. Identity propagates automatically into
  subagent delegations and workflow steps because they share the run context. A
  nil `Policy` allows everything, so the core library stays usable with no policy
  configured, and `AllowAllPolicy` is the explicit no-op. Nothing in the module
  gains a dependency; the contract is standard-library-only.
- Dataset evaluation, scorers, and experiment runs. The new optional `evals`
  package runs a versioned dataset against an agent or workflow, scores every
  case, and persists per-case results so two runs can be compared before a
  release. Nothing in the root module imports it, so an application that does
  not evaluate never compiles it in, and it adds no dependency beyond the lebro
  module and the standard library. `evals.Dataset.Version` is a content hash over
  the ordered, canonicalized cases rather than a caller-supplied label, so "the
  same dataset version" is a verifiable fact: editing, adding, or reordering a
  case changes the version, while reformatting a case's JSON input does not.
  `Target` is what a dataset runs against — `NewAgentTarget` adapts any
  `lebro.Workflow`, which `*lebro.Agent` implements, and `NewWorkflowTarget`
  adapts a JSON-step workflow such as `*lebro.LinearWorkflow`, so one dataset
  serves both kinds without a caller-written adapter; a case carries both an
  `Input` and `Messages`, and a target that cannot invoke a case reports
  `ErrTargetUnsupportedCase` rather than silently reshaping it. Deterministic
  rule scorers ship first and need no provider: `NewExactMatch`, `NewContains`,
  `NewRegexp`, `NewJSONEquals`, and `NewNumericRange`, each validating its
  configuration at construction so an unusable pattern or an inverted range is a
  setup error rather than a per-case surprise. `NewModelScorer` grades behind the
  existing model protocol with a caller-supplied `lebro.Model`, so no provider
  dependency enters the module; it decodes the verdict's score through a pointer
  so a grader that scored 0 stays distinguishable from one that answered
  nothing, and a model failure is reported as a scorer failure rather than a
  zero score, because an unreachable judge must not manufacture a regression. A
  scorer that errors or panics is recorded in `CaseResult.ScorerFailures` and
  leaves the target's own `Status` and `Output` untouched, with
  `ExperimentRecord` counting `TargetFailures` and `ScorerFailures` separately:
  "did the thing under test work?" and "could we measure it?" are different
  findings. A panicking scorer is recovered, so one bad judge cannot abandon the
  run or blind the other scorers on that case. Cases are dispatched across a
  bounded worker pool, but results are ordered by dataset position, so a stored
  record never depends on worker scheduling. `Compare` reports per-scorer and
  per-case deltas and returns `ErrDatasetVersionMismatch` when two records
  disagree on dataset ID or version, since comparing different question sets
  would read as a quality change while really being a change of subject; it names
  the cases whose pass state moved because two offsetting per-case changes cancel
  out in an aggregate mean. Results persist through `evals.Repository`,
  deliberately separate from `lebro.Store` so evaluation data can live in another
  database and an evaluation write can never join the transaction that persists a
  workflow step; `MemoryRepository` ships for tests and single-process use and
  returns caller-owned copies. See `examples/evals-dataset`.
- Typed Go client for the HTTP API. `httpapi.Client` calls a lebro HTTP server
  with the same result and stream contracts the in-process primitives use, so an
  application that moves an agent out of process changes how it constructs the
  call rather than how it reads the answer. It ships in the `httpapi` package
  and decodes the same wire types the server serves, so the client's contract
  cannot drift from the server's; `TestCompatClientCoversEveryRoute` fails if a
  route gains no client method. `NewClient` takes a base URL, an optional
  `*http.Client` for TLS, proxy, and pooling concerns, and a `Header` hook for
  authentication — the package ships no scheme, matching
  `ServerConfig.Middleware` on the serving side. Methods cover every route:
  `Run`, `RunStream`, `RunWorkflow`, `Health`, `ListAgents`, `ListWorkflows`,
  `GetThread`, `ListMessages`, and `OpenAPI`, with `WithThread` binding a run to
  a durable conversation and `WithCursor` and `WithLimit` paging a thread.
  Streamed runs return a `ClientStream` whose `Events`, `Cancel`, `Wait`, and
  `Drain` deliberately mirror `lebro.StreamRun`, so remote and local streaming
  read the same; the terminal event is consumed by the stream and surfaces
  through `Wait` rather than arriving on `Events`, so a caller cannot mistake it
  for another delta or miss it by breaking out of the loop early. `Cancel`
  closes the connection, which the server observes as a disconnect and turns
  into a cancelled run, and it releases the reader goroutine even when the
  caller abandons the stream without draining it. A stream that ends without a
  terminal event reports `ErrStreamIncomplete` rather than an empty success,
  because a dropped connection and a run that failed are different facts.
  Failures arrive as `*APIError` carrying the server's `ErrorCode` and
  unwrapping to the lebro sentinel that classifies it, so
  `errors.Is(err, lebro.ErrAgentToolFailure)` holds for a remote tool failure
  exactly as for a local one. A code maps to a sentinel only where every runtime
  error producing it shares one: `invalid_input` and `invalid_output` are raised
  by both agent and workflow failures, so they carry the code alone rather than
  a sentinel that would be wrong half the time, as do codes with no runtime
  counterpart. A run ended by the caller's context reports the context error it
  observed, so an elapsed deadline matches `context.DeadlineExceeded` rather
  than `context.Canceled`, preserving the distinction the runtime makes locally.
  `ContractVersion` names the wire contract, is published in the document as
  `info.x-lebro-contract-version`, and `Client.CheckCompatibility` compares
  major versions and reports `ErrIncompatibleContract` on a mismatch — called
  explicitly, never on every request, so a run does not pay for a round trip it
  did not ask for. The compatibility suite drives the real server through the
  real client rather than hand-written fixtures. See `examples/http-client`.

- Embeddable HTTP server and generated OpenAPI contract. The new optional
  `httpapi` package serves registered agents and workflows over HTTP and
  publishes the contract as an OpenAPI 3.1 document. It is absent from the core
  dependency graph and imports only the standard library and the `lebro` façade,
  so an application that does not serve HTTP never compiles it in and one that
  does gains no third-party dependency. Only explicitly registered primitives
  are routable: `NewServer` returns a server with nothing exposed, and
  `ExposeAgent` and `ExposeWorkflow` are the only ways to add a route, so a
  primitive that was not registered cannot be reached by guessing an identifier.
  Routes cover run (`POST /agents/{id}/runs`), streaming
  (`POST /agents/{id}/runs/stream`), workflow (`POST /workflows/{id}/runs`),
  thread reads (`GET /threads/{id}` and `GET /threads/{id}/messages`), listings,
  health, and the contract itself at `GET /openapi.json`. Requests supply user
  text only — message roles are fixed server-side, so a client cannot inject a
  system prompt or forge an assistant turn, and thread IDs come from the path or
  query string rather than a request body, so one caller cannot address
  another's durable conversation by naming it in a payload. Failures surface as
  stable `ErrorCode` values derived from the runtime's normalized error kinds,
  each with a fixed public message; internal error text never reaches a response
  body. The streaming route emits Server-Sent Events whose names reuse the
  `RunEventType` vocabulary and always terminates with exactly one terminal
  event, so a client distinguishes a completed run from a dropped connection,
  and closing the connection cancels the run. Streamed deltas pass through a
  `Redactor` first; a nil `Redactor` selects `DefaultRedactor`, which strips
  model-supplied tool-call arguments while passing assistant text and structured
  output through, so a zero-valued configuration streams less rather than more.
  Authentication is deliberately absent — `ServerConfig.Middleware` wraps the
  router and the package stays neutral about the scheme — and workflow resume is
  not exposed, matching the MCP server, because no durable atomic resume claim
  exists yet. The OpenAPI document is generated from the same route table that
  builds the router, so a served route cannot be missing from it; exposed
  primitives are named in their operations' descriptions and each workflow's
  declared input schema is embedded in its request body, keeping the published
  contract as precise as the runtime validation. A request to a route that
  exists but not for the requested method is answered `405` with an `Allow`
  header rather than a `404` implying the resource is absent, and `HEAD` is
  served for every `GET` route so the served surface equals the documented one.
  Non-streaming agent runs do not report token usage: `RunResult` carries no
  aggregate and an agent's `RunListener` is fixed at construction, so a
  per-request total cannot be collected without mutating state shared by
  concurrent requests; configure a `RunListener` on the agent, or use the
  streaming route, whose terminal event carries the run total summed across
  every model call. New public
  types: `httpapi.Server`, `httpapi.ServerConfig`, `httpapi.Redactor`,
  `httpapi.ErrorCode`, and the wire contracts `RunRequest`, `RunResponse`,
  `WorkflowRunRequest`, `WorkflowRunResponse`, `StreamEvent`, `ErrorResponse`,
  `ThreadResponse`, `MessageListResponse`, `HealthResponse`, and the listing
  types. A runnable example is in `examples/http-server`.

- Document ingestion, embeddings, and retrieval tools. Retrieval-augmented
  generation is assembled from provider-neutral contracts — `Document`, `Chunk`,
  `Chunker`, `EmbeddingModel`, and `Retriever` — that persist through the
  existing optional `VectorStore`. `NewIndexer` runs the ingestion pipeline:
  it chunks a document, embeds the chunks in batches, and upserts them with
  their provenance. Chunk IDs are `"<DocumentID>#<Index>"`, so re-ingesting an
  unchanged document replaces its records rather than duplicating them.
  `NewCharacterChunker` is the initial chunking strategy, measuring `Size` and
  `Overlap` in runes so a multi-byte character is never split across chunks.
  `NewVectorRetriever` answers a natural-language query by embedding it and
  searching the index, returning stable source metadata on every hit
  (`DocumentID`, `Source`, and `Index`, recorded under the reserved metadata
  keys `document_id`, `source`, and `chunk_index`); a document whose own
  metadata uses a reserved key is rejected rather than silently overwritten.
  `NewRetrievalTool` exposes a `Retriever` as an ordinary schema-backed `Tool`,
  so an agent selects retrieval through ordinary model tool-calling inside the
  existing bounded loop — no implicit context injection and no hidden agent
  behavior. Retrieval scope is configuration rather than a model's choice: the
  metadata filter is fixed at construction and is not model-settable, a
  model-supplied `top_k` is clamped (falling back from `MaxTopK` to `TopK` to
  `DefaultRetrievalTopK`, so the bound holds even when neither is configured),
  and a caller filter naming an enforced key loses to the configured value.
  Ingestion is lossless: content that is not valid UTF-8 is rejected rather than
  silently rewritten by rune conversion. Agent and workflow packages never
  reference RAG types, so the core runtime remains usable with no RAG or vector
  dependency. New public types: `Document`, `Chunk`, `Chunker`,
  `CharacterChunker`, `CharacterChunkerConfig`, `EmbeddingModel`, `Indexer`,
  `IndexerConfig`, `IndexResult`, `Retriever`, `RetrievalQuery`,
  `RetrievedChunk`, `VectorRetriever`, `VectorRetrieverConfig`, `RetrievalTool`,
  `RetrievalToolConfig`, `RAGError`, `RAGErrorKind`. New error kinds:
  `RAGErrorInvalidDocument`, `RAGErrorChunking`, `RAGErrorEmbedding`,
  `RAGErrorIndexing`, `RAGErrorRetrieval`, with matching
  `ErrRAGInvalidDocument`, `ErrRAGChunking`, `ErrRAGEmbedding`,
  `ErrRAGIndexing`, and `ErrRAGRetrieval` sentinels (all `errors.Is`-compatible,
  with `errors.As` reaching the wrapped `*ModelError` or `ErrVector*` cause). A
  runnable example is in `examples/rag-retrieval`.

- OpenAI-compatible embeddings adapter. `openai.NewEmbedder` implements
  `lebro.EmbeddingModel` against any OpenAI-compatible `/embeddings` endpoint,
  reusing the chat adapter's error classification so one retry policy covers
  both. `Dimension` is required and every response is checked against it, so a
  misconfigured dimension surfaces as an error instead of a corrupt index. The
  adapter reorders the response by each item's declared index rather than
  trusting wire order, and rejects a response whose count, indices, or vector
  widths do not match the request, so a provider that drops or truncates an item
  fails loudly rather than writing misaligned vectors. `RequestDimension` opts
  into sending the `dimensions` parameter for models that support reduction.
  New public types: `openai.Embedder`, `openai.EmbedderConfig`.

- Supervised agent delegation. `NewSubagent` exposes an `Agent` (or any
  `Workflow`) as a named, schema-backed capability that a supervising agent can
  delegate focused work to. A `Subagent` implements `Tool`, so registering one
  in a `ToolRegistry` and listing its ID in the supervisor's definition is
  sufficient: selection happens through ordinary model tool-calling, and the
  delegation reuses the existing execution boundary for input and output schema
  validation, panic containment, and per-agent tool allow-listing. The default
  delegation contract takes a required `task` and optional `context` string and
  returns the child's `agent_id`, `run_id`, `status`, and `output`; both schemas
  are overridable. Delegated runs are bounded independently of the parent:
  `MaxSteps` narrows the child's step budget without mutating the target agent,
  and `Deadline` is layered on the parent context so a child that exhausts its
  own budget fails the delegation while the parent stays live. Thread context is
  isolated by default — a delegated run sees only its task — with `ShareThread`
  and `ShareMetadata` opting into sharing per subagent rather than per call.
  Parent and child runs stay correlated through the run event stream: child
  events carry `ParentRunID`, `ParentStepID`, and `ParentStep` identifying the
  delegating step, while the child run ID is namespaced under the parent run so
  the two are never conflated. Nesting is permitted and bounded per level; there
  is no global depth cap. New public types: `Subagent`, `SubagentConfig`,
  `SubagentError`, `SubagentErrorKind`. New error kinds:
  `SubagentErrorInvalidInput`, `SubagentErrorRunFailed`,
  `SubagentErrorCancelled`, with matching `ErrSubagentInvalidInput`,
  `ErrSubagentRunFailed`, and `ErrSubagentCancelled` sentinels (all
  `errors.Is`-compatible). A runnable example is in
  `examples/supervised-delegation`.

- Provider-neutral vector storage contracts and initial adapters. A new
  `VectorStore` interface provides index management, embedding upsert/delete,
  and cosine-similarity search with metadata filtering and score thresholds.
  The interface is intentionally separate from `Store` so agent and workflow
  packages remain usable with no vector dependency. New types:
  `EmbeddingRecord`, `VectorMetadataFilter`, `SimilarityQuery`,
  `SimilarityResult`. New errors: `ErrVectorNotFound`,
  `ErrVectorAlreadyExists`, `ErrVectorInvalidDimension`,
  `ErrVectorInvalidInput` (all `errors.Is`-compatible). A shared
  `VectorContractSuite` runs adapter-neutral tests covering index lifecycle,
  round-trips, dimension validation, delete semantics, similarity ordering,
  metadata filtering, score thresholds, defensive copies, invalid input, and
  context cancellation. Three adapters ship: `MemoryVectorStore` (brute-force
  cosine, for tests and local development), `SQLiteVectorStore` (vectors as
  JSON TEXT, brute-force in Go, separate schema migrations via
  `vector_schema_migrations` table), and `PostgresVectorStore` (pgvector
  extension, cosine distance via `<=>` operator, separate schema migrations).
  PostgreSQL vector tests are gated by `LEBRO_POSTGRES_TEST_DSN`. New
  dependency: `github.com/pgvector/pgvector-go` (pure Go, no CGO). A runnable
  example is in `examples/vector-search`.

- Bounded parallel fan-out and join for linear workflows. A `StepDefinition`
  may declare a `FanOut` with `Branches` (each with a `Name`, optional
  `InputMapper`, and ordered `Steps`), `MaxParallel` (bounds active branches),
  and `FailurePolicy` (`FanOutFailFast` cancels siblings after the first child
  failure; `FanOutCollectAll` lets every branch finish). The executor runs
  branches concurrently within the configured bound and joins their outputs in
  declaration order as a JSON array of `{"name":"...","output":...}` objects,
  independent of completion timing. `WorkflowRunResult.FanOut` exposes each
  child branch's terminal state and the join outcome; the persisted snapshot
  carries the same records. Fan-out steps must not declare a `Handler`,
  `OutputSchema`, `SuspendSchema`, `Retry`, or conditional `Branches`.
  Suspend within a fan-out child is rejected at runtime as an invalid output.
  Conditional branches inside fan-out children are supported. New error kinds:
  `WorkflowErrorFanOutBranchFailed`, `WorkflowErrorFanOutInputMapperFailed`,
  `WorkflowErrorInvalidFanOutInput` (with matching sentinels). The run emitter
  is now thread-safe so concurrent child step events maintain monotonic
  sequencing. The snapshot envelope version is bumped to `4` and adds the
  optional `fan_out` field; readers tolerate `0`, `1`, `2`, and `3` as legacy.
  New public types: `FanOut`, `FanOutBranch`, `FanOutFailurePolicy`,
  `FanOutInputMapper`, `FanOutBranchResult`, `FanOutJoinResult`.

- Conditional branching for linear workflows. A `StepDefinition` may declare
  `Branches` (each with a `Name`, pure-Go `BranchPredicate`, and ordered
  `Steps`) plus an optional `Default` branch name. When the executor reaches a
  branching step it validates the input against the step's `InputSchema`,
  evaluates each predicate in declared order, selects the first match (or the
  default when no predicate matches), emits a `RunEventBranchSelected`
  ("branch_selected") event carrying the branch name, and runs that branch's
  steps. The selected branch's entry `StepID` is appended to the run `Path`
  (`WorkflowRunResult.Path` and `WorkflowRunRecord.Path`) so the route is
  inspectable and resumable. Branching steps must not declare a `Handler`,
  `OutputSchema`, `SuspendSchema`, or `Retry`; branches must have unique
  non-empty names, at least one step, and non-nil conditions. `Default` must
  name a declared branch. All step IDs (top-level and nested) must be unique
  across the workflow. New error kinds: `WorkflowErrorNoBranchMatched`,
  `WorkflowErrorBranchConditionFailed`, `WorkflowErrorInvalidBranchInput`
  (with matching `ErrWorkflowNoBranchMatched`,
  `ErrWorkflowBranchConditionFailed`, `ErrWorkflowInvalidBranchInput`
  sentinels). The executor uses a frame-stack model so branch steps, nested
  branches, suspend/resume within a branch, and durable persistence all
  coexist. The snapshot envelope version is bumped to `3` and adds the
  optional `path` field; readers tolerate `0`, `1`, and `2` as legacy. SQLite
  and PostgreSQL storage adapters add a `path` column to `workflow_runs`.

- Suspend and resume from durable snapshots. A linear workflow step handler
  can suspend the run by returning a `*SuspendError` wrapping a
  `SuspendSignal` (matched via `errors.Is(err, ErrWorkflowSuspend)`). The
  executor validates the signal's `Contract` against the step's new
  `StepDefinition.SuspendSchema` and persists a suspend snapshot plus a
  `RunStatusSuspended` run record; `WorkflowRunResult.Suspend` carries the
  validated contract and opaque payload. `LinearWorkflow.Resume` loads the
  suspended run and latest suspend snapshot from the bound `Store`, validates
  `WorkflowResumeInput.Input` against the persisted contract, and runs the
  remaining steps without re-executing completed ones. Invalid resume input
  returns `ErrInvalidResumeInput` before any step runs or persistence occurs,
  so the suspended snapshot is not corrupted. Resuming a non-suspended run
  returns `ErrNotSuspended`; resuming without a bound `Store` returns
  `ErrWorkflowResumeRequiresStore`. Two new run events, `RunEventSuspended`
  ("run_suspended") and `RunEventResumed` ("run_resumed"), mark the suspend
  and resume boundaries; both are non-terminal. The snapshot envelope version
  is bumped to `2` and adds the optional `suspend` field; readers tolerate
  `0` and `1` as legacy.

- Durable conversation threads. `AgentConfig.Store` optionally binds an agent
  to a `Store` so that conversation history survives across runs. When set
  and `RunInput.ThreadID` is non-empty, the agent loads prior messages from
  the thread, prepends them to the model request, and appends the new
  transcript on success. Failed runs leave no messages, so the thread's
  message sequence stays valid. When `Store` is nil or `ThreadID` is empty,
  agent behavior is unchanged. The thread is auto-created on the first
  successful run if it does not already exist.
- Thread namespace and ownership fields. `ThreadRecord` carries optional
  `Namespace` and `OwnerID` fields for multi-tenant and embedding
  applications. Both default to empty strings and do not affect repository
  behavior when unset. SQLite and PostgreSQL migrations add the columns
  idempotently; the in-memory adapter handles them via struct copy.
- Initial public contracts for agent-runtime primitives.
- Replaceable JSON Schema Draft 2020-12 validation for tool inputs and outputs.
- Deterministic model fixtures, assertions, streams, and provider contract tests
  for repository tests and examples.
- Provider-neutral text, tool-call, and structured-output model protocol with
  opaque vendor extensions and typed error mapping.
- Schema-backed tool registration and execution with request metadata,
  cancellation, and distinct normalized failure states.
- OpenAI-compatible text-generation model adapter with authenticated HTTP
  requests, timeouts, opaque request extensions, typed error translation, and
  recorded-HTTP contract tests.
- Bounded tool-using agent loop that combines instructions, caller messages, and
  tool schemas into model requests; appends tool calls and tool results to the
  conversation in canonical order; enforces configurable maximum steps and
  deadlines; and returns typed failures for unknown tools, invalid arguments,
  tool failures, provider failures, step-limit exhaustion, and cancellation.
- Schema-constrained structured output for the agent loop. `AgentConfig.OutputSchema`
  and `RunInput.OutputSchema` (per-run override) request a final JSON value that
  conforms to a caller-supplied schema; the agent forwards the schema to the
  model adapter on every step and validates the final assistant payload locally
  via `AgentConfig.SchemaCompiler`. Missing or schema-invalid final output
  returns `AgentErrorInvalidStructuredOutput`. `RunResult.StructuredOutput` and
  `RunResult.DecodeStructuredOutput` expose the validated typed result. Tool use
  and a structured final response compose in a single run.
- Deterministic run record for agent lifecycle events: run start/finish, model
  request start/finish, tool-call requested, tool started/finished, and
  terminal events (succeeded, failed, cancelled). Events carry stable run/step
  IDs, monotonic sequence numbers, timestamps, durations, model usage, and error
  summaries. A RunListener interface and RunRecorder collector capture
  events without requiring an observability backend. Injectable Clock and
  IDSource make event streams reproducible across runs with the same fixture.
- Typed linear workflow execution. `LinearWorkflow` composes ordered, named
  steps (`Step`) whose handlers implement `StepHandler` (or `StepHandlerFunc`
  for ordinary Go functions). Each step declares optional JSON Schemas for its
  input and output; the executor compiles them once and validates every
  handoff: a step's input is validated against its `InputSchema` before the
  handler runs, and the handler's output is validated against its
  `OutputSchema` before passing it to the next step. A failed step stops the
  workflow and the returned `*WorkflowError` identifies the failing step by
  1-indexed position and declared ID. Workflow and step lifecycle records
  (`step_started`, `step_finished`) flow through the existing `RunListener` /
  `RunRecorder` event model, ordered and correlated to one run ID. `WorkflowRunInput`
  and `WorkflowRunResult` carry raw JSON input and output; `DecodeOutput`
  unmarshals the final step result into a caller-supplied value.
- Configurable retry policies for workflow steps. `StepDefinition.Retry`
  optionally binds a `RetryPolicy` (`Attempts`, `Delay`, `Retryable`) to a
  step so transient handler failures are retried instead of failing the whole
  run. `Attempts` is the maximum total attempts (1 = no retry); `Delay` is a
  fixed wait applied before each retry; `Retryable` is a predicate that
  selects which handler errors are retried (`DefaultRetryable` rejects
  context cancellation and deadline errors and accepts all other handler
  errors). Validation errors (invalid step input/output), panics, and context
  cancellation are never retried. Each retry attempt past the first emits
  `step_attempt_started` and `step_attempt_finished` events carrying the
  1-indexed `Attempt` number and the waited `Delay`, between the existing
  `step_started` and `step_finished` events. `WorkflowRunInput.RetryOverrides`
  optionally overrides the per-step policy for a single run, keyed by
  `StepID`: an override with `Attempts == 1` disables retry for that run,
  while an override with `Attempts > 1` enables or changes retry. Invalid
  override values (e.g. `Attempts < 1`) fail the run as a step failure.
- Agent and registered-tool workflow step adapters. `NewAgentStep` turns a
  workflow value into an agent user message and returns structured output or
  final assistant text as JSON; it forwards workflow context, thread ID, and
  metadata. `NewToolStep` invokes a schema-checked `RegisteredTool` with the
  workflow value as arguments and returns validated output. Nested agent run
  events now carry parent workflow run and step correlation fields.
- File-backed SQLite storage. `NewSQLiteStore` opens a pure-Go SQLite database
  (via `modernc.org/sqlite`, no CGO) at a caller-supplied DSN and implements
  the same `Store` and repository contracts as the in-memory adapter:
  threads, messages, workflow runs, and workflow snapshots survive process
  restarts. `Migrate` installs the schema atomically and idempotently; a
  failed migration rolls back and leaves the database in its prior state with
  an actionable error. Concurrent writers serialize on SQLite's transactional
  locking, with lock contention over the busy timeout surfaced as
  `ErrConflict` for callers to retry. A shared storage contract suite in the
  test kit runs against both adapters to keep the memory and durable
  implementations behaviorally aligned.
- PostgreSQL storage. `NewPostgresStore` opens a pure-Go PostgreSQL
  connection pool (via `github.com/jackc/pgx/v5`, no CGO) for production
  deployments where multiple processes share threads and workflow state.
  It implements the same `Store` and repository contracts as the in-memory
  and SQLite adapters: threads, messages, workflow runs, and workflow
  snapshots survive connection pool close/reopen. `Migrate` installs the
  schema atomically and idempotently using a `schema_migrations` version
  table; a failed migration rolls back and leaves the database unchanged
  with an actionable error. Transactions use `READ COMMITTED` isolation;
  serialization failures (SQLSTATE 40001) and lock timeouts (55P03) surface
  as `ErrConflict` for callers to retry, and foreign-key violations (23503)
  map to `ErrNotFound`. Required indexes (`idx_messages_thread_seq`,
  `idx_workflow_snapshots_run_seq`) and migration versioning are documented
  in the README. The adapter passes the shared storage contract suite when
  `LEBRO_POSTGRES_TEST_DSN` is set to a disposable database.
- Durable workflow run snapshots. `LinearWorkflowConfig.Store` optionally
  binds a linear workflow to a `Store` so run state survives at safe step
  boundaries. When set, the executor persists the run record as `Running`
  before the first step, and after every successful step writes a
  `WorkflowSnapshotRecord` plus an updated `WorkflowRunRecord` inside one
  `Store.Transaction` so the boundary is atomic. A persistence failure fails
  the run with `WorkflowErrorStepFailed` wrapping the storage error, so a
  process restart never observes a partially persisted step. `WorkflowRunRecord`
  now carries `CurrentStep`, `CurrentStepID`, `StepOutputs` (ordered completed
  outputs), `Failure` (`*WorkflowFailureData` with kind, step, step ID, and
  message), and `WorkflowVersion` (the opaque definition/version reference from
  `WorkflowDefinition.Version`). `WorkflowSnapshotRecord` carries
  `SchemaVersion` (the executor writes `1`; readers tolerate `0` as legacy).
  A new `ListWorkflowRuns(context.Context, WorkflowRunFilter, PageRequest)`
  method on `WorkflowRunRepository` lists runs for inspection, optionally
  filtered by `WorkflowID` and `Status`. SQLite and PostgreSQL add append-only
  migrations for the new columns; the in-memory adapter handles them via
  struct copy. When `Store` is nil, workflow behavior is unchanged.
- Token and event streaming with cancellation. `StreamingModel` extends the
  provider-neutral `Model` interface with `Stream`, which returns a
  `StreamReader` over ordered `StreamDelta` values (text, tool calls,
  structured output, terminal finish reason, usage). `AsStreamingModel`
  adapts a `Model` into a `StreamingModel` when the concrete value implements
  `Stream`, returning nil otherwise so callers fall back to `Generate`.
  `Agent.RunStream` runs the bounded agent loop against a `StreamingModel`
  and returns a `StreamRun` handle: the caller drains `Deltas` (a
  `<-chan StreamDelta`) in real time, then calls `Wait` (or `Drain`) for the
  terminal `RunResult` and error. The caller must `defer` `StreamRun.Cancel`
  so goroutine and channel resources are released even when the stream is
  abandoned before completion; closing the consumer does not leak goroutines.
  Cancellation propagates through the provider stream, tool execution, and the
  loop itself: cancelling the context (or calling `StreamRun.Cancel`) stops
  active work, closes the delta channel, and returns a result with status
  `RunStatusCancelled` wrapping `ErrAgentCancelled`. A `RunEventDelta`
  (`"model_delta"`) run event is emitted for each delta and flows through the
  existing `RunListener` / `RunRecorder` infrastructure. Streaming and
  non-streaming runs produce equivalent final records: when the configured
  model does not implement `StreamingModel`, `RunStream` falls back to
  `Generate` and emits a single delta per step. The OpenAI-compatible adapter
  implements `StreamingModel` over Server-Sent Events, mapping text deltas,
  usage, finish reasons, and error events into the neutral protocol.

### Changed

- Context compaction no longer counts every serialized byte as a token. The
  built-in estimate uses three bytes per token and an allowance for images and
  PDFs, and corrects its text share from provider-reported usage during a run.
  Text-heavy runs with `ContextCompaction` configured will usually summarize
  later than before and accept requests they used to refuse, which a provider
  can still reject. Very small images count for more than before. Set
  `EstimateTokens` to keep a stricter estimate. Summary requests no longer include encoded images or PDFs.

- The CI coverage gate is now a ratchet instead of a hard 100% requirement.
  `scripts/check-coverage.sh` fails when total statement coverage drops below
  the recorded baseline in `scripts/coverage-baseline`, suggests moving the
  gate forward when coverage grows, and accepts `--update` to do so; any other
  flag-shaped argument is rejected rather than treated as a profile filename.
  `make check` runs the test suite once through the script instead of twice.

- The release workflow anchors the created release at the merged pull
  request's merge commit rather than the pull_request event's test-merge SHA,
  paginates tag listing before computing the next version instead of reading
  only the first hundred tags, and serializes publishes under a `release`
  concurrency group so two merged PRs cannot race to the same tag. A stray
  `.gitignore` entry that matched any directory named `streaming` was removed.

### Fixed

- Tool IDs that Anthropic, Gemini, or Vertex AI do not accept as names, such as
  `web.extract`, no longer reach the provider unchanged. These adapters now send
  an accepted name and translate returned calls back, in `Generate` and
  `Stream`, as the OpenAI-compatible adapter already did. Applications and
  stored history keep the original tool ID. For Gemini and Vertex AI this also
  covers IDs that start with a digit or a dash, such as many UUIDs, and IDs
  longer than 64 characters. The names sent by the OpenAI-compatible adapter are
  unchanged.

- The ACP adapter stores a denial when a turn is cancelled or the client
  disconnects while a permission request is open. The request previously stayed
  pending, so it could still be approved after the client had gone.

- OpenAI-compatible streaming no longer emits duplicated tool calls when a
  provider repeats the `tool_calls` finish reason while trailing usage
  arrives. The accumulated builders are completed exactly once, so each
  intended call is emitted once with a single terminal, and the received
  usage, accounting, and request identity survive — instead of the runtime
  rejecting a duplicated call ID before any tool executed.

- Stream aggregation failures now carry a typed cause. Duplicate or invalid
  tool calls at the runtime aggregation boundary — native streaming and the
  synthesized-delta path that wraps non-streaming models after processors —
  surface as `ModelErrorMalformedResponse` discoverable through `errors.As`
  despite the broad `AgentError` wrapper, with the original cause and the
  partial response retained. Deliberately deterministic, so retry policy
  treats them as non-retryable; transport, timeout, cancellation, and
  processor classifications are unchanged.

- Failed model calls retain the usage, accounting, and finish reason the
  provider already reported. The durable failed attempt record and the
  `model_finished` failure event keep the observed metadata (including the
  provider request ID and a reported zero cost, which stays distinguishable
  from an unknown cost) while preserving the failed or cancelled status.
  Failures that received no metadata stay explicitly unknown, no cost is
  resolved on the failure path, and earlier successful attempts are never
  overwritten.

- OpenAI adapters no longer report a canceled or timed-out request as an HTTP
  status error. When a request is canceled while the error body of a failed
  response is still being read, both the chat and embeddings adapters classified
  the failure from the status code alone, so an abandoned request surfaced as a
  retryable `ModelErrorUnavailable` and `errors.Is(err, context.Canceled)` did
  not hold. The shared classifier now routes a read failure caused by
  cancellation or an elapsed deadline through the transport classifier, matching
  the behavior callers already get when the request itself is interrupted.
