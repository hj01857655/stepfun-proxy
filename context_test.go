package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompressContext(t *testing.T) {
	var summaryCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		summaryCalls++
		if r.Header.Get("Authorization") != "Bearer upstream-key" {
			t.Error("summary did not use configured upstream key")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"User prefers Go and secret number 7319."}}]}`)
	}))
	defer upstream.Close()
	a := &app{cfg: config{apiKey: "upstream-key", baseURL: upstream.URL}, contextCompress: true, contextMaxTokens: 10, contextKeepMessages: 2, summaryTokens: 256}
	body := []byte(`{"model":"step-5","messages":[{"role":"system","content":"Be concise."},{"role":"user","content":"Remember 7319."},{"role":"assistant","content":"OK."},{"role":"user","content":"I like Go."},{"role":"assistant","content":"Noted."},{"role":"user","content":"What do I like?"}]}`)
	compressed := a.compressContext(body, "/chat/completions")
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(compressed, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Messages) != 4 || payload.Messages[0]["role"] != "system" || !strings.Contains(payload.Messages[1]["content"].(string), "7319") {
		t.Fatalf("unexpected compressed messages: %s", compressed)
	}
	if summaryCalls != 1 {
		t.Fatalf("expected one summary call, got %d", summaryCalls)
	}
}

func TestCompressContextFailureFallsBack(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer upstream.Close()
	a := &app{cfg: config{apiKey: "key", baseURL: upstream.URL}, contextCompress: true, contextMaxTokens: 1, contextKeepMessages: 2, summaryTokens: 256}
	body := []byte(`{"model":"step-5","messages":[{"role":"user","content":"one"},{"role":"assistant","content":"two"},{"role":"user","content":"three"}]}`)
	if got := string(a.compressContext(body, "/chat/completions")); got != string(body) {
		t.Fatal("failed summary must preserve original request")
	}
}
