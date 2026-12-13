package apicompat

import (
	"encoding/json"
	"fmt"
	"strings"
)

const defaultLocalShellToolName = "local_shell"

const localShellToolParameters = `{"type":"object","properties":{"type":{"type":"string","enum":["exec"]},"command":{"type":"array","items":{"type":"string"}},"working_directory":{"type":"string"},"timeout_ms":{"type":"integer"},"env":{"type":"object","additionalProperties":{"type":"string"}},"user":{"type":"string"}},"required":["command"]}`

func localShellCallActionJSON(arguments string) (map[string]any, error) {
	action := make(map[string]any)
	if strings.TrimSpace(arguments) != "" {
		decoder := json.NewDecoder(strings.NewReader(arguments))
		decoder.UseNumber()
		if !json.Valid([]byte(arguments)) {
			return nil, fmt.Errorf("invalid local_shell action JSON")
		}
		if err := decoder.Decode(&action); err != nil || action == nil {
			return nil, fmt.Errorf("local_shell action must be an object")
		}
	}
	if _, exists := action["type"]; !exists {
		action["type"] = "exec"
	}
	return action, nil
}

func resolveLocalShellName(value any, names map[string]bool) (string, bool) {
	name := strings.TrimSpace(stringValue(value))
	if name != "" {
		return name, names[name]
	}
	if names[defaultLocalShellToolName] {
		return defaultLocalShellToolName, true
	}
	if len(names) == 1 {
		for name := range names {
			return name, true
		}
	}
	return "", false
}
