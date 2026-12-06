package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

func estimateTokens(value any) int {
	text := messageText(value)
	runes := utf8.RuneCountInString(text)
	return (runes + len(text)/4 + 1) / 2
}

func messageText(value any) string {
	switch item := value.(type) {
	case string:
		return item
	case map[string]any:
		if text, ok := item["content"].(string); ok {
			return text
		}
		if parts, ok := item["content"].([]any); ok {
			var builder strings.Builder
			for _, part := range parts {
				if block, ok := part.(map[string]any); ok {
					switch block["type"] {
					case "text", "input_text", "output_text":
						text, _ := block["text"].(string)
						builder.WriteString(text)
						builder.WriteByte('\n')
					case "image", "image_url", "input_image":
						builder.WriteString("[image]")
					}
				}
			}
			return builder.String()
		}
		if text, ok := item["text"].(string); ok {
			return text
		}
		if output, ok := item["output"].(string); ok {
			return output
		}
	case []any:
		var builder strings.Builder
		for _, part := range item {
			builder.WriteString(messageText(part))
			builder.WriteByte('\n')
		}
		return builder.String()
	}
	return ""
}

func messageRole(item any) string {
	if message, ok := item.(map[string]any); ok {
		role, _ := message["role"].(string)
		return role
	}
	return ""
}

func safeCutoff(messages []any, cutoff int) int {
	if cutoff <= 0 || cutoff >= len(messages) {
		return cutoff
	}
	for cutoff > 0 {
		role := messageRole(messages[cutoff])
		previous, _ := messages[cutoff-1].(map[string]any)
		orphan := role == "tool" || role == "function"
		if previous["role"] == "assistant" {
			if calls, ok := previous["tool_calls"].([]any); ok && len(calls) > 0 {
				orphan = true
			}
			if content, ok := previous["content"].([]any); ok {
				for _, part := range content {
					if block, ok := part.(map[string]any); ok && block["type"] == "tool_use" {
						orphan = true
					}
				}
			}
		}
		if block, ok := messages[cutoff].(map[string]any); ok {
			if parts, ok := block["content"].([]any); ok {
				for _, part := range parts {
					if item, ok := part.(map[string]any); ok && item["type"] == "tool_result" {
						orphan = true
					}
				}
			}
		}
		if !orphan {
			break
		}
		cutoff--
	}
	return cutoff
}

func (a *app) summarize(ctx context.Context, messages []any) (string, error) {
	var conversation strings.Builder
	for _, message := range messages {
		text := strings.TrimSpace(messageText(message))
		if text == "" {
			continue
		}
		if len(text) > 6000 {
			text = text[:6000] + "\n[truncated]"
		}
		fmt.Fprintf(&conversation, "%s: %s\n", messageRole(message), text)
	}
	payload := map[string]any{
		"model": allowedModel,
		"messages": []any{
			map[string]any{"role": "system", "content": "Summarize the conversation for future turns. Preserve facts, decisions, user preferences, names, numbers, unresolved questions and tool outcomes. Be concise and factual. Output only the summary."},
			map[string]any{"role": "user", "content": conversation.String()},
		},
		"max_tokens":       a.summaryTokens,
		"reasoning_effort": "high",
	}
	body, _ := json.Marshal(payload)
	baseURL, apiKey, _ := a.selectChannel(allowedModel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("summary upstream HTTP %d", resp.StatusCode)
	}
	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result); err != nil {
		return "", err
	}
	if len(result.Choices) == 0 || strings.TrimSpace(result.Choices[0].Message.Content) == "" {
		return "", fmt.Errorf("empty summary")
	}
	return strings.TrimSpace(result.Choices[0].Message.Content), nil
}

func (a *app) compressContext(body []byte, path string) []byte {
	if !a.contextCompress || a.contextMaxTokens <= 0 {
		return body
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return body
	}
	var messages []any
	switch path {
	case "/chat/completions", "/messages":
		messages, _ = payload["messages"].([]any)
	case "/responses":
		if payload["previous_response_id"] != nil {
			return body
		}
		messages, _ = payload["input"].([]any)
	default:
		return body
	}
	if len(messages) <= a.contextKeepMessages+1 || estimateTokens(messages) < a.contextMaxTokens {
		return body
	}
	// Only compress plain conversational history; preserve tool and multimodal structures.
	for _, message := range messages {
		if block, ok := message.(map[string]any); ok {
			if block["tool_calls"] != nil || block["tool_call_id"] != nil {
				return body
			}
			if parts, ok := block["content"].([]any); ok {
				for _, part := range parts {
					if item, ok := part.(map[string]any); ok {
						switch item["type"] {
						case "tool_use", "tool_result", "image", "image_url", "input_image":
							return body
						}
					}
				}
			}
		}
	}
	system := make([]any, 0)
	history := make([]any, 0, len(messages))
	for _, message := range messages {
		if messageRole(message) == "system" {
			system = append(system, message)
		} else {
			history = append(history, message)
		}
	}
	if len(history) <= a.contextKeepMessages {
		return body
	}
	cutoff := safeCutoff(history, len(history)-a.contextKeepMessages)
	if cutoff <= 0 {
		return body
	}
	summary, err := a.summarize(context.Background(), history[:cutoff])
	if err != nil {
		log.Printf(`{"event":"context_compression_failed","error":%q}`, err.Error())
		return body
	}
	summaryMessage := map[string]any{"role": "user", "content": "Summary of earlier conversation:\n" + summary}
	compressed := append([]any{}, system...)
	compressed = append(compressed, summaryMessage)
	compressed = append(compressed, history[cutoff:]...)
	if path == "/responses" {
		payload["input"] = compressed
	} else {
		payload["messages"] = compressed
	}
	log.Printf(`{"event":"context_compressed","old_messages":%d,"new_messages":%d}`, len(messages), len(compressed))
	compressedBody, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return compressedBody
}
