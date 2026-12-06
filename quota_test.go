package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newQuotaFixture 起一个假的 Step 额度接口，按 Bearer Key 决定返回哪种账号状态。
// 返回的 usage 形状取自官方客户端 decodePlanUsage 的校验规则。
func newQuotaFixture(t *testing.T, cfg config) (*app, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	step := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if key == "" {
			t.Error("quota request is missing the API key")
		}
		switch r.URL.Path {
		case "/v1/accounts":
			switch key {
			case "broken":
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"error":{"message":"Incorrect API key provided broken","type":"invalid_api_key"}}`)
			case "plan-down":
				io.WriteString(w, `{"object":"account","type":"prepaid","balance":42,"total_cash_balance":42,"total_voucher_balance":0}`)
			case "coding":
				io.WriteString(w, `{"object":"account","type":"prepaid","balance":20,"total_cash_balance":0,"total_voucher_balance":20}`)
			default:
				io.WriteString(w, `{"object":"account","type":"prepaid","balance":13.77,"total_cash_balance":0.00,"total_voucher_balance":13.77}`)
			}
		case "/step_plan/v1/usage":
			switch key {
			case "broken":
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"error":{"message":"Incorrect API key provided","type":"invalid_api_key"}}`)
			case "plan-down":
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, `{"error":{"message":"server busy"}}`)
			case "coding":
				io.WriteString(w, `{"schema_version":1,"observed_at_ms":1796573625462,"scope":"personal_account","account":{"id":"1"},`+
					`"plan":{"state":"known","family":"coding","name":"Step Plan Pro","subscription":{"id":"77","expires_at_ms":1800000000000}},`+
					`"quota":{"state":"known","allowed":true,"reason":null,"windows":[`+
					`{"id":"five_hour","limited":true,"used_percent":32.5,"resets_at_ms":1796577225462},`+
					`{"id":"weekly","limited":false,"used_percent":null,"resets_at_ms":1796660025462}],"credit_buckets":[]}}`)
			case "token":
				io.WriteString(w, `{"schema_version":1,"observed_at_ms":1796573625462,"scope":"personal_account","account":{"id":"2"},`+
					`"plan":{"state":"known","family":"token","name":"Step Plan Token","subscription":null},`+
					`"quota":{"state":"known","allowed":true,"reason":null,"windows":[],"credit_buckets":[`+
					`{"type":"subscription","total":"16000000000","remaining":"15200000000","used_percent":5,"resets_at_ms":1798739225462,"expires_at_ms":null},`+
					`{"type":"topup","total":"3000000","remaining":"1234567","used_percent":58.85,"resets_at_ms":null,"expires_at_ms":1799160000000}]}}`)
			default:
				io.WriteString(w, `{"schema_version":1,"observed_at_ms":1796573625462,"scope":"personal_account","account":{"id":"440040670092812288"},`+
					`"plan":{"state":"known","family":"none","name":null,"subscription":null},`+
					`"quota":{"state":"known","allowed":false,"reason":"no_active_subscription","windows":[],"credit_buckets":[]}}`)
			}
		default:
			t.Errorf("unexpected quota path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(step.Close)
	a := &app{
		cfg:   cfg,
		admin: &adminState{file: filepath.Join(t.TempDir(), "admin.json"), Usage: map[string]*usageStats{}},
		quotaEndpoints: func(string) (string, string) {
			return step.URL + "/v1/accounts", step.URL + "/step_plan/v1/usage"
		},
	}
	return a, &calls
}

func adminCall(t *testing.T, a *app, method, path, body string) (int, string) {
	t.Helper()
	proxy := httptest.NewServer(a)
	t.Cleanup(proxy.Close)
	req, err := http.NewRequest(method, proxy.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer local")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(data)
}

type quotaList struct {
	Items   []account          `json:"items"`
	Default defaultAccountView `json:"default"`
}

func refreshAll(t *testing.T, a *app) (quotaList, string) {
	t.Helper()
	status, body := adminCall(t, a, http.MethodPost, "/api/admin/quota", "")
	if status != http.StatusOK {
		t.Fatalf("quota refresh status=%d body=%s", status, body)
	}
	var list quotaList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	return list, body
}

func near(value, want float64) bool {
	return value > want-1e-9 && value < want+1e-9
}

func TestQuotaDefaultKeyWithoutSubscription(t *testing.T) {
	a, calls := newQuotaFixture(t, config{apiKey: "none", token: "local", baseURL: "https://api.stepfun.com/v1"})
	list, body := refreshAll(t, a)

	def := list.Default
	if !def.Configured || !def.QuotaSupported || !def.InUse {
		t.Fatalf("default key view is wrong: %+v", def)
	}
	if def.Profile != "platform_cn" {
		t.Fatalf("default profile = %q", def.Profile)
	}
	quota := def.Quota
	if quota == nil || quota.FetchedAt == "" {
		t.Fatal("default key has no quota snapshot")
	}
	if quota.Balance == nil || !near(quota.Balance.Balance, 13.77) || !near(quota.Balance.VoucherBalance, 13.77) || !near(quota.Balance.CashBalance, 0) {
		t.Fatalf("balance = %+v, err = %q", quota.Balance, quota.BalanceError)
	}
	if quota.Plan == nil || quota.Plan.Family != "none" || quota.Plan.Allowed || quota.Plan.Reason != "no_active_subscription" {
		t.Fatalf("plan = %+v, err = %q", quota.Plan, quota.PlanError)
	}
	if quota.Plan.AccountID != "440040670092812288" || quota.Plan.ObservedAtMS != 1796573625462 {
		t.Fatalf("plan identity = %+v", quota.Plan)
	}
	// 空集合要输出成 []，界面才能区分「没有窗口」和「字段缺失」。
	for _, want := range []string{`"items":[]`, `"windows":[]`, `"creditBuckets":[]`} {
		if !strings.Contains(body, want) {
			t.Fatalf("response is missing %s: %s", want, body)
		}
	}
	if strings.Contains(body, "balanceError") || strings.Contains(body, "planError") {
		t.Fatalf("a successful snapshot must not carry error fields: %s", body)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected one balance and one usage call, got %d", calls.Load())
	}

	// 快照要落盘，重启后界面不会先空一下。
	raw, err := os.ReadFile(a.admin.filePath())
	if err != nil {
		t.Fatal(err)
	}
	var saved adminState
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.DefaultQuota == nil || saved.DefaultQuota.Balance == nil || !near(saved.DefaultQuota.Balance.Balance, 13.77) || saved.DefaultQuota.Plan == nil {
		t.Fatalf("persisted default quota is wrong: %s", raw)
	}
}

func TestQuotaPlanShapesAndUpstreamFailures(t *testing.T) {
	a, _ := newQuotaFixture(t, config{apiKey: "none", token: "local", baseURL: "https://api.stepfun.com/v1"})
	ids := map[string]string{}
	for _, input := range []string{
		`{"name":"coding","profile":"step_plan","apiKey":"coding"}`,
		`{"name":"token","profile":"platform_oversea","apiKey":"token"}`,
		`{"name":"broken","profile":"platform_cn","apiKey":"broken"}`,
		`{"name":"plan-down","profile":"step_plan","apiKey":"plan-down"}`,
	} {
		status, body := adminCall(t, a, http.MethodPost, "/api/admin/accounts", input)
		if status != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", input, status, body)
		}
		var created account
		if err := json.Unmarshal([]byte(body), &created); err != nil {
			t.Fatal(err)
		}
		ids[created.Name] = created.ID
		if strings.Contains(body, `"apiKey":"`) || created.Quota != nil {
			t.Fatalf("created account must hide its key and start without quota: %s", body)
		}
	}

	list, _ := refreshAll(t, a)
	if len(list.Items) != 4 || list.Default.InUse {
		t.Fatalf("expected 4 accounts and an idle default key: %+v", list.Default)
	}
	byName := map[string]account{}
	for _, item := range list.Items {
		byName[item.Name] = item
		if item.APIKey != "" {
			t.Fatalf("account %s leaked its key", item.Name)
		}
	}

	coding := byName["coding"].Quota
	if coding == nil || coding.Balance == nil || !near(coding.Balance.Balance, 20) {
		t.Fatalf("coding balance = %+v", coding)
	}
	plan := coding.Plan
	if plan == nil || plan.Family != "coding" || plan.Name != "Step Plan Pro" || !plan.Allowed || plan.QuotaState != "known" {
		t.Fatalf("coding plan = %+v", plan)
	}
	if plan.Subscription == nil || plan.Subscription.ID != "77" || plan.Subscription.ExpiresAtMS != 1800000000000 {
		t.Fatalf("coding subscription = %+v", plan.Subscription)
	}
	if len(plan.Windows) != 2 || len(plan.CreditBuckets) != 0 {
		t.Fatalf("coding windows = %+v", plan.Windows)
	}
	five, weekly := plan.Windows[0], plan.Windows[1]
	if five.ID != "five_hour" || !five.Limited || five.UsedPercent == nil || !near(*five.UsedPercent, 32.5) || five.ResetsAtMS != 1796577225462 {
		t.Fatalf("five hour window = %+v", five)
	}
	if weekly.ID != "weekly" || weekly.Limited || weekly.UsedPercent != nil {
		t.Fatalf("weekly window = %+v", weekly)
	}

	token := byName["token"].Quota
	if token == nil || token.Plan == nil || token.Plan.Family != "token" || len(token.Plan.Windows) != 0 || len(token.Plan.CreditBuckets) != 2 {
		t.Fatalf("token plan = %+v", token)
	}
	sub, topup := token.Plan.CreditBuckets[0], token.Plan.CreditBuckets[1]
	if sub.Type != "subscription" || sub.Total != "16000000000" || sub.Remaining != "15200000000" || sub.UsedPercent == nil || !near(*sub.UsedPercent, 5) || sub.ExpiresAtMS != 0 {
		t.Fatalf("subscription bucket = %+v", sub)
	}
	if topup.Type != "topup" || topup.Remaining != "1234567" || topup.UsedPercent == nil || !near(*topup.UsedPercent, 58.85) || topup.ExpiresAtMS != 1799160000000 {
		t.Fatalf("topup bucket = %+v", topup)
	}

	broken := byName["broken"].Quota
	if broken == nil || broken.Balance != nil || broken.Plan != nil {
		t.Fatalf("a rejected key must not produce numbers: %+v", broken)
	}
	// 上游报错里带回的 Key 必须脱敏。
	if !strings.Contains(broken.BalanceError, "HTTP 401: Incorrect API key provided ***") || strings.Contains(broken.BalanceError, "broken") {
		t.Fatalf("balance error = %q", broken.BalanceError)
	}
	if !strings.Contains(broken.PlanError, "HTTP 401") {
		t.Fatalf("plan error = %q", broken.PlanError)
	}

	// 余额和套餐各自成败：套餐接口挂了，余额照常展示。
	status, body := adminCall(t, a, http.MethodPost, "/api/admin/accounts/"+ids["plan-down"]+"/quota", "")
	var single account
	if err := json.Unmarshal([]byte(body), &single); err != nil || status != http.StatusOK {
		t.Fatalf("single refresh status=%d body=%s", status, body)
	}
	if single.ID != ids["plan-down"] || single.Quota == nil || single.Quota.Balance == nil || !near(single.Quota.Balance.Balance, 42) || single.Quota.Plan != nil {
		t.Fatalf("plan-down snapshot = %+v", single.Quota)
	}
	if !strings.Contains(single.Quota.PlanError, "HTTP 500: server busy") {
		t.Fatalf("plan error = %q", single.Quota.PlanError)
	}
}

func TestQuotaRefusesUnknownAccountAndWrongMethod(t *testing.T) {
	a, calls := newQuotaFixture(t, config{apiKey: "none", token: "local", baseURL: "https://api.stepfun.com/v1"})
	if status, body := adminCall(t, a, http.MethodPost, "/api/admin/accounts/missing/quota", ""); status != http.StatusNotFound {
		t.Fatalf("unknown account: status=%d body=%s", status, body)
	}
	if status, body := adminCall(t, a, http.MethodGet, "/api/admin/quota", ""); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET quota: status=%d body=%s", status, body)
	}
	if calls.Load() != 0 {
		t.Fatalf("rejected requests must not reach Step, calls=%d", calls.Load())
	}
	proxy := httptest.NewServer(a)
	defer proxy.Close()
	res, err := http.Post(proxy.URL+"/api/admin/quota", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("quota without the local token: status=%d", res.StatusCode)
	}
}

func TestQuotaSkipsRelayUpstream(t *testing.T) {
	a, calls := newQuotaFixture(t, config{apiKey: "relay-key", token: "local", baseURL: "https://relay.example.com/v1"})
	list, _ := refreshAll(t, a)
	if calls.Load() != 0 {
		t.Fatalf("a relay key must not be sent to the official quota endpoints, calls=%d", calls.Load())
	}
	if list.Default.QuotaSupported || list.Default.Quota != nil || list.Default.Profile != "platform_cn" {
		t.Fatalf("relay default view = %+v", list.Default)
	}
}

func TestQuotaEndpointsFollowProfile(t *testing.T) {
	cases := map[string][2]string{
		"platform_cn":       {"https://api.stepfun.com/v1/accounts", "https://api.stepfun.com/step_plan/v1/usage"},
		"step_plan":         {"https://api.stepfun.com/v1/accounts", "https://api.stepfun.com/step_plan/v1/usage"},
		"platform_oversea":  {"https://api.stepfun.ai/v1/accounts", "https://api.stepfun.ai/step_plan/v1/usage"},
		"step_plan_oversea": {"https://api.stepfun.ai/v1/accounts", "https://api.stepfun.ai/step_plan/v1/usage"},
	}
	for profile, want := range cases {
		accounts, usage := stepQuotaEndpoints(profile)
		if accounts != want[0] || usage != want[1] {
			t.Fatalf("%s: %s %s", profile, accounts, usage)
		}
	}
	for raw, want := range map[string]bool{
		"https://api.stepfun.com/v1":          true,
		"https://api.stepfun.ai/step_plan/v1": true,
		"https://relay.example.com/v1":        false,
		"https://api.stepfun.com.evil.tld/":   false,
		"://bad":                              false,
	} {
		if got := officialStepAPI(raw); got != want {
			t.Fatalf("officialStepAPI(%q) = %v", raw, got)
		}
	}
}

func TestRunQuotaRefreshesOnceThenStops(t *testing.T) {
	a, calls := newQuotaFixture(t, config{apiKey: "none", token: "local", baseURL: "https://api.stepfun.com/v1"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		a.runQuotaRefresh(ctx, time.Hour)
		close(done)
	}()
	deadline := time.After(5 * time.Second)
	ready := func() bool {
		a.admin.mu.RLock()
		defer a.admin.mu.RUnlock()
		return a.admin.DefaultQuota != nil
	}
	for !ready() {
		select {
		case <-deadline:
			t.Fatal("startup refresh never ran")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-deadline:
		t.Fatal("quota refresh loop did not stop after cancellation")
	}
	if calls.Load() != 2 {
		t.Fatalf("an hour interval must only run the startup refresh, calls=%d", calls.Load())
	}
}
