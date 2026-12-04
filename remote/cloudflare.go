package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// cloudflareAPI 是 Cloudflare REST API 的根地址。
const cloudflareAPI = "https://api.cloudflare.com/client/v4"

// cfNotFoundCodes 是 Cloudflare 表示「没有这个资源」的错误码（Worker、服务、workers.dev 子域），和 wrangler 的判断一致。
var cfNotFoundCodes = []int{10007, 10090, 10092}

// cfRetryDelays 是遇到 429 或 5xx 时，每次重试前的等待。
var cfRetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// DeployAccount 是一个可以部署到的 Cloudflare 账号。
type DeployAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// cfError 是 Cloudflare API 返回的错误：HTTP 状态码，以及它给的第一个错误码和说明。
type cfError struct {
	Status  int
	Code    int
	Message string
}

func (e *cfError) Error() string {
	return fmt.Sprintf("Cloudflare 返回错误（HTTP %d，代码 %d）：%s", e.Status, e.Code, e.Message)
}

func isCFNotFound(err error) bool {
	var ce *cfError
	return errors.As(err, &ce) && slices.Contains(cfNotFoundCodes, ce.Code)
}

// cfClient 调用 Cloudflare API。请求体都在内存里，重试时原样再发一次。
type cfClient struct {
	base  string
	token string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

func newCFClient(base, token string) *cfClient {
	return &cfClient{base: base, token: token, http: &http.Client{
		Timeout:       60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// cfRequest 是一次请求的内容。auth 为空时用 API Token；上传静态资源时换成 Cloudflare 发的临时 JWT。
type cfRequest struct {
	body        []byte
	contentType string
	sensitive   []string
	auth        string
	header      http.Header
}

func cfJSON(v any) cfRequest {
	b, _ := json.Marshal(v)
	return cfRequest{body: b, contentType: "application/json"}
}

// call 发一个请求，把返回的 result 解到 out（可以为 nil）。429 和 5xx 等一会儿重试，最多 3 次。
func (c *cfClient) call(ctx context.Context, method, path string, req cfRequest, out any) error {
	for attempt := 0; ; attempt++ {
		status, err := c.once(ctx, method, path, req, out)
		// 网络错误（连接被重置、本机地址变了）也重试：这里的请求重发一次都没有副作用。请求被取消时不重试。
		retry := status == cfNetFailure || status == http.StatusTooManyRequests || status >= 500
		if err == nil || !retry || ctx.Err() != nil || attempt >= len(cfRetryDelays) {
			return err
		}
		if err := c.sleep(ctx, cfRetryDelays[attempt]); err != nil {
			return err
		}
	}
}

// cfNetFailure 是 once 在请求没发出去或返回没读完时给的「状态码」。
const cfNetFailure = -1

func (c *cfClient) once(ctx context.Context, method, path string, req cfRequest, out any) (int, error) {
	var body io.Reader
	if req.body != nil {
		body = bytes.NewReader(req.body)
	}
	hr, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, err
	}
	for k, v := range req.header {
		hr.Header[k] = v
	}
	auth := req.auth
	if auth == "" {
		auth = c.token
	}
	hr.Header.Set("Authorization", "Bearer "+auth)
	if req.contentType != "" {
		hr.Header.Set("Content-Type", req.contentType)
	}
	resp, err := c.http.Do(hr)
	if err != nil {
		return cfNetFailure, fmt.Errorf("连不上 Cloudflare：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return cfNetFailure, fmt.Errorf("连不上 Cloudflare：%w", err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && len(bytes.TrimSpace(raw)) == 0 {
		return resp.StatusCode, nil // 比如解绑域名成功时回 204，没有返回体
	}
	var env struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return resp.StatusCode, &cfError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	if !env.Success || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &cfError{Status: resp.StatusCode}
		if len(env.Errors) > 0 {
			e.Code, e.Message = env.Errors[0].Code, env.Errors[0].Message
			for _, secret := range append([]string{c.token, req.auth}, req.sensitive...) {
				if secret != "" {
					e.Message = strings.ReplaceAll(e.Message, secret, "[redacted]")
				}
			}
		}
		return resp.StatusCode, e
	}
	if out != nil && len(env.Result) > 0 && string(env.Result) != "null" {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return resp.StatusCode, fmt.Errorf("Cloudflare 的返回看不懂：%w", err)
		}
	}
	return resp.StatusCode, nil
}
