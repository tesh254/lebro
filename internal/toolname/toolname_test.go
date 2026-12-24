package toolname

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tesh254/lebro"
)

func accepted(name string) bool { return Portable(name, 64) }

func TestPortable(t *testing.T) {
	for name, want := range map[string]bool{
		"": false, "a": true, "A_b-9": true, "a.b": false, "é": false,
		strings.Repeat("a", 64): true, strings.Repeat("a", 65): false,
	} {
		if got := accepted(name); got != want {
			t.Errorf("Portable(%q) = %t, want %t", name, got, want)
		}
	}
}

func TestSimilarIDsGetDistinctNames(t *testing.T) {
	ids := []lebro.ToolID{"a.b", "a/b", "a_b"}
	request := lebro.ModelRequest{}
	for _, id := range ids {
		request.Tools = append(request.Tools, lebro.ToolDefinition{ID: id})
	}
	mapped, names, err := Map(request, accepted)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != len(ids) {
		t.Fatalf("names = %v, want %d distinct names", names, len(ids))
	}
	for i, id := range ids {
		sent := string(mapped.Tools[i].ID)
		if !accepted(sent) || names.ID(sent) != id {
			t.Errorf("%q was sent as %q, which stands for %q", id, sent, names.ID(sent))
		}
	}
}

func TestRestoreKeepsInventedNames(t *testing.T) {
	mapped, names, err := Map(lebro.ModelRequest{Tools: []lebro.ToolDefinition{{ID: "web.extract"}}}, accepted)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := lebro.NewModelToolCalls(
		lebro.ModelToolCall{ID: "1", ToolID: mapped.Tools[0].ID, Arguments: json.RawMessage(`{}`)},
		lebro.ModelToolCall{ID: "2", ToolID: "invented", Arguments: json.RawMessage(`{}`)},
	)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := names.Restore(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := restored.Values(); got[0].ToolID != "web.extract" || got[1].ToolID != "invented" {
		t.Fatalf("restored calls = %#v", got)
	}
}
