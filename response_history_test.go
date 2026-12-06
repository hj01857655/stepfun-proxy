package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestResponseHistoryExpand(t *testing.T) {
	history := newResponseHistory(time.Hour, 4)
	input := []any{map[string]any{"role": "user", "content": "Remember 7319"}}
	output := []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "OK"}}}}
	history.remember("resp_1", input, output)
	body := []byte(`{"model":"step-5","previous_response_id":"resp_1","input":"What number?"}`)
	expanded, err := history.expand(body)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Input    []any  `json:"input"`
		Previous string `json:"previous_response_id"`
	}
	_ = json.Unmarshal(expanded, &payload)
	if len(payload.Input) != 3 || payload.Previous != "" {
		t.Fatalf("history not replayed: %s", expanded)
	}
	if _, err := history.expand([]byte(`{"previous_response_id":"missing","input":"x"}`)); err == nil {
		t.Fatal("expected unknown ID error")
	}
}
