package main

import (
	"encoding/json"
	"fmt"
)

var allowedEfforts = map[string]bool{"low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// applyReasoningPolicy leaves requests untouched unless an explicit policy is configured.
func applyReasoningPolicy(body []byte, path, effort, thinking string, budget int) ([]byte, error) {
	if effort == "" && thinking == "" {
		return body, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if effort != "" {
		if !allowedEfforts[effort] {
			return nil, fmt.Errorf("invalid STEPFUN_REASONING_EFFORT %q", effort)
		}
		switch path {
		case "/chat/completions":
			payload["reasoning_effort"] = effort
		case "/responses":
			reasoning, _ := payload["reasoning"].(map[string]any)
			if reasoning == nil {
				reasoning = make(map[string]any)
			}
			reasoning["effort"] = effort
			payload["reasoning"] = reasoning
		}
	}
	if thinking != "" && path == "/messages" {
		switch thinking {
		case "enabled":
			if budget < 1024 {
				return nil, fmt.Errorf("STEPFUN_THINKING_BUDGET must be at least 1024")
			}
			payload["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
		case "disabled":
			payload["thinking"] = map[string]any{"type": "disabled"}
		default:
			return nil, fmt.Errorf("invalid STEPFUN_THINKING %q", thinking)
		}
	}
	return json.Marshal(payload)
}
