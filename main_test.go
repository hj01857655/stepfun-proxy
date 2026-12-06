package main

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testApp(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func TestSSEFlushesBeforeUpstreamCloses(t *testing.T) {
	release := make(chan struct{})
	upstream := testApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			io.WriteString(w, "data: second\n\n")
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
		}
	}))
	a := &app{cfg: config{apiKey: "upstream", token: "local", baseURL: upstream.URL}}
	proxy := testApp(t, a)
	req, _ := http.NewRequest(http.MethodPost, proxy.URL+"/v1/chat/completions", strings.NewReader(`{"model":"step-5","stream":true}`))
	req.Header.Set("Authorization", "Bearer local")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	defer close(release)

	lines := make(chan string, 1)
	errs := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(res.Body).ReadString('\n')
		if err != nil {
			errs <- err
			return
		}
		lines <- line
	}()
	select {
	case line := <-lines:
		if line != "data: first\n" {
			t.Fatalf("unexpected chunk: %q", line)
		}
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(time.Second):
		t.Fatal("first SSE event was buffered until upstream closed")
	}
}

func TestCacheExactMatch(t *testing.T) {
	var calls atomic.Int32
	upstream := testApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"cached"}`)
	}))
	a := &app{cfg: config{apiKey: "upstream", token: "local", baseURL: upstream.URL}, cache: newResponseCache(time.Minute, 4, 1<<20)}
	proxy := testApp(t, a)
	do := func(body string) string {
		req, _ := http.NewRequest(http.MethodPost, proxy.URL+"/v1/responses", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_, _ = io.ReadAll(res.Body)
		return res.Header.Get("X-Cache")
	}
	if got := do(`{"model":"step-5","input":"a"}`); got != "MISS" {
		t.Fatal(got)
	}
	if got := do(`{"model":"step-5","input":"a"}`); got != "HIT" {
		t.Fatal(got)
	}
	_ = do(`{"model":"step-5","input":"b"}`)
	if calls.Load() != 2 {
		t.Fatalf("expected 2 upstream calls, got %d", calls.Load())
	}
	_ = do(`{"model":"step-5","stream":true,"input":"a"}`)
	if calls.Load() != 3 {
		t.Fatal("streaming request must bypass cache")
	}
}

func TestProxyEndpoints(t *testing.T) {
	upstream := testApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			io.WriteString(w, `{"data":[{"id":"step-5"},{"id":"other"}]}`)
		case "/chat/completions":
			if r.Header.Get("Authorization") != "Bearer upstream" {
				t.Error("missing upstream authorization")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: hello\n\ndata: [DONE]\n\n")
		case "/messages":
			if r.Header.Get("X-Api-Key") != "upstream" {
				t.Error("missing anthropic key")
			}
			io.WriteString(w, `{"id":"msg_1"}`)
		case "/responses":
			io.WriteString(w, `{"id":"resp_1"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	a := &app{cfg: config{apiKey: "upstream", token: "local", baseURL: upstream.URL}}
	proxy := testApp(t, a)

	do := func(path, body string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, proxy.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(data)
	}

	res, _ := http.Get(proxy.URL + "/health")
	if res.StatusCode != 200 {
		t.Fatal("health failed")
	}
	res.Body.Close()
	res, _ = http.Get(proxy.URL + "/v1/models")
	if res.StatusCode != 401 {
		t.Fatal("expected unauthorized")
	}
	res.Body.Close()

	req, _ := http.NewRequest(http.MethodGet, proxy.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer local")
	res, _ = http.DefaultClient.Do(req)
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(data), "other") {
		t.Fatalf("model list passthrough failed: %s", data)
	}

	for _, tc := range []struct{ path, body, want string }{
		{"/v1/chat/completions", `{"model":"step-5","stream":true}`, "hello"},
		{"/v1/responses", `{"model":"step-5"}`, "resp_1"},
		{"/v1/messages", `{"model":"step-5"}`, "msg_1"},
	} {
		code, body := do(tc.path, tc.body)
		if code != 200 || !strings.Contains(body, tc.want) {
			t.Fatalf("%s: status=%d body=%s", tc.path, code, body)
		}
	}
	if code, _ := do("/v1/chat/completions", `{"model":"other"}`); code != 200 {
		t.Fatalf("model should pass through, got %d", code)
	}
	if code, _ := do("/v1/chat/completions", `{bad`); code != 400 {
		t.Fatalf("expected 400, got %d", code)
	}
}
