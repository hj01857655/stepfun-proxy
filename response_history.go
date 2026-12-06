package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

type responseHistoryEntry struct {
	input   []any
	expires time.Time
}

type responseHistory struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	entries    map[string]responseHistoryEntry
	order      []string
}

func newResponseHistory(ttl time.Duration, maxEntries int) *responseHistory {
	if ttl <= 0 || maxEntries <= 0 {
		return nil
	}
	return &responseHistory{ttl: ttl, maxEntries: maxEntries, entries: make(map[string]responseHistoryEntry)}
}

func normalizeInput(input any) []any {
	switch value := input.(type) {
	case []any:
		return value
	case string:
		return []any{map[string]any{"role": "user", "content": value}}
	case map[string]any:
		return []any{value}
	default:
		return nil
	}
}

func (h *responseHistory) expand(body []byte) ([]byte, error) {
	if h == nil {
		return body, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return body, nil
	}
	previousID, _ := payload["previous_response_id"].(string)
	if previousID == "" {
		return body, nil
	}
	h.mu.Lock()
	entry, ok := h.entries[previousID]
	if ok && !time.Now().Before(entry.expires) {
		delete(h.entries, previousID)
		ok = false
	}
	h.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown or expired previous_response_id %q", previousID)
	}
	current := normalizeInput(payload["input"])
	combined := append([]any{}, entry.input...)
	combined = append(combined, current...)
	payload["input"] = combined
	delete(payload, "previous_response_id")
	log.Printf(`{"event":"response_history_replay","previous_id":%q,"messages":%d}`, previousID, len(combined))
	return json.Marshal(payload)
}

func (h *responseHistory) remember(id string, input any, output []any) {
	if h == nil || id == "" {
		return
	}
	items := normalizeInput(input)
	items = append(items, output...)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries[id] = responseHistoryEntry{input: items, expires: time.Now().Add(h.ttl)}
	h.order = append(h.order, id)
	for len(h.order) > h.maxEntries {
		delete(h.entries, h.order[0])
		h.order = h.order[1:]
	}
}

func (h *responseHistory) rememberJSON(input any, body []byte) {
	if h == nil {
		return
	}
	var response struct {
		ID     string `json:"id"`
		Output []any  `json:"output"`
	}
	if json.Unmarshal(body, &response) == nil && response.ID != "" {
		h.remember(response.ID, input, response.Output)
	}
}

type historyRecorder struct {
	writer io.Writer
	buffer bytes.Buffer
	limit  int
}

func (r *historyRecorder) Write(data []byte) (int, error) {
	n, err := r.writer.Write(data)
	if r.buffer.Len() < r.limit {
		remaining := r.limit - r.buffer.Len()
		if len(data) > remaining {
			_, _ = r.buffer.Write(data[:remaining])
		} else {
			_, _ = r.buffer.Write(data)
		}
	}
	return n, err
}

func streamWithHistory(response *http.Response, w io.Writer, input any, history *responseHistory) {
	recorder := &historyRecorder{writer: w, limit: 8 << 20}
	_, _ = io.Copy(recorder, response.Body)
	if history == nil {
		return
	}
	for _, line := range strings.Split(recorder.buffer.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var event struct {
			Type     string `json:"type"`
			Response struct {
				ID     string `json:"id"`
				Output []any  `json:"output"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &event) == nil && event.Type == "response.completed" {
			history.remember(event.Response.ID, input, event.Response.Output)
			return
		}
	}
}
