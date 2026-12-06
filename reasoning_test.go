package main

import (
	"encoding/json"
	"testing"
)

func TestApplyReasoningPolicy(t *testing.T) {
	body := []byte(`{"model":"step-5","messages":[],"reasoning":{"summary":"auto"}}`)
	chat, err := applyReasoningPolicy(body, "/chat/completions", "high", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	_ = json.Unmarshal(chat, &value)
	if value["reasoning_effort"] != "high" {
		t.Fatal("chat effort not set")
	}
	responses, err := applyReasoningPolicy(body, "/responses", "low", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(responses, &value)
	if value["reasoning"].(map[string]any)["effort"] != "low" || value["reasoning"].(map[string]any)["summary"] != "auto" {
		t.Fatal("responses effort not merged")
	}
	messages, err := applyReasoningPolicy(body, "/messages", "", "enabled", 2048)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(messages, &value)
	if value["thinking"].(map[string]any)["budget_tokens"] != float64(2048) {
		t.Fatal("thinking budget not set")
	}
	if _, err := applyReasoningPolicy(body, "/messages", "", "enabled", 512); err == nil {
		t.Fatal("expected invalid budget error")
	}
}
