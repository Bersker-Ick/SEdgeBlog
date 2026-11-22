package searchsubmit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Result is what gets stored as evidence for one engine run.
type Result struct {
	StatusCode int
	Submitted  int
	Message    string
}

// Failure carries the retry decision. Permanent failures (bad token, rejected
// payload, wrong host) are never retried: retrying them only burns quota.
type Failure struct {
	Permanent bool
	Status    int
	Message   string
}

func (f *Failure) Error() string { return f.Message }

func permanent(status int, message string) *Failure {
	return &Failure{Permanent: true, Status: status, Message: message}
}

func transient(status int, message string) *Failure {
	return &Failure{Status: status, Message: message}
}

// SendConfig is everything one engine needs; endpoints are injectable so tests
// can exercise the exact wire format without touching the network.
type SendConfig struct {
	Engine   Engine
	Endpoint string
	// AllowedHosts pins the endpoint. Production passes exactly one host per
	// engine; tests pass the loopback host of their httptest server.
	AllowedHosts []string
	SiteURL      string
	URLs         []string
	Creds        Credentials
	Settings     Settings
}

func hostAllowed(endpoint *url.URL, allowed []string) bool {
	for _, host := range allowed {
		if host != "" && endpoint.Host == host {
			return true
		}
	}
	return false
}

// DefaultEndpoint returns the production endpoint for an engine.
func DefaultEndpoint(engine Engine) string {
	switch engine {
	case EngineBaidu:
		return "https://data.zz.baidu.com/urls"
	case EngineIndexNow:
		return "https://api.indexnow.org/indexnow"
	case EngineGoogle:
		return "https://indexing.googleapis.com/v1/urlNotifications:publish"
	}
	return ""
}

// Send performs one attempt against one engine.
func Send(ctx context.Context, client *http.Client, cfg SendConfig) (Result, *Failure) {
	switch cfg.Engine {
	case EngineBaidu:
		return sendBaidu(ctx, client, cfg)
	case EngineIndexNow:
		return sendIndexNow(ctx, client, cfg)
	case EngineGoogle:
		return sendGoogle(ctx, client, cfg)
	}
	return Result{}, permanent(0, "未知的推送通道")
}

func sendBaidu(ctx context.Context, client *http.Client, cfg SendConfig) (Result, *Failure) {
	if cfg.Creds.BaiduToken == "" {
		return Result{}, permanent(0, "未配置百度推送 token")
	}
	site := HostOf(cfg.SiteURL)
	if site == "" {
		return Result{}, permanent(0, "站点地址无效")
	}
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || !hostAllowed(endpoint, cfg.AllowedHosts) {
		return Result{}, permanent(0, "百度接口地址不在白名单")
	}
	query := endpoint.Query()
	query.Set("site", site)
	query.Set("token", cfg.Creds.BaiduToken)
	endpoint.RawQuery = query.Encode()

	body := strings.Join(cfg.URLs, "\n")
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), strings.NewReader(body))
	if err != nil {
		return Result{}, permanent(0, "百度请求构造失败")
	}
	request.Header.Set("Content-Type", "text/plain")

	status, payload, failure := do(client, request, 64<<10)
	if failure != nil {
		return Result{}, failure
	}
	var parsed struct {
		Success     int    `json:"success"`
		Remain      int    `json:"remain"`
		NotSameSite []any  `json:"not_same_site"`
		NotValid    []any  `json:"not_valid"`
		Error       int    `json:"error"`
		Message     string `json:"message"`
	}
	_ = json.Unmarshal(payload, &parsed)
	if status != http.StatusOK {
		if status >= 400 && status < 500 {
			return Result{}, permanent(status, fmt.Sprintf("百度拒绝了请求（%d）：%s", status, shortMessage(parsed.Message)))
		}
		return Result{}, transient(status, fmt.Sprintf("百度接口异常（%d）", status))
	}
	if parsed.Error != 0 {
		return Result{}, permanent(parsed.Error, fmt.Sprintf("百度返回错误 %d：%s", parsed.Error, shortMessage(parsed.Message)))
	}
	message := fmt.Sprintf("百度接受 %d 条", parsed.Success)
	if parsed.Success == 0 && len(cfg.URLs) > 0 {
		message = "百度未接受任何地址"
	}
	if len(parsed.NotValid) > 0 {
		message += fmt.Sprintf("，%d 条无效", len(parsed.NotValid))
	}
	return Result{StatusCode: status, Submitted: parsed.Success, Message: message}, nil
}

func sendIndexNow(ctx context.Context, client *http.Client, cfg SendConfig) (Result, *Failure) {
	if cfg.Creds.IndexNow == "" {
		return Result{}, permanent(0, "未配置 IndexNow 密钥")
	}
	host := HostOf(cfg.SiteURL)
	if host == "" {
		return Result{}, permanent(0, "站点地址无效")
	}
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || !hostAllowed(endpoint, cfg.AllowedHosts) {
		return Result{}, permanent(0, "IndexNow 接口地址不在白名单")
	}
	payload := map[string]any{
		"host":    host,
		"key":     cfg.Creds.IndexNow,
		"urlList": cfg.URLs,
	}
	if cfg.Settings.IndexNowKeyLocation != "" {
		payload["keyLocation"] = cfg.Settings.IndexNowKeyLocation
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Result{}, permanent(0, "IndexNow 请求构造失败")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(encoded))
	if err != nil {
		return Result{}, permanent(0, "IndexNow 请求构造失败")
	}
	request.Header.Set("Content-Type", "application/json; charset=utf-8")

	status, _, failure := do(client, request, 8<<10)
	if failure != nil {
		return Result{}, failure
	}
	// IndexNow answers 200 (accepted) or 202 (accepted, key pending validation).
	if status == http.StatusOK || status == http.StatusAccepted {
		return Result{StatusCode: status, Submitted: len(cfg.URLs), Message: fmt.Sprintf("IndexNow 接受 %d 条", len(cfg.URLs))}, nil
	}
	if status == http.StatusTooManyRequests {
		return Result{}, transient(status, indexNowMessage(status))
	}
	if status >= 400 && status < 500 {
		return Result{}, permanent(status, indexNowMessage(status))
	}
	return Result{}, transient(status, fmt.Sprintf("IndexNow 接口异常（%d）", status))
}

func indexNowMessage(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "IndexNow 拒绝了请求（400）：地址格式无效"
	case http.StatusForbidden:
		return "IndexNow 拒绝了请求（403）：密钥文件无法访问或密钥不匹配"
	case http.StatusUnprocessableEntity:
		return "IndexNow 拒绝了请求（422）：地址不属于声明的站点"
	case http.StatusTooManyRequests:
		return "IndexNow 限流（429）：请稍后再试"
	}
	return fmt.Sprintf("IndexNow 拒绝了请求（%d）", status)
}

// Google Indexing API is the weakest of the three: it only guarantees job
// posting and livestream pages, and the daily quota is small. We push a handful
// of the newest URLs per release and say so in the stored message.
const googleBatch = 5

func sendGoogle(ctx context.Context, client *http.Client, cfg SendConfig) (Result, *Failure) {
	if cfg.Creds.Google == nil {
		return Result{}, permanent(0, "未配置 Google 服务账号")
	}
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || !hostAllowed(endpoint, cfg.AllowedHosts) {
		return Result{}, permanent(0, "Google 接口地址不在白名单")
	}
	token, failure := googleAccessToken(ctx, client, cfg.Creds.Google)
	if failure != nil {
		return Result{}, failure
	}
	targets := cfg.URLs
	if len(targets) > googleBatch {
		targets = targets[:googleBatch]
	}
	submitted, last := 0, ""
	for _, target := range targets {
		body, err := json.Marshal(map[string]string{"url": target, "type": "URL_UPDATED"})
		if err != nil {
			continue
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
		if err != nil {
			continue
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		status, payload, failure := do(client, request, 32<<10)
		if failure != nil {
			if !failure.Permanent {
				return Result{}, failure
			}
			last = failure.Message
			break
		}
		if status == http.StatusOK {
			submitted++
			continue
		}
		last = googleMessage(status, payload)
		if status >= 400 && status < 500 {
			// A per-URL rejection (unverified site, quota) is permanent for this
			// run; continuing would only repeat the same error.
			break
		}
	}
	message := fmt.Sprintf("Google 接受 %d 条", submitted)
	if len(cfg.URLs) > len(targets) {
		message += fmt.Sprintf("（本次只提交最新的 %d 条，共 %d 条变更）", len(targets), len(cfg.URLs))
	}
	if last != "" {
		message += "；" + last
	}
	if submitted == 0 && last != "" {
		// Every URL was rejected; repeating the call would produce the same answer.
		return Result{}, permanent(0, message)
	}
	return Result{StatusCode: 200, Submitted: submitted, Message: message}, nil
}

func googleMessage(status int, payload []byte) string {
	var parsed struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	_ = json.Unmarshal(payload, &parsed)
	detail := shortMessage(parsed.Error.Message)
	switch status {
	case http.StatusForbidden:
		return "Google 拒绝（403）：站点未在 Search Console 验证，或服务账号无权限"
	case http.StatusTooManyRequests:
		return "Google 配额已用尽（429）"
	case http.StatusBadRequest:
		return "Google 拒绝了地址（400）：" + detail
	}
	if detail == "" {
		return fmt.Sprintf("Google 返回 %d", status)
	}
	return fmt.Sprintf("Google 返回 %d：%s", status, detail)
}

func googleAccessToken(ctx context.Context, client *http.Client, account *ServiceAccount) (string, *Failure) {
	assertion, err := SignJWT(account, "https://www.googleapis.com/auth/indexing", nowFunc())
	if err != nil {
		return "", permanent(0, err.Error())
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, account.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", permanent(0, "Google 令牌请求构造失败")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, payload, failure := do(client, request, 32<<10)
	if failure != nil {
		return "", failure
	}
	if status != http.StatusOK {
		if status >= 400 && status < 500 {
			return "", permanent(status, fmt.Sprintf("Google 令牌被拒绝（%d）：检查服务账号与时钟", status))
		}
		return "", transient(status, fmt.Sprintf("Google 令牌接口异常（%d）", status))
	}
	var parsed struct {
		AccessToken string `json:"access_token"`
	}
	if err = json.Unmarshal(payload, &parsed); err != nil || parsed.AccessToken == "" {
		return "", permanent(status, "Google 令牌响应缺少 access_token")
	}
	return parsed.AccessToken, nil
}

// do executes a request and returns the status plus a bounded body. Transport
// errors and 5xx are transient; 4xx is the caller's problem to classify.
func do(client *http.Client, request *http.Request, limit int64) (int, []byte, *Failure) {
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, nil, transient(0, "请求超时")
		}
		return 0, nil, transient(0, "网络请求失败")
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, limit))
	if err != nil {
		return response.StatusCode, nil, transient(response.StatusCode, "读取响应失败")
	}
	if response.StatusCode >= 500 {
		return response.StatusCode, payload, transient(response.StatusCode, fmt.Sprintf("接口返回 %d", response.StatusCode))
	}
	return response.StatusCode, payload, nil
}

func shortMessage(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "无说明"
	}
	runes := []rune(value)
	if len(runes) > 120 {
		return string(runes[:120]) + "…"
	}
	return value
}
