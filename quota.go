package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	quotaTimeout      = 15 * time.Second
	quotaMaxBodyBytes = 1 << 20
)

var (
	errAccountNotFound = errors.New("account not found")
	errAccountNoKey    = errors.New("account has no API key")
	errAccountChanged  = errors.New("account changed during the quota query, retry")
)

// accountQuota 是一次额度查询的快照。余额与套餐各自成败，失败原因原样展示。
type accountQuota struct {
	FetchedAt    string           `json:"fetchedAt"`
	Balance      *balanceSnapshot `json:"balance,omitempty"`
	BalanceError string           `json:"balanceError,omitempty"`
	Plan         *planSnapshot    `json:"plan,omitempty"`
	PlanError    string           `json:"planError,omitempty"`
}

type balanceSnapshot struct {
	Balance        float64 `json:"balance"`
	CashBalance    float64 `json:"cashBalance"`
	VoucherBalance float64 `json:"voucherBalance"`
}

// planSnapshot 对应官方客户端 decodePlanUsage 识别的字段：family 为 none / coding / token，
// coding 带 5 小时与周两个窗口，token 带 credit 桶。
type planSnapshot struct {
	AccountID     string         `json:"accountId,omitempty"`
	State         string         `json:"state"`
	Family        string         `json:"family"`
	Name          string         `json:"name,omitempty"`
	Subscription  *subscription  `json:"subscription,omitempty"`
	QuotaState    string         `json:"quotaState"`
	Allowed       bool           `json:"allowed"`
	Reason        string         `json:"reason,omitempty"`
	Windows       []quotaWindow  `json:"windows"`
	CreditBuckets []creditBucket `json:"creditBuckets"`
	ObservedAtMS  int64          `json:"observedAtMs,omitempty"`
}

type subscription struct {
	ID          string `json:"id"`
	ExpiresAtMS int64  `json:"expiresAtMs,omitempty"`
}

type quotaWindow struct {
	ID          string   `json:"id"`
	Limited     bool     `json:"limited"`
	UsedPercent *float64 `json:"usedPercent"`
	ResetsAtMS  int64    `json:"resetsAtMs,omitempty"`
}

type creditBucket struct {
	Type        string   `json:"type"`
	Total       string   `json:"total"`
	Remaining   string   `json:"remaining"`
	UsedPercent *float64 `json:"usedPercent"`
	ResetsAtMS  int64    `json:"resetsAtMs,omitempty"`
	ExpiresAtMS int64    `json:"expiresAtMs,omitempty"`
}

// looseRecord 保留原始 JSON 值的类型：额度接口的数字字段在字符串和数字之间并不统一。
type looseRecord map[string]any

// stepQuotaEndpoints 按 Profile 选择官方额度接口：余额属于按量通道，套餐额度属于 Step Plan 通道。
func stepQuotaEndpoints(profile string) (accounts, usage string) {
	if strings.HasSuffix(profile, "_oversea") {
		return "https://api.stepfun.ai/v1/accounts", "https://api.stepfun.ai/step_plan/v1/usage"
	}
	return "https://api.stepfun.com/v1/accounts", "https://api.stepfun.com/step_plan/v1/usage"
}

// officialStepAPI 判断 Base URL 是否为 Step 官方 API 域名；中转站的 Key 查不了官方额度接口。
func officialStepAPI(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := parsed.Hostname()
	return host == "api.stepfun.com" || host == "api.stepfun.ai"
}

func fieldText(value any) string {
	switch item := value.(type) {
	case string:
		return item
	case json.Number:
		return item.String()
	}
	return ""
}

func fieldNumber(value any) (float64, bool) {
	switch item := value.(type) {
	case json.Number:
		number, err := item.Float64()
		return number, err == nil
	case float64:
		return item, true
	case string:
		number, err := strconv.ParseFloat(item, 64)
		return number, err == nil
	}
	return 0, false
}

func fieldBool(value any) bool {
	switch item := value.(type) {
	case bool:
		return item
	case string:
		return item == "true"
	case json.Number:
		return item.String() == "1"
	}
	return false
}

func fieldMillis(value any) int64 {
	if number, ok := fieldNumber(value); ok {
		return int64(number)
	}
	return 0
}

func fieldPercent(value any) *float64 {
	if value == nil {
		return nil
	}
	if number, ok := fieldNumber(value); ok {
		return &number
	}
	return nil
}

func getStepJSON(ctx context.Context, endpoint, apiKey string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "stepfun-local-proxy/0.2.0")
	res, err := (&http.Client{Timeout: quotaTimeout}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, quotaMaxBodyBytes))
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", res.StatusCode, stepErrorText(body, apiKey))
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	return decoder.Decode(out)
}

// stepErrorText 提取 Step 的 error.message，取不到时返回截断后的原文。
func stepErrorText(body []byte, apiKey string) string {
	var payload struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	text := ""
	if json.Unmarshal(body, &payload) == nil {
		text = payload.Error.Message
	}
	if text == "" {
		text = strings.TrimSpace(string(body))
	}
	if apiKey != "" {
		text = strings.ReplaceAll(text, apiKey, "***")
	}
	if len(text) > 200 {
		// 错误原文按字节截断，可能切在多字节字符中间，丢掉末尾不完整的 rune。
		text = string([]rune(text[:200]))
	}
	return text
}

func fetchBalance(ctx context.Context, endpoint, apiKey string) (*balanceSnapshot, error) {
	var payload looseRecord
	if err := getStepJSON(ctx, endpoint, apiKey, &payload); err != nil {
		return nil, err
	}
	balance, ok := fieldNumber(payload["balance"])
	if !ok {
		return nil, errors.New("unexpected account response: balance is missing")
	}
	cash, _ := fieldNumber(payload["total_cash_balance"])
	voucher, _ := fieldNumber(payload["total_voucher_balance"])
	return &balanceSnapshot{Balance: balance, CashBalance: cash, VoucherBalance: voucher}, nil
}

func fetchPlan(ctx context.Context, endpoint, apiKey string) (*planSnapshot, error) {
	var payload struct {
		Account struct {
			ID any `json:"id"`
		} `json:"account"`
		Plan struct {
			State        any         `json:"state"`
			Family       any         `json:"family"`
			Name         any         `json:"name"`
			Subscription looseRecord `json:"subscription"`
		} `json:"plan"`
		Quota struct {
			State         any           `json:"state"`
			Allowed       any           `json:"allowed"`
			Reason        any           `json:"reason"`
			Windows       []looseRecord `json:"windows"`
			CreditBuckets []looseRecord `json:"credit_buckets"`
		} `json:"quota"`
		ObservedAtMS any `json:"observed_at_ms"`
	}
	if err := getStepJSON(ctx, endpoint, apiKey, &payload); err != nil {
		return nil, err
	}
	plan := &planSnapshot{
		AccountID:     fieldText(payload.Account.ID),
		State:         fieldText(payload.Plan.State),
		Family:        fieldText(payload.Plan.Family),
		Name:          fieldText(payload.Plan.Name),
		QuotaState:    fieldText(payload.Quota.State),
		Allowed:       fieldBool(payload.Quota.Allowed),
		Reason:        fieldText(payload.Quota.Reason),
		ObservedAtMS:  fieldMillis(payload.ObservedAtMS),
		Windows:       []quotaWindow{},
		CreditBuckets: []creditBucket{},
	}
	if plan.Family == "" {
		return nil, errors.New("unexpected usage response: plan.family is missing")
	}
	if payload.Plan.Subscription != nil {
		plan.Subscription = &subscription{
			ID:          fieldText(payload.Plan.Subscription["id"]),
			ExpiresAtMS: fieldMillis(payload.Plan.Subscription["expires_at_ms"]),
		}
	}
	for _, raw := range payload.Quota.Windows {
		plan.Windows = append(plan.Windows, quotaWindow{
			ID:          fieldText(raw["id"]),
			Limited:     fieldBool(raw["limited"]),
			UsedPercent: fieldPercent(raw["used_percent"]),
			ResetsAtMS:  fieldMillis(raw["resets_at_ms"]),
		})
	}
	for _, raw := range payload.Quota.CreditBuckets {
		plan.CreditBuckets = append(plan.CreditBuckets, creditBucket{
			Type:        fieldText(raw["type"]),
			Total:       fieldText(raw["total"]),
			Remaining:   fieldText(raw["remaining"]),
			UsedPercent: fieldPercent(raw["used_percent"]),
			ResetsAtMS:  fieldMillis(raw["resets_at_ms"]),
			ExpiresAtMS: fieldMillis(raw["expires_at_ms"]),
		})
	}
	return plan, nil
}

// logGaps 在日志里保留额度查询失败的原因，界面之外也能排查。
func (q *accountQuota) logGaps(label string) {
	if q.BalanceError == "" && q.PlanError == "" {
		return
	}
	log.Printf("quota refresh %s balance=%q plan=%q", label, q.BalanceError, q.PlanError)
}

// fetchQuota 用 API Key 查询余额与套餐额度，两个请求互不影响。
func (a *app) fetchQuota(profile, apiKey string) *accountQuota {
	ctx, cancel := context.WithTimeout(context.Background(), quotaTimeout)
	defer cancel()
	accountsEndpoint, usageEndpoint := stepQuotaEndpoints(profile)
	if a.quotaEndpoints != nil {
		accountsEndpoint, usageEndpoint = a.quotaEndpoints(profile)
	}
	snapshot := &accountQuota{FetchedAt: time.Now().Format(time.RFC3339)}
	var group sync.WaitGroup
	group.Add(2)
	go func() {
		defer group.Done()
		balance, err := fetchBalance(ctx, accountsEndpoint, apiKey)
		if err != nil {
			snapshot.BalanceError = err.Error()
			return
		}
		snapshot.Balance = balance
	}()
	go func() {
		defer group.Done()
		plan, err := fetchPlan(ctx, usageEndpoint, apiKey)
		if err != nil {
			snapshot.PlanError = err.Error()
			return
		}
		snapshot.Plan = plan
	}()
	group.Wait()
	return snapshot
}

// refreshAccountQuota 查询并保存单个账号的额度快照。上游失败不算请求失败，原因写进快照。
func (a *app) refreshAccountQuota(id string) (*account, error) {
	if a.admin == nil {
		return nil, errAccountNotFound
	}
	a.admin.mu.RLock()
	var target account
	found := false
	for _, item := range a.admin.Accounts {
		if item.ID == id {
			target, found = item, true
			break
		}
	}
	a.admin.mu.RUnlock()
	if !found {
		return nil, errAccountNotFound
	}
	if target.APIKey == "" {
		return nil, errAccountNoKey
	}

	a.quotaMu.Lock()
	defer a.quotaMu.Unlock()
	snapshot := a.fetchQuota(target.Profile, target.APIKey)
	snapshot.logGaps("account " + id)

	a.admin.mu.Lock()
	defer a.admin.mu.Unlock()
	for i := range a.admin.Accounts {
		item := &a.admin.Accounts[i]
		if item.ID != id {
			continue
		}
		if item.APIKey != target.APIKey || item.Profile != target.Profile {
			return nil, errAccountChanged
		}
		item.Quota = snapshot
		if err := a.admin.saveLocked(); err != nil {
			return nil, err
		}
		public := *item
		public.APIKey = ""
		return &public, nil
	}
	return nil, errAccountNotFound
}

func (a *app) refreshDefaultQuota() {
	if a.admin == nil || a.cfg.apiKey == "" || !officialStepAPI(a.cfg.baseURL) {
		return
	}
	a.quotaMu.Lock()
	defer a.quotaMu.Unlock()
	snapshot := a.fetchQuota(profileFromBaseURL(a.cfg.baseURL), a.cfg.apiKey)
	snapshot.logGaps("default key")
	a.admin.mu.Lock()
	defer a.admin.mu.Unlock()
	a.admin.DefaultQuota = snapshot
	_ = a.admin.saveLocked()
}

func (a *app) refreshAllQuota() {
	if a.admin == nil {
		return
	}
	a.admin.mu.RLock()
	ids := make([]string, 0, len(a.admin.Accounts))
	for _, item := range a.admin.Accounts {
		if item.APIKey != "" {
			ids = append(ids, item.ID)
		}
	}
	a.admin.mu.RUnlock()
	a.refreshDefaultQuota()
	for _, id := range ids {
		_, _ = a.refreshAccountQuota(id)
	}
}

// runQuotaRefresh 在启动时和每个间隔刷新全部额度，ctx 结束后退出。
func (a *app) runQuotaRefresh(ctx context.Context, interval time.Duration) {
	a.refreshAllQuota()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.refreshAllQuota()
		}
	}
}

func (a *app) handleQuota(w http.ResponseWriter, r *http.Request, id string) int {
	if r.Method != http.MethodPost {
		apiError(w, http.StatusMethodNotAllowed, "Use POST to refresh quota", "invalid_request_error")
		return http.StatusMethodNotAllowed
	}
	if id == "" {
		a.refreshAllQuota()
		writeJSON(w, http.StatusOK, a.accountsResponse())
		return http.StatusOK
	}
	item, err := a.refreshAccountQuota(id)
	if err != nil {
		status := http.StatusInternalServerError
		kind := "internal_error"
		switch {
		case errors.Is(err, errAccountNotFound):
			status, kind = http.StatusNotFound, "not_found"
		case errors.Is(err, errAccountNoKey), errors.Is(err, errAccountChanged):
			status, kind = http.StatusBadRequest, "invalid_request_error"
		}
		apiError(w, status, err.Error(), kind)
		return status
	}
	writeJSON(w, http.StatusOK, item)
	return http.StatusOK
}
