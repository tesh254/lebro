package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func failedExchangeAgent(t *testing.T, store Store, responses ...scriptedResponse) (*Agent, *scriptedModel) {
	t.Helper()
	model := newScriptedModel(responses...)
	agent, err := NewAgent(AgentConfig{Definition: AgentDefinition{ID: "failing", Instructions: "help"}, Model: model, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	return agent, model
}

func threadContents(t *testing.T, store Store, id ThreadID) []string {
	t.Helper()
	page, err := store.Messages().ListMessages(context.Background(), id, PageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	contents := []string{}
	for _, record := range page.Records {
		contents = append(contents, string(record.Message.Role)+":"+record.Message.Content)
	}
	return contents
}

func TestRecordFailedExchangeGivesFollowUpItsContext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := NewMemoryStore()
	down := scriptedResponse{err: errors.New("provider down")}
	agent, model := failedExchangeAgent(t, store, down, down, textResponse("Here is the report."))
	question := []Message{{Role: RoleUser, Content: "Summarise the March report"}}

	// Two attempts of one run fail before the application gives up.
	for range 2 {
		if _, err := agent.Run(ctx, RunInput{RunID: "run-1", ThreadID: "thread", Messages: question}); err == nil {
			t.Fatal("Run() error = nil, want failure")
		}
	}
	for range 2 {
		if err := agent.RecordFailedExchange(ctx, FailedExchange{ThreadID: "thread", RunID: "run-1", Messages: question}); err != nil {
			t.Fatal(err)
		}
	}
	want := "user:Summarise the March report|assistant:" + DefaultFailedExchangeNote
	if got := strings.Join(threadContents(t, store, "thread"), "|"); got != want {
		t.Fatalf("thread = %q, want one exchange %q", got, want)
	}

	if _, err := agent.Run(ctx, RunInput{RunID: "run-2", ThreadID: "thread", Messages: []Message{{Role: RoleUser, Content: "try again"}}}); err != nil {
		t.Fatal(err)
	}
	sent := model.calls[len(model.calls)-1].Messages
	if len(sent) != 4 || sent[1].Content != question[0].Content || sent[3].Content != "try again" {
		t.Fatalf("follow-up request = %+v", sent)
	}
}

func TestRecordFailedExchangeDoesNothingAfterSuccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := NewMemoryStore()
	agent, _ := failedExchangeAgent(t, store, textResponse("answer"))
	question := []Message{{Role: RoleUser, Content: "question"}}
	if _, err := agent.Run(ctx, RunInput{RunID: "run-1", ThreadID: "thread", Messages: question}); err != nil {
		t.Fatal(err)
	}
	if err := agent.RecordFailedExchange(ctx, FailedExchange{ThreadID: "thread", RunID: "run-1", Messages: question}); err != nil {
		t.Fatal(err)
	}
	if got := threadContents(t, store, "thread"); len(got) != 2 {
		t.Fatalf("thread = %v, want the successful exchange only", got)
	}
}

func TestRecordFailedExchangeIsSafeConcurrently(t *testing.T) {
	t.Parallel()
	sqlite, err := NewSQLiteStore(filepath.Join(t.TempDir(), "failed.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlite.Close() })
	for name, store := range map[string]Store{"memory": NewMemoryStore(), "sqlite": sqlite} {
		t.Run(name, func(t *testing.T) {
			ctx := WithRuntimeScope(context.Background(), RuntimeScope{Namespace: "org", OwnerID: "user"})
			if err := store.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			agent, _ := failedExchangeAgent(t, store)
			errs := make([]error, 4)
			var wait sync.WaitGroup
			for i := range errs {
				wait.Go(func() {
					errs[i] = agent.RecordFailedExchange(ctx, FailedExchange{ThreadID: "thread", RunID: "run-1", Messages: []Message{{Role: RoleUser, Content: "q"}}, Note: "It timed out."})
				})
			}
			wait.Wait()
			if err := errors.Join(errs...); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(threadContents(t, store, "thread"), "|"); got != "user:q|assistant:It timed out." {
				t.Fatalf("thread = %q", got)
			}
			thread, err := store.Threads().GetThread(ctx, "thread")
			if err != nil || thread.Namespace != "org" || thread.OwnerID != "user" {
				t.Fatalf("thread = %+v, err = %v", thread, err)
			}
		})
	}
}

// A run ID may itself end like a message ID, so one run's messages must not
// be taken for another's.
func TestRecordFailedExchangeDistinguishesSimilarRunIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	question := []Message{{Role: RoleUser, Content: "q"}}
	for _, other := range []RunID{"run-msg-1", "run-failed-1"} {
		t.Run(string(other), func(t *testing.T) {
			t.Parallel()
			store := NewMemoryStore()
			agent, _ := failedExchangeAgent(t, store, textResponse("answer"))
			if _, err := agent.Run(ctx, RunInput{RunID: other, ThreadID: "thread", Messages: question}); err != nil {
				t.Fatal(err)
			}
			for _, id := range []RunID{other + "-x", "run"} {
				if err := agent.RecordFailedExchange(ctx, FailedExchange{ThreadID: "thread", RunID: id, Messages: question}); err != nil {
					t.Fatal(err)
				}
			}
			if got := threadContents(t, store, "thread"); len(got) != 6 {
				t.Fatalf("thread = %v, want three separate exchanges", got)
			}
		})
	}
}

// lostRaceStore lets another worker record the exchange first and then fails
// the caller's transaction the way a database reports a duplicate message ID.
type lostRaceStore struct {
	*MemoryStore
	winner func() error
	err    error
}

func (s *lostRaceStore) Transaction(ctx context.Context, fn func(context.Context, Repositories) error) error {
	if s.winner == nil {
		return s.MemoryStore.Transaction(ctx, fn)
	}
	winner := s.winner
	s.winner = nil
	if err := winner(); err != nil {
		return err
	}
	return s.err
}

func TestRecordFailedExchangeHandlesLostRace(t *testing.T) {
	t.Parallel()
	exchange := FailedExchange{ThreadID: "thread", RunID: "run-1", Messages: []Message{{Role: RoleUser, Content: "q"}}}
	duplicate := errors.New("duplicate key")
	for name, tc := range map[string]struct {
		err      error
		recorded bool
		want     error
	}{
		"duplicate after another worker recorded it": {err: duplicate, recorded: true},
		"conflict is retried":                        {err: ErrConflict},
		"unrelated failure is returned":              {err: duplicate, want: duplicate},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			memory := NewMemoryStore()
			other, _ := failedExchangeAgent(t, memory)
			store := &lostRaceStore{MemoryStore: memory, err: tc.err, winner: func() error {
				if !tc.recorded {
					return memory.CreateThread(ctx, ThreadRecord{ID: "thread"})
				}
				return other.RecordFailedExchange(ctx, exchange)
			}}
			agent, _ := failedExchangeAgent(t, store)
			if err := agent.RecordFailedExchange(ctx, exchange); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			stored := 2
			if tc.want != nil {
				stored = 0
			}
			if got := threadContents(t, memory, "thread"); len(got) != stored {
				t.Fatalf("thread = %v, want %d messages", got, stored)
			}
		})
	}
}

func TestRecordFailedExchangeRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	question := []Message{{Role: RoleUser, Content: "q"}}
	store := NewMemoryStore()
	agent, _ := failedExchangeAgent(t, store)
	for name, exchange := range map[string]FailedExchange{
		"no thread":       {RunID: "run", Messages: question},
		"no run":          {ThreadID: "thread", Messages: question},
		"bad run":         {ThreadID: "thread", RunID: "run\x00", Messages: question},
		"no messages":     {ThreadID: "thread", RunID: "run"},
		"assistant role":  {ThreadID: "thread", RunID: "run", Messages: []Message{{Role: RoleAssistant, Content: "a"}}},
		"tool role":       {ThreadID: "thread", RunID: "run", Messages: []Message{{Role: RoleTool, ToolCallID: "c", Content: "{}"}}},
		"bad annotation":  {ThreadID: "thread", RunID: "run", Messages: question, Annotations: Metadata{"not-namespaced": []byte(`1`)}},
		"invalid message": {ThreadID: "thread", RunID: "run", Messages: []Message{{Role: RoleUser, Content: "q", ToolCallID: "c"}}},
	} {
		if err := agent.RecordFailedExchange(ctx, exchange); err == nil {
			t.Errorf("%s: error = nil", name)
		}
	}
	if _, err := store.Threads().GetThread(ctx, "thread"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a rejected exchange created the thread: %v", err)
	}
	storeless, _ := failedExchangeAgent(t, nil)
	if err := storeless.RecordFailedExchange(ctx, FailedExchange{ThreadID: "thread", RunID: "run", Messages: question}); err == nil {
		t.Fatal("no store: error = nil")
	}
	var missing *Agent
	if err := missing.RecordFailedExchange(ctx, FailedExchange{}); err == nil {
		t.Fatal("nil agent: error = nil")
	}
}
