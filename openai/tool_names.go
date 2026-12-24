package openai

import (
	"encoding/json"

	"github.com/tesh254/lebro"
	"github.com/tesh254/lebro/internal/toolname"
)

// maxToolNameLength is the longest function name OpenAI accepts.
const maxToolNameLength = 64

// mapToolNames supplies provider-safe names while retaining the canonical
// tool IDs for execution and persisted history.
func mapToolNames(request lebro.ModelRequest) (lebro.ModelRequest, toolname.Names, error) {
	request, names, err := toolname.Map(request, validToolName)
	if err != nil {
		return request, nil, err
	}
	// Preserve an explicitly selected function when its canonical ID needs
	// a provider-safe alias. Other extension values remain untouched.
	var extension map[string]json.RawMessage
	if json.Unmarshal(request.Extension, &extension) == nil {
		var choice map[string]json.RawMessage
		if json.Unmarshal(extension["tool_choice"], &choice) == nil {
			var function map[string]json.RawMessage
			if json.Unmarshal(choice["function"], &function) == nil {
				var name string
				if json.Unmarshal(function["name"], &name) == nil {
					if alias, ok := names.Sent(lebro.ToolID(name)); ok && alias != name {
						function["name"], _ = json.Marshal(alias)
						choice["function"], _ = json.Marshal(function)
						extension["tool_choice"], _ = json.Marshal(choice)
						request.Extension, _ = json.Marshal(extension)
					}
				}
			}
		}
	}
	return request, names, nil
}

func validToolName(name string) bool {
	return toolname.Portable(name, maxToolNameLength)
}
