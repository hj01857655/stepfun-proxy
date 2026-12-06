package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const adminFile = "data/admin.json"

type account struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Profile   string        `json:"profile"`
	APIKey    string        `json:"apiKey,omitempty"`
	Enabled   bool          `json:"enabled"`
	CreatedAt string        `json:"createdAt"`
	Quota     *accountQuota `json:"quota,omitempty"`
}

type channel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	BaseURL   string `json:"baseUrl"`
	APIKey    string `json:"apiKey,omitempty"`
	Enabled   bool   `json:"enabled"`
	CreatedAt string `json:"createdAt"`
}

type accessToken struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Hash       string `json:"hash"`
	Prefix     string `json:"prefix"`
	Enabled    bool   `json:"enabled"`
	CreatedAt  string `json:"createdAt"`
	LastUsedAt string `json:"lastUsedAt,omitempty"`
}

type adminState struct {
	mu           sync.RWMutex
	Accounts     []account              `json:"accounts"`
	Channels     []channel              `json:"channels"`
	Tokens       []accessToken          `json:"tokens"`
	Usage        map[string]*usageStats `json:"usage"`
	DefaultQuota *accountQuota          `json:"defaultQuota,omitempty"`

	// file 是持久化路径，仅进程内使用；测试会指向临时目录。
	file string
}

type usageStats struct {
	Requests     int64  `json:"requests"`
	Errors       int64  `json:"errors"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	LastUsedAt   string `json:"lastUsedAt"`
}

func newAdminState() *adminState {
	state := &adminState{file: adminFile}
	if data, err := os.ReadFile(state.filePath()); err == nil {
		_ = json.Unmarshal(data, state)
	}
	if state.Usage == nil {
		state.Usage = make(map[string]*usageStats)
	}
	changed := false
	for i := range state.Channels {
		item := &state.Channels[i]
		if item.APIKey == "" {
			for _, account := range state.Accounts {
				if account.APIKey != "" {
					item.APIKey = account.APIKey
					changed = true
					break
				}
			}
		}
	}
	if changed {
		_ = state.saveLocked()
	}
	return state
}

func profileFromBaseURL(raw string) string {
	switch {
	case strings.Contains(raw, "api.stepfun.ai"):
		if strings.Contains(raw, "/step_plan/") {
			return "step_plan_oversea"
		}
		return "platform_oversea"
	case strings.Contains(raw, "/step_plan/"):
		return "step_plan"
	default:
		return "platform_cn"
	}
}

func randomID() string {
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// filePath 让测试把状态写到临时目录；零值结构体仍回落到正式文件。
func (s *adminState) filePath() string {
	if s.file != "" {
		return s.file
	}
	return adminFile
}

func (s *adminState) saveLocked() error {
	path := s.filePath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

func validBaseURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != ""
}

func (a *app) authorized(r *http.Request) bool {
	if authorized(r, a.cfg.token) {
		return true
	}
	provided := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if provided == "" {
		provided = r.Header.Get("X-Api-Key")
	}
	if provided == "" || a.admin == nil {
		return false
	}
	hash := hashToken(provided)
	a.admin.mu.Lock()
	defer a.admin.mu.Unlock()
	for i := range a.admin.Tokens {
		token := &a.admin.Tokens[i]
		if token.Enabled && token.Hash == hash {
			token.LastUsedAt = time.Now().Format(time.RFC3339)
			_ = a.admin.saveLocked()
			return true
		}
	}
	return false
}

// enabledUpstreams 返回可承接请求的渠道与账号，调用方需持有读锁或写锁。
// 默认 Key 的「使用中」状态与它共用同一口径。
func (s *adminState) enabledUpstreamsLocked() (channels []channel, accounts []account) {
	for _, item := range s.Channels {
		if item.Enabled && item.APIKey != "" {
			channels = append(channels, item)
		}
	}
	for _, item := range s.Accounts {
		if item.Enabled && item.APIKey != "" {
			accounts = append(accounts, item)
		}
	}
	return channels, accounts
}

func (a *app) selectChannel(model string) (string, string, string) {
	if a.admin != nil {
		a.admin.mu.RLock()
		channels, accounts := a.admin.enabledUpstreamsLocked()
		a.admin.mu.RUnlock()
		cursor := int(a.channelCursor.Add(1) - 1)
		if len(channels) > 0 {
			item := channels[cursor%len(channels)]
			return strings.TrimRight(item.BaseURL, "/"), item.APIKey, "channel:" + item.ID
		}
		if len(accounts) > 0 {
			item := accounts[cursor%len(accounts)]
			return a.cfg.baseURL, item.APIKey, "account:" + item.ID
		}
	}
	return a.cfg.baseURL, a.cfg.apiKey, "default"
}

func (a *app) usageSnapshot() map[string]usageStats {
	result := make(map[string]usageStats)
	if a.admin == nil {
		return result
	}
	a.admin.mu.RLock()
	defer a.admin.mu.RUnlock()
	for key, item := range a.admin.Usage {
		result[key] = *item
	}
	return result
}

func (a *app) recordUsage(source string, inputTokens, outputTokens int64, failed bool) {
	if a.admin == nil || source == "" {
		return
	}
	a.admin.mu.Lock()
	defer a.admin.mu.Unlock()
	if a.admin.Usage == nil {
		a.admin.Usage = make(map[string]*usageStats)
	}
	item := a.admin.Usage[source]
	if item == nil {
		item = &usageStats{}
		a.admin.Usage[source] = item
	}
	item.Requests++
	if failed {
		item.Errors++
	}
	item.InputTokens += inputTokens
	item.OutputTokens += outputTokens
	item.LastUsedAt = time.Now().Format(time.RFC3339)
	_ = a.admin.saveLocked()
}

// defaultAccountView 描述默认 Key（环境变量或 data/api-key.txt）。它不属于账号列表，单独返回。
type defaultAccountView struct {
	Profile        string        `json:"profile"`
	Configured     bool          `json:"configured"`
	QuotaSupported bool          `json:"quotaSupported"`
	InUse          bool          `json:"inUse"`
	Quota          *accountQuota `json:"quota,omitempty"`
}

func (a *app) accountsResponse() map[string]any {
	a.admin.mu.RLock()
	items := make([]account, len(a.admin.Accounts))
	copy(items, a.admin.Accounts)
	channels, accounts := a.admin.enabledUpstreamsLocked()
	view := defaultAccountView{
		Profile:        profileFromBaseURL(a.cfg.baseURL),
		Configured:     a.cfg.apiKey != "",
		QuotaSupported: officialStepAPI(a.cfg.baseURL),
		InUse:          len(channels) == 0 && len(accounts) == 0,
		Quota:          a.admin.DefaultQuota,
	}
	a.admin.mu.RUnlock()
	for i := range items {
		items[i].APIKey = ""
	}
	return map[string]any{"items": items, "usage": a.usageSnapshot(), "default": view}
}

func (a *app) handleAdmin(w http.ResponseWriter, r *http.Request) int {
	if !a.authorized(r) {
		apiError(w, http.StatusUnauthorized, "Invalid local access token", "authentication_error")
		return http.StatusUnauthorized
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "api" || parts[1] != "admin" {
		apiError(w, http.StatusNotFound, "Not found", "invalid_request_error")
		return http.StatusNotFound
	}
	resource := parts[2]
	id := ""
	if len(parts) > 3 {
		id = parts[3]
	}
	if resource == "quota" {
		return a.handleQuota(w, r, id)
	}
	if resource == "accounts" {
		if len(parts) > 4 && parts[4] == "quota" {
			return a.handleQuota(w, r, id)
		}
		return a.handleAccounts(w, r, id)
	}
	if resource == "channels" {
		return a.handleChannels(w, r, id)
	}
	if resource == "tokens" {
		return a.handleTokens(w, r, id)
	}
	apiError(w, http.StatusNotFound, "Not found", "invalid_request_error")
	return http.StatusNotFound
}

func (a *app) handleAccounts(w http.ResponseWriter, r *http.Request, id string) int {
	if r.Method == http.MethodGet && id == "" {
		writeJSON(w, http.StatusOK, a.accountsResponse())
		return http.StatusOK
	}
	if r.Method == http.MethodPost && id == "" {
		var input struct{ Name, Profile, APIKey string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&input); err != nil || strings.TrimSpace(input.Name) == "" || strings.TrimSpace(input.APIKey) == "" {
			apiError(w, http.StatusBadRequest, "Name and API key are required", "invalid_request_error")
			return http.StatusBadRequest
		}
		profile := strings.TrimSpace(input.Profile)
		if profile == "" {
			profile = "platform_cn"
		}
		item := account{ID: randomID(), Name: strings.TrimSpace(input.Name), Profile: profile, APIKey: strings.TrimSpace(input.APIKey), Enabled: true, CreatedAt: time.Now().Format(time.RFC3339)}
		a.admin.mu.Lock()
		a.admin.Accounts = append(a.admin.Accounts, item)
		err := a.admin.saveLocked()
		a.admin.mu.Unlock()
		if err != nil {
			apiError(w, 500, "Failed to persist account", "internal_error")
			return 500
		}
		item.APIKey = ""
		writeJSON(w, http.StatusCreated, item)
		return http.StatusCreated
	}
	if id != "" && (r.Method == http.MethodPatch || r.Method == http.MethodDelete) {
		a.admin.mu.Lock()
		defer a.admin.mu.Unlock()
		for i := range a.admin.Accounts {
			item := &a.admin.Accounts[i]
			if item.ID != id {
				continue
			}
			if r.Method == http.MethodDelete {
				a.admin.Accounts = append(a.admin.Accounts[:i], a.admin.Accounts[i+1:]...)
				if err := a.admin.saveLocked(); err != nil {
					apiError(w, 500, "Failed to persist account", "internal_error")
					return 500
				}
				writeJSON(w, 200, map[string]any{"ok": true})
				return 200
			}
			var patch struct {
				Name    *string
				Profile *string
				APIKey  *string
				Enabled *bool
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
				apiError(w, 400, "Invalid JSON", "invalid_request_error")
				return 400
			}
			if patch.Name != nil && strings.TrimSpace(*patch.Name) != "" {
				item.Name = strings.TrimSpace(*patch.Name)
			}
			if patch.Profile != nil && strings.TrimSpace(*patch.Profile) != "" {
				item.Profile = strings.TrimSpace(*patch.Profile)
			}
			if patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != "" {
				item.APIKey = strings.TrimSpace(*patch.APIKey)
			}
			if patch.Enabled != nil {
				item.Enabled = *patch.Enabled
			}
			if err := a.admin.saveLocked(); err != nil {
				apiError(w, 500, "Failed to persist account", "internal_error")
				return 500
			}
			result := *item
			result.APIKey = ""
			writeJSON(w, 200, result)
			return 200
		}
	}
	apiError(w, 404, "Account not found", "not_found")
	return 404
}

func (a *app) handleChannels(w http.ResponseWriter, r *http.Request, id string) int {
	if r.Method == http.MethodGet && id == "" {
		a.admin.mu.RLock()
		items := append([]channel(nil), a.admin.Channels...)
		a.admin.mu.RUnlock()
		for i := range items {
			items[i].APIKey = ""
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "usage": a.usageSnapshot()})
		return http.StatusOK
	}
	if r.Method == http.MethodPost && id == "" {
		var input struct{ Name, BaseURL, APIKey string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&input); err != nil || strings.TrimSpace(input.Name) == "" || !validBaseURL(input.BaseURL) || strings.TrimSpace(input.APIKey) == "" {
			apiError(w, http.StatusBadRequest, "Name, valid base URL and API key are required", "invalid_request_error")
			return http.StatusBadRequest
		}
		item := channel{ID: randomID(), Name: strings.TrimSpace(input.Name), BaseURL: strings.TrimRight(strings.TrimSpace(input.BaseURL), "/"), APIKey: strings.TrimSpace(input.APIKey), Enabled: true, CreatedAt: time.Now().Format(time.RFC3339)}
		a.admin.mu.Lock()
		a.admin.Channels = append(a.admin.Channels, item)
		err := a.admin.saveLocked()
		a.admin.mu.Unlock()
		if err != nil {
			apiError(w, http.StatusInternalServerError, "Failed to persist channel", "internal_error")
			return http.StatusInternalServerError
		}
		item.APIKey = ""
		writeJSON(w, http.StatusCreated, item)
		return http.StatusCreated
	}
	if id != "" && (r.Method == http.MethodPatch || r.Method == http.MethodDelete) {
		a.admin.mu.Lock()
		defer a.admin.mu.Unlock()
		for i := range a.admin.Channels {
			item := &a.admin.Channels[i]
			if item.ID != id {
				continue
			}
			if r.Method == http.MethodDelete {
				a.admin.Channels = append(a.admin.Channels[:i], a.admin.Channels[i+1:]...)
				if err := a.admin.saveLocked(); err != nil {
					apiError(w, http.StatusInternalServerError, "Failed to persist channel", "internal_error")
					return http.StatusInternalServerError
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return http.StatusOK
			}
			var patch struct {
				Name    *string
				BaseURL *string
				APIKey  *string
				Enabled *bool
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
				apiError(w, http.StatusBadRequest, "Invalid JSON", "invalid_request_error")
				return http.StatusBadRequest
			}
			if patch.Name != nil && strings.TrimSpace(*patch.Name) != "" {
				item.Name = strings.TrimSpace(*patch.Name)
			}
			if patch.BaseURL != nil && validBaseURL(*patch.BaseURL) {
				item.BaseURL = strings.TrimRight(strings.TrimSpace(*patch.BaseURL), "/")
			}
			if patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != "" {
				item.APIKey = strings.TrimSpace(*patch.APIKey)
			}
			if patch.Enabled != nil {
				item.Enabled = *patch.Enabled
			}
			if err := a.admin.saveLocked(); err != nil {
				apiError(w, http.StatusInternalServerError, "Failed to persist channel", "internal_error")
				return http.StatusInternalServerError
			}
			result := *item
			result.APIKey = ""
			writeJSON(w, http.StatusOK, result)
			return http.StatusOK
		}
	}
	apiError(w, http.StatusNotFound, "Channel not found", "not_found")
	return http.StatusNotFound
}

func (a *app) handleTokens(w http.ResponseWriter, r *http.Request, id string) int {
	if r.Method == http.MethodGet && id == "" {
		a.admin.mu.RLock()
		items := append([]accessToken(nil), a.admin.Tokens...)
		a.admin.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "usage": a.usageSnapshot()})
		return http.StatusOK
	}
	if r.Method == http.MethodPost && id == "" {
		var input struct{ Name string }
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&input)
		raw := "sk-local-" + randomID() + randomID()
		item := accessToken{ID: randomID(), Name: strings.TrimSpace(input.Name), Hash: hashToken(raw), Prefix: raw[:16] + "…", Enabled: true, CreatedAt: time.Now().Format(time.RFC3339)}
		if item.Name == "" {
			item.Name = "Local client"
		}
		a.admin.mu.Lock()
		a.admin.Tokens = append(a.admin.Tokens, item)
		err := a.admin.saveLocked()
		a.admin.mu.Unlock()
		if err != nil {
			apiError(w, http.StatusInternalServerError, "Failed to persist token", "internal_error")
			return http.StatusInternalServerError
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": item.ID, "name": item.Name, "token": raw, "prefix": item.Prefix, "enabled": item.Enabled, "createdAt": item.CreatedAt})
		return http.StatusCreated
	}
	if id != "" && (r.Method == http.MethodPatch || r.Method == http.MethodDelete) {
		a.admin.mu.Lock()
		defer a.admin.mu.Unlock()
		for i := range a.admin.Tokens {
			if a.admin.Tokens[i].ID != id {
				continue
			}
			if r.Method == http.MethodDelete {
				a.admin.Tokens = append(a.admin.Tokens[:i], a.admin.Tokens[i+1:]...)
				if err := a.admin.saveLocked(); err != nil {
					apiError(w, 500, "Failed to persist token", "internal_error")
					return 500
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return http.StatusOK
			}
			var patch struct {
				Name    *string
				Enabled *bool
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
				apiError(w, 400, "Invalid JSON", "invalid_request_error")
				return 400
			}
			if patch.Name != nil && strings.TrimSpace(*patch.Name) != "" {
				a.admin.Tokens[i].Name = strings.TrimSpace(*patch.Name)
			}
			if patch.Enabled != nil {
				a.admin.Tokens[i].Enabled = *patch.Enabled
			}
			if err := a.admin.saveLocked(); err != nil {
				apiError(w, 500, "Failed to persist token", "internal_error")
				return 500
			}
			item := a.admin.Tokens[i]
			item.Hash = ""
			writeJSON(w, http.StatusOK, item)
			return http.StatusOK
		}
	}
	apiError(w, http.StatusNotFound, "Token not found", "not_found")
	return http.StatusNotFound
}
