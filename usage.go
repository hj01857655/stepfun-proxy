package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

type usageTracker struct {
	writer io.Writer
	buffer bytes.Buffer
	limit  int
}

func (u *usageTracker) Write(data []byte) (int, error) {
	if u.buffer.Len() < u.limit {
		remaining := u.limit - u.buffer.Len()
		if len(data) > remaining {
			_, _ = u.buffer.Write(data[:remaining])
		} else {
			_, _ = u.buffer.Write(data)
		}
	}
	return u.writer.Write(data)
}

func (u *usageTracker) extract() (int64, int64) {
	return extractUsage(u.buffer.Bytes())
}

func extractUsage(data []byte) (int64, int64) {
	var input, output int64
	apply := func(raw []byte) {
		var payload map[string]any
		if json.Unmarshal(raw, &payload) != nil {
			return
		}
		usage, _ := payload["usage"].(map[string]any)
		if usage == nil {
			if response, ok := payload["response"].(map[string]any); ok {
				usage, _ = response["usage"].(map[string]any)
			}
		}
		if usage == nil {
			if message, ok := payload["message"].(map[string]any); ok {
				usage, _ = message["usage"].(map[string]any)
			}
		}
		for _, pair := range [][2]string{{"prompt_tokens", "completion_tokens"}, {"input_tokens", "output_tokens"}} {
			in, _ := usage[pair[0]].(float64)
			out, _ := usage[pair[1]].(float64)
			if int64(in) > input {
				input = int64(in)
			}
			if int64(out) > output {
				output = int64(out)
			}
		}
	}
	text := string(data)
	if strings.Contains(text, "data:") {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "data:") {
				body := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if body != "" && body != "[DONE]" {
					apply([]byte(body))
				}
			}
		}
		return input, output
	}
	apply(data)
	return input, output
}
