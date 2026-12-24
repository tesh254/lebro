// Package toolname gives tools names a model provider accepts while the
// application keeps seeing its own tool IDs. It exists only for the model
// adapters in this repository; it is not a public contract.
package toolname

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"

	"github.com/tesh254/lebro"
)

// Names maps each name sent to a provider back to the tool ID it stands for.
type Names map[string]lebro.ToolID

// Map returns a copy of request in which every offered tool and every tool
// call in history carries a name that accepted reports as valid. IDs that are
// already accepted are sent unchanged. The input request is not modified.
//
// An alias depends only on the tool ID, so it stays the same between requests
// unless another tool in the request already uses that name. Aliases start with
// a letter, contain only ASCII letters, digits, underscores, and dashes, and
// are at most 64 characters long; accepted must allow every such name.
func Map(request lebro.ModelRequest, accepted func(string) bool) (lebro.ModelRequest, Names, error) {
	ids := make(map[lebro.ToolID]struct{})
	for _, tool := range request.Tools {
		ids[tool.ID] = struct{}{}
	}
	for _, message := range request.Messages {
		for _, call := range message.ToolCalls.Values() {
			ids[call.ToolID] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(ids))
	used := make(map[string]bool)
	for id := range ids {
		ordered = append(ordered, string(id))
		if accepted(string(id)) {
			used[string(id)] = true
		}
	}
	sort.Strings(ordered)
	forward := make(map[lebro.ToolID]lebro.ToolID, len(ids))
	names := make(Names, len(ids))
	for _, id := range ordered {
		name := id
		if !accepted(id) {
			name = alias(id, used)
			used[name] = true
		}
		forward[lebro.ToolID(id)] = lebro.ToolID(name)
		names[name] = lebro.ToolID(id)
	}
	request.Tools = append([]lebro.ToolDefinition(nil), request.Tools...)
	for i := range request.Tools {
		request.Tools[i].ID = forward[request.Tools[i].ID]
	}
	request.Messages = append([]lebro.Message(nil), request.Messages...)
	for i := range request.Messages {
		calls := request.Messages[i].ToolCalls.Values()
		if len(calls) == 0 {
			continue
		}
		for j := range calls {
			calls[j].ToolID = forward[calls[j].ToolID]
		}
		encoded, err := lebro.NewModelToolCalls(calls...)
		if err != nil {
			return request, nil, err
		}
		request.Messages[i].ToolCalls = encoded
	}
	return request, names, nil
}

// alias derives a stable name from id that is not in used.
func alias(id string, used map[string]bool) string {
	sum := sha256.Sum256([]byte(id))
	var label strings.Builder
	for _, c := range id {
		if label.Len() >= 32 {
			break
		}
		if portable(c) {
			label.WriteRune(c)
		} else {
			label.WriteByte('_')
		}
	}
	name := fmt.Sprintf("lebro_%s_%x", label.String(), sum[:10])
	for counter := 1; used[name]; counter++ {
		name = fmt.Sprintf("lebro_%x_%d", sum[:24], counter)
	}
	return name
}

// Portable reports whether name has between 1 and limit characters, all of
// them ASCII letters, digits, underscores, or dashes.
func Portable(name string, limit int) bool {
	if len(name) == 0 || len(name) > limit {
		return false
	}
	for _, c := range name {
		if !portable(c) {
			return false
		}
	}
	return true
}

func portable(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// Sent returns the name id was sent under and whether id was in the request.
func (n Names) Sent(id lebro.ToolID) (string, bool) {
	for name, original := range n {
		if original == id {
			return name, true
		}
	}
	return "", false
}

// ID returns the tool ID that name stands for. A name that was never sent is
// returned unchanged, so an invented tool is still reported as it was called.
func (n Names) ID(name string) lebro.ToolID {
	if id, ok := n[name]; ok {
		return id
	}
	return lebro.ToolID(name)
}

// Restore replaces the names in calls with the tool IDs they stand for.
func (n Names) Restore(calls lebro.ModelToolCalls) (lebro.ModelToolCalls, error) {
	values := calls.Values()
	if len(values) == 0 {
		return calls, nil
	}
	for i := range values {
		values[i].ToolID = n.ID(string(values[i].ToolID))
	}
	return lebro.NewModelToolCalls(values...)
}

// Reader wraps stream so its tool calls carry the original tool IDs.
func (n Names) Reader(stream lebro.StreamReader) lebro.StreamReader {
	return &reader{StreamReader: stream, names: n}
}

type reader struct {
	lebro.StreamReader
	names Names
}

func (r *reader) Next() (lebro.StreamDelta, error) {
	delta, err := r.StreamReader.Next()
	if delta.ToolCall != nil {
		call := *delta.ToolCall
		call.ToolID = r.names.ID(string(call.ToolID))
		delta.ToolCall = &call
	}
	return delta, err
}
