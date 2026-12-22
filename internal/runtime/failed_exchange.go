package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// DefaultFailedExchangeNote is the assistant message stored by
// RecordFailedExchange when the caller supplies no note.
const DefaultFailedExchangeNote = "I could not finish this request."

// FailedExchange identifies a run that will not be retried and the request it
// failed to answer.
type FailedExchange struct {
	ThreadID ThreadID
	RunID    RunID
	// Messages are the user messages supplied to the failed run. Other roles
	// are rejected: a partial assistant turn or tool call without its result
	// would make the thread invalid for later runs.
	Messages []Message
	// Note is the assistant message stored after the request. The model reads
	// it on later runs, so keep internal error detail out of it. Empty uses
	// DefaultFailedExchangeNote.
	Note string
	// Annotations are attached to each stored message. The built-in SQLite and
	// Postgres stores do not keep message annotations.
	Annotations Metadata
}

// RecordFailedExchange adds a failed request and a short assistant note to its
// thread, so a follow-up such as "try again" has something to refer to. Failed
// runs otherwise leave no messages.
//
// Call it once the application has given up on the run. It is separate from Run
// because only the application knows whether another attempt will follow. It is
// safe to repeat, and does nothing when the run already stored messages, for
// example because another worker completed it.
func (a *Agent) RecordFailedExchange(ctx context.Context, exchange FailedExchange) error {
	if a == nil {
		return errors.New("lebro: agent is nil")
	}
	if a.store == nil || isNilInterface(a.store) {
		return errors.New("lebro: recording a failed exchange requires a store")
	}
	if err := requireCapability(a.storeCaps, StoreCapabilityTranscript, "thread persistence"); err != nil {
		return err
	}
	if exchange.ThreadID == "" || exchange.RunID == "" {
		return errors.New("lebro: failed exchange requires a thread ID and a run ID")
	}
	if err := validateSuppliedRunID(exchange.RunID); err != nil {
		return err
	}
	if len(exchange.Messages) == 0 {
		return errors.New("lebro: failed exchange requires the messages of the failed run")
	}
	if err := exchange.Annotations.Validate(); err != nil {
		return fmt.Errorf("lebro: failed exchange annotations: %w", err)
	}
	note := exchange.Note
	if strings.TrimSpace(note) == "" {
		note = DefaultFailedExchangeNote
	}
	now := a.clock.Now()
	records := make([]MessageRecord, 0, len(exchange.Messages)+1)
	for i, message := range append(cloneMessages(exchange.Messages), Message{Role: RoleAssistant, Content: note}) {
		if i < len(exchange.Messages) && message.Role != RoleUser {
			return fmt.Errorf("lebro: failed exchange message %d has role %q, want %q", i, message.Role, RoleUser)
		}
		if err := message.Validate(); err != nil {
			return fmt.Errorf("lebro: failed exchange message %d: %w", i, err)
		}
		records = append(records, MessageRecord{
			ID:          fmt.Sprintf("%s-failed-%d", exchange.RunID, i+1),
			ThreadID:    exchange.ThreadID,
			Message:     message,
			Annotations: exchange.Annotations.Clone(),
			CreatedAt:   now,
		})
	}

	const maxAttempts = 3
	var lastErr error
	for range maxAttempts {
		lastErr = a.store.Transaction(ctx, func(ctx context.Context, repos Repositories) error {
			if err := ensureThread(ctx, repos, exchange.ThreadID, now); err != nil {
				return err
			}
			stored, err := runHasMessages(ctx, repos.Messages(), exchange.ThreadID, exchange.RunID)
			if err != nil || stored {
				return err
			}
			return repos.Messages().AppendMessages(ctx, records)
		})
		if lastErr == nil || ctx.Err() != nil {
			return lastErr
		}
		// A concurrent call for the same run can win between the check and the
		// append. Stores report that as a conflict or a duplicate ID, and both
		// mean the exchange is already recorded.
		if stored, err := runHasMessages(ctx, a.store.Messages(), exchange.ThreadID, exchange.RunID); err == nil && stored {
			return nil
		}
		if !errors.Is(lastErr, ErrConflict) {
			return lastErr
		}
	}
	return lastErr
}

// runHasMessages reports whether a run already stored transcript messages,
// from either a successful run or an earlier RecordFailedExchange call.
func runHasMessages(ctx context.Context, messages MessageRepository, threadID ThreadID, runID RunID) (bool, error) {
	completed, failed := string(runID)+"-msg-", string(runID)+"-failed-"
	cursor := ""
	for {
		page, err := messages.ListMessages(ctx, threadID, PageRequest{Cursor: cursor, Limit: 1000})
		if err != nil {
			return false, fmt.Errorf("lebro: check thread for run %q: %w", runID, err)
		}
		for _, record := range page.Records {
			if hasNumericSuffix(record.ID, completed) || hasNumericSuffix(record.ID, failed) {
				return true, nil
			}
		}
		if page.NextCursor == "" {
			return false, nil
		}
		cursor = page.NextCursor
	}
}

// hasNumericSuffix reports whether id is prefix followed only by a number. A
// plain prefix check would also match a different run whose own ID starts with
// prefix.
func hasNumericSuffix(id, prefix string) bool {
	suffix, ok := strings.CutPrefix(id, prefix)
	return ok && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}
