package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	dataDir        = "data"
	apiKeyFile     = "data/api-key.txt"
	tokenFile      = "data/access-token.txt"
	maxBodyBytes   = 20 << 20
	allowedModel   = "step-5"
	requestTimeout = 10 * time.Minute
)

var hopByHop = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true,
	"proxy-authorization": true, "te": true, "trailer": true,
	"transfer-encoding": true, "upgrade": true, "host": true,
	"content-length": true, "authorization": true, "x-api-key": true,
}

//go:embed web/dist
var webAssets embed.FS

type config struct {
	apiKey, token, baseURL string
}

type app struct {
	cfg                 config
	cache               *responseCache
	requests            atomic.Uint64
	errors              atomic.Uint64
	streamed            atomic.Uint64
	reasoningEffort     string
	thinking            string
	thinkingBudget      int
	contextCompress     bool
	contextMaxTokens    int
	contextKeepMessages int
	summaryTokens       int
	responseHistory     *responseHistory
	logMu               sync.Mutex
	requestLogs         []requestLog
	admin               *adminState
	channelCursor       atomic.Uint64
	// quotaMu 串行化额度查询，避免同一个 Key 被并发重复查询。
	quotaMu sync.Mutex
	// quotaEndpoints 默认指向 Step 官方额度接口；测试会替换。
	quotaEndpoints func(profile string) (accounts, usage string)
	quotaRefresh   time.Duration
}

type requestLog struct {
	Time       string `json:"time"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Status     int    `json:"status"`
	DurationMS int64  `json:"durationMs"`
}

func (a *app) recordError() {
	a.errors.Add(1)
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func readTrimmed(path string) string {
	value, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(value))
}

func readAPIKey() (string, error) {
	if key := strings.TrimSpace(os.Getenv("STEPFUN_API_KEY")); key != "" {
		return key, nil
	}
	if key := readTrimmed(apiKeyFile); key != "" {
		return key, nil
	}
	return "", errors.New("missing StepFun API key. Set STEPFUN_API_KEY or create data/api-key.txt")
}

func localToken() (string, error) {
	if token := strings.TrimSpace(os.Getenv("STEPFUN_PROXY_TOKEN")); token != "" {
		return token, nil
	}
	if token := readTrimmed(tokenFile); token != "" {
		return token, nil
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return "", err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0600); err != nil {
		return "", err
	}
	return token, nil
}

func loadConfig() (config, error) {
	key, err := readAPIKey()
	if err != nil {
		return config{}, err
	}
	token, err := localToken()
	if err != nil {
		return config{}, err
	}
	return config{
		apiKey: key, token: token,
		baseURL: strings.TrimRight(envOr("STEPFUN_BASE_URL", "https://api.stepfun.com/v1"), "/"),
	}, nil
}

func writeJSON(w http.ResponseWriter, status int, value any, headers ...http.Header) {
	body, err := json.Marshal(value)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(`{"error":{"message":"Internal error","type":"internal_error"}}`)
	}
	h := http.Header{"Content-Type": {"application/json; charset=utf-8"}, "Content-Length": {fmt.Sprint(len(body))}}
	if len(headers) > 0 {
		for key, values := range headers[0] {
			h[key] = values
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func apiError(w http.ResponseWriter, status int, message, kind string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": message, "type": kind}})
}

func authorized(r *http.Request, token string) bool {
	provided := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if provided == "" {
		provided = r.Header.Get("X-Api-Key")
	}
	return len(provided) == len(token) && subtle.ConstantTimeCompare([]byte(provided), []byte(token)) == 1
}

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	a.requests.Add(1)
	status := http.StatusInternalServerError
	defer func() {
		if status >= 400 {
			a.recordError()
		}
		a.logMu.Lock()
		a.requestLogs = append(a.requestLogs, requestLog{Time: time.Now().Format(time.RFC3339), Method: r.Method, Path: r.URL.Path, Status: status, DurationMS: time.Since(started).Milliseconds()})
		if len(a.requestLogs) > 200 {
			a.requestLogs = a.requestLogs[len(a.requestLogs)-200:]
		}
		a.logMu.Unlock()
		log.Printf(`{"method":%q,"path":%q,"status":%d,"durationMs":%d}`, r.Method, r.URL.Path, status, time.Since(started).Milliseconds())
	}()

	if r.Method == http.MethodGet && r.URL.Path == "/health" {
		status = http.StatusOK
		writeJSON(w, status, map[string]any{"ok": true, "service": "stepfun-local-proxy", "baseUrl": a.cfg.baseURL})
		return
	}
	if r.Method == http.MethodGet && (r.URL.Path == "/ui" || strings.HasPrefix(r.URL.Path, "/ui/") || strings.HasPrefix(r.URL.Path, "/assets/")) {
		status = a.serveWeb(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/admin/") {
		status = a.handleAdmin(w, r)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/config" && a.authorized(r) {
		status = http.StatusOK
		writeJSON(w, status, map[string]any{
			"baseUrl": a.cfg.baseURL, "model": allowedModel,
			"cacheEnabled": a.cache != nil, "contextCompress": a.contextCompress,
			"contextMaxTokens": a.contextMaxTokens, "contextKeepMessages": a.contextKeepMessages,
			"responseHistory": a.responseHistory != nil,
			"reasoningEffort": a.reasoningEffort, "thinking": a.thinking,
			"quotaRefreshSeconds": int(a.quotaRefresh / time.Second),
		})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/logs" && a.authorized(r) {
		status = http.StatusOK
		a.logMu.Lock()
		logs := append([]requestLog(nil), a.requestLogs...)
		a.logMu.Unlock()
		writeJSON(w, status, map[string]any{"items": logs})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/endpoints" && a.authorized(r) {
		status = http.StatusOK
		writeJSON(w, status, map[string]any{"items": []map[string]any{
			{"method": "POST", "path": "/v1/chat/completions", "protocol": "OpenAI Chat", "stream": true},
			{"method": "POST", "path": "/v1/responses", "protocol": "OpenAI Responses", "stream": true},
			{"method": "POST", "path": "/v1/messages", "protocol": "Anthropic Messages", "stream": true},
			{"method": "GET", "path": "/v1/models", "protocol": "OpenAI Models", "stream": false},
			{"method": "GET", "path": "/health", "protocol": "Health", "stream": false},
		}})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/protocol-report" && a.authorized(r) {
		status = a.serveProtocolReport(w)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/stats" && a.authorized(r) {
		status = http.StatusOK
		writeJSON(w, status, map[string]any{
			"requests": a.requests.Load(), "errors": a.errors.Load(), "streams": a.streamed.Load(), "cache": a.cache.snapshot(),
		})
		return
	}
	if !a.authorized(r) {
		status = http.StatusUnauthorized
		writeJSON(w, status, map[string]any{"error": map[string]string{"message": "Invalid local access token", "type": "authentication_error"}}, http.Header{"Www-Authenticate": {"Bearer"}})
		return
	}

	var upstreamPath string
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		upstreamPath = "/models"
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/v1/responses" || r.URL.Path == "/v1/messages"):
		upstreamPath = strings.TrimPrefix(r.URL.Path, "/v1")
	default:
		status = http.StatusNotFound
		apiError(w, status, "Not found", "invalid_request_error")
		return
	}
	status = a.proxy(w, r, upstreamPath)
}

func (a *app) proxy(w http.ResponseWriter, r *http.Request, upstreamPath string) int {
	var body []byte
	var responseInput any
	requestModel := ""
	useCache := false
	key := ""
	if r.Method != http.MethodGet {
		if !strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			apiError(w, http.StatusBadRequest, "JSON body is required", "invalid_request_error")
			return http.StatusBadRequest
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			code := http.StatusBadRequest
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				code = http.StatusRequestEntityTooLarge
			}
			apiError(w, code, err.Error(), "invalid_request_error")
			return code
		}
		var payload struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			apiError(w, http.StatusBadRequest, "Invalid JSON body", "invalid_request_error")
			return http.StatusBadRequest
		}
		requestModel = payload.Model
		if requestModel == "" {
			apiError(w, http.StatusBadRequest, "Model is required", "invalid_request_error")
			return http.StatusBadRequest
		}
		body = a.compressContext(body, upstreamPath)
		body, err = applyReasoningPolicy(body, upstreamPath, a.reasoningEffort, a.thinking, a.thinkingBudget)
		if err != nil {
			apiError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return http.StatusBadRequest
		}
		if upstreamPath == "/responses" {
			body, err = a.responseHistory.expand(body)
			if err != nil {
				apiError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
				return http.StatusBadRequest
			}
			var responsePayload struct {
				Input any `json:"input"`
			}
			_ = json.Unmarshal(body, &responsePayload)
			responseInput = responsePayload.Input
		}
		key = cacheKey(r.Method, upstreamPath, body)
		useCache = a.cache != nil && !payload.Stream
	}

	baseURL, apiKey, sourceID := a.selectChannel(requestModel)
	if baseURL == "" || apiKey == "" {
		apiError(w, http.StatusBadRequest, fmt.Sprintf("No available upstream for model %q", requestModel), "invalid_request_error")
		return http.StatusBadRequest
	}
	key = cacheKey(r.Method, upstreamPath+baseURL, body)

	if useCache {
		if entry, ok := a.cache.get(key, time.Now()); ok {
			for name, values := range entry.header {
				w.Header()[name] = append([]string(nil), values...)
			}
			w.Header().Set("X-Cache", "HIT")
			w.WriteHeader(entry.status)
			_, _ = w.Write(entry.body)
			return entry.status
		}
	}

	ctx := r.Context()
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	upstream, err := http.NewRequestWithContext(ctx, r.Method, baseURL+upstreamPath, bytes.NewReader(body))
	if err != nil {
		apiError(w, http.StatusBadGateway, "Upstream request failed", "upstream_error")
		return http.StatusBadGateway
	}
	for key, values := range r.Header {
		if !hopByHop[strings.ToLower(key)] {
			upstream.Header[key] = append([]string(nil), values...)
		}
	}
	upstream.Header.Set("Authorization", "Bearer "+apiKey)
	if upstreamPath == "/messages" {
		upstream.Header.Set("X-Api-Key", apiKey)
	}
	upstream.Header.Set("User-Agent", "stepfun-local-proxy/0.2.0")
	upstream.Header.Set("Accept-Encoding", "identity")
	upstream.ContentLength = int64(len(body))
	if r.Method == http.MethodGet {
		upstream.ContentLength = 0
		upstream.Body = nil
	}

	response, err := a.client().Do(upstream)
	if err != nil {
		apiError(w, http.StatusBadGateway, "Upstream request failed: "+err.Error(), "upstream_error")
		return http.StatusBadGateway
	}
	defer response.Body.Close()
	if upstreamPath == "/models" && response.StatusCode == http.StatusOK {
		var result struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			apiError(w, http.StatusBadGateway, "Invalid upstream models response", "upstream_error")
			return http.StatusBadGateway
		}
		writeJSON(w, response.StatusCode, result)
		return response.StatusCode
	}

	if upstreamPath == "/responses" && a.responseHistory != nil && !strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") && response.StatusCode >= 200 && response.StatusCode < 300 {
		data, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		if err != nil {
			apiError(w, http.StatusBadGateway, "Failed reading upstream response", "upstream_error")
			return http.StatusBadGateway
		}
		a.responseHistory.rememberJSON(responseInput, data)
		copyResponseHeaders(w.Header(), response.Header)
		w.Header().Set("X-Cache", "BYPASS")
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(data)
		return response.StatusCode
	}

	copyResponseHeaders(w.Header(), response.Header)
	cacheable := useCache && response.StatusCode >= 200 && response.StatusCode < 300 && len(response.Header.Get("Content-Encoding")) == 0
	if cacheable && (response.ContentLength <= 0 || response.ContentLength > int64(a.cache.maxBytes)) {
		cacheable = false
	}
	if cacheable {
		data, err := io.ReadAll(io.LimitReader(response.Body, int64(a.cache.maxBytes)+1))
		if err != nil {
			apiError(w, http.StatusBadGateway, "Failed reading upstream response", "upstream_error")
			return http.StatusBadGateway
		}
		if len(data) > a.cache.maxBytes {
			cacheable = false
			if _, err := w.Write(data); err != nil {
				return response.StatusCode
			}
			_, _ = io.Copy(w, response.Body)
			return response.StatusCode
		} else {
			a.cache.put(key, cacheEntry{status: response.StatusCode, header: w.Header().Clone(), body: data}, time.Now())
		}
		if cacheable {
			w.Header().Set("X-Cache", "MISS")
			w.WriteHeader(response.StatusCode)
			_, _ = w.Write(data)
			inputTokens, outputTokens := extractUsage(data)
			a.recordUsage(sourceID, inputTokens, outputTokens, response.StatusCode >= 400)
			return response.StatusCode
		}
	}
	if useCache {
		w.Header().Set("X-Cache", "BYPASS")
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 && strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") {
		a.streamed.Add(1)
	}
	w.WriteHeader(response.StatusCode)
	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}
	writer := &flushWriter{Writer: w, flusher: flusher, enabled: canFlush}
	tracker := &usageTracker{writer: writer, limit: 8 << 20}
	if upstreamPath == "/responses" && a.responseHistory != nil {
		streamWithHistory(response, tracker, responseInput, a.responseHistory)
	} else {
		_, _ = io.Copy(tracker, response.Body)
	}
	inputTokens, outputTokens := tracker.extract()
	a.recordUsage(sourceID, inputTokens, outputTokens, response.StatusCode >= 400)
	return response.StatusCode
}

type flushWriter struct {
	io.Writer
	flusher http.Flusher
	enabled bool
}

func (w *flushWriter) Write(data []byte) (int, error) {
	n, err := w.Writer.Write(data)
	if w.enabled && n > 0 {
		w.flusher.Flush()
	}
	return n, err
}

func copyResponseHeaders(dst, src http.Header) {
	for key, values := range src {
		name := strings.ToLower(key)
		if hopByHop[name] {
			continue
		}
		skip := false
		for _, token := range strings.Split(src.Get("Connection"), ",") {
			if strings.EqualFold(strings.TrimSpace(token), name) {
				skip = true
				break
			}
		}
		if !skip {
			dst[key] = append([]string(nil), values...)
		}
	}
}

func (a *app) client() *http.Client {
	return &http.Client{Timeout: requestTimeout}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--check" {
		if err := check(); err != nil {
			log.Print(err)
			os.Exit(1)
		}
		return
	}
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	host := envOr("STEPFUN_PROXY_HOST", "127.0.0.1")
	port := envOr("STEPFUN_PROXY_PORT", "8787")
	cacheTTL, _ := time.ParseDuration(envOr("STEPFUN_CACHE_TTL", "5m"))
	cacheEntries, _ := strconv.Atoi(envOr("STEPFUN_CACHE_ENTRIES", "128"))
	cacheBytes, _ := strconv.Atoi(envOr("STEPFUN_CACHE_MAX_MB", "8"))
	cacheEnabled := !strings.EqualFold(envOr("STEPFUN_CACHE_ENABLED", "true"), "false")
	if !cacheEnabled {
		cacheTTL = 0
	}
	thinkingBudget, _ := strconv.Atoi(envOr("STEPFUN_THINKING_BUDGET", "4096"))
	contextMaxTokens, _ := strconv.Atoi(envOr("STEPFUN_CONTEXT_MAX_TOKENS", "100000"))
	contextKeepMessages, _ := strconv.Atoi(envOr("STEPFUN_CONTEXT_KEEP_MESSAGES", "12"))
	summaryTokens, _ := strconv.Atoi(envOr("STEPFUN_CONTEXT_SUMMARY_TOKENS", "1024"))
	if contextKeepMessages < 2 {
		contextKeepMessages = 2
	}
	if summaryTokens < 128 || summaryTokens > 8192 {
		log.Fatal("STEPFUN_CONTEXT_SUMMARY_TOKENS must be between 128 and 8192")
	}
	historyTTL, _ := time.ParseDuration(envOr("STEPFUN_RESPONSE_HISTORY_TTL", "1h"))
	historyEntries, _ := strconv.Atoi(envOr("STEPFUN_RESPONSE_HISTORY_ENTRIES", "256"))
	if strings.EqualFold(envOr("STEPFUN_RESPONSE_HISTORY", "true"), "false") {
		historyTTL = 0
	}
	// 额度刷新间隔；0、false 或非法值都表示关闭定时刷新，只保留手动查询。
	quotaRefresh, _ := time.ParseDuration(envOr("STEPFUN_QUOTA_REFRESH", "5m"))
	if quotaRefresh > 0 && quotaRefresh < 30*time.Second {
		quotaRefresh = 30 * time.Second
	}
	proxyApp := &app{
		cfg: cfg, cache: newResponseCache(cacheTTL, cacheEntries, cacheBytes*1024*1024),
		reasoningEffort:     strings.ToLower(strings.TrimSpace(envOr("STEPFUN_REASONING_EFFORT", ""))),
		thinking:            strings.ToLower(strings.TrimSpace(envOr("STEPFUN_THINKING", ""))),
		thinkingBudget:      thinkingBudget,
		contextCompress:     !strings.EqualFold(envOr("STEPFUN_CONTEXT_COMPRESS", "true"), "false"),
		contextMaxTokens:    contextMaxTokens,
		contextKeepMessages: contextKeepMessages,
		summaryTokens:       summaryTokens,
		responseHistory:     newResponseHistory(historyTTL, historyEntries),
		admin:               newAdminState(),
		quotaRefresh:        quotaRefresh,
	}
	server := &http.Server{
		Addr:              host + ":" + port,
		Handler:           proxyApp,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	log.Printf("StepFun local proxy listening on http://%s:%s", host, port)
	log.Printf("Upstream: %s", cfg.baseURL)
	log.Printf("Local token file: %s", filepath.Clean(tokenFile))
	quotaCtx, quotaCancel := context.WithCancel(context.Background())
	defer quotaCancel()
	if quotaRefresh > 0 {
		go proxyApp.runQuotaRefresh(quotaCtx, quotaRefresh)
	}
	stop, stopCancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stopCancel()
	go func() {
		<-stop.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func check() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	req, _ := http.NewRequest(http.MethodGet, cfg.baseURL+"/models", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.apiKey)
	req.Header.Set("User-Agent", "stepfun-local-proxy/0.2.0")
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.NewDecoder(response.Body).Decode(&result)
	ids := make([]string, 0, 5)
	for i, model := range result.Data {
		if i >= 5 {
			break
		}
		ids = append(ids, model.ID)
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"status": response.StatusCode, "ok": response.StatusCode == 200, "count": len(result.Data), "sampleModelIds": ids})
	if response.StatusCode != 200 {
		return fmt.Errorf("upstream returned HTTP %d", response.StatusCode)
	}
	return nil
}
