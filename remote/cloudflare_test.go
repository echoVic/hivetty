package remote

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func cfTestClient(t *testing.T, h http.HandlerFunc) (*cfClient, *[]time.Duration) {
	t.Helper()
	c := newCFClient("https://cloudflare.example.test", "tok")
	c.http = handlerClient(h)
	var slept []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	return c, &slept
}

func TestCFClientDecodesResult(t *testing.T) {
	c, _ := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/accounts" {
			t.Errorf("请求不对: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":[{"id":"a1","name":"Mine"}]}`))
	})
	var out []DeployAccount
	if err := c.call(context.Background(), http.MethodGet, "/accounts", cfRequest{}, &out); err != nil || len(out) != 1 || out[0].ID != "a1" {
		t.Fatalf("应解出 result: %+v %v", out, err)
	}
}

func TestCFClientUsesUploadJWTWhenGiven(t *testing.T) {
	c, _ := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer jwt-1" || r.Header.Get("Content-Type") != "text/x" || r.Header.Get("X-A") != "b" {
			t.Error("头不对")
		}
		_, _ = w.Write([]byte(`{"success":true,"result":null}`))
	})
	req := cfRequest{body: []byte("x"), contentType: "text/x", auth: "jwt-1", header: http.Header{"X-A": {"b"}}}
	if err := c.call(context.Background(), http.MethodPost, "/x", req, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCFClientReportsErrors(t *testing.T) {
	c, slept := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}],"result":null}`))
	})
	err := c.call(context.Background(), http.MethodGet, "/accounts", cfRequest{}, nil)
	var ce *cfError
	if !errors.As(err, &ce) || ce.Status != 403 || ce.Code != 10000 || ce.Message != "Authentication error" {
		t.Fatalf("应返回 cfError: %#v", err)
	}
	if len(*slept) != 0 {
		t.Fatal("4xx 不应重试")
	}
	if isCFNotFound(err) || !isCFNotFound(&cfError{Status: 404, Code: 10007}) || !isCFNotFound(&cfError{Status: 404, Code: 10090}) {
		t.Fatal("isCFNotFound 判断不对")
	}
}

func TestCFClientRetriesRateLimitAndServerErrors(t *testing.T) {
	var n atomic.Int32
	c, slept := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":971,"message":"slow down"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"result":{}}`))
	})
	if err := c.call(context.Background(), http.MethodGet, "/x", cfRequest{}, nil); err != nil || n.Load() != 2 {
		t.Fatalf("429 后应重试成功: n=%d err=%v", n.Load(), err)
	}

	n.Store(0)
	c2, slept2 := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html>bad gateway</html>"))
	})
	err := c2.call(context.Background(), http.MethodGet, "/x", cfRequest{}, nil)
	var ce *cfError
	if !errors.As(err, &ce) || ce.Status != 502 || n.Load() != 4 {
		t.Fatalf("5xx 应重试 3 次后报错: n=%d err=%v", n.Load(), err)
	}
	if !slices.Equal(*slept2, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) || len(*slept) != 1 {
		t.Fatalf("重试间隔不对: %v %v", *slept, *slept2)
	}
}

// 解绑域名等接口成功时回 204，没有返回体。
func TestCFClientAcceptsEmptySuccess(t *testing.T) {
	c, _ := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if err := c.call(context.Background(), http.MethodDelete, "/x", cfRequest{}, nil); err != nil {
		t.Fatalf("204 应算成功: %v", err)
	}
}

type flakyTransport struct {
	fails atomic.Int32
	next  http.RoundTripper
}

func (f *flakyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.fails.Add(-1) >= 0 {
		return nil, errors.New("read: can't assign requested address")
	}
	return f.next.RoundTrip(r)
}

// 网络抖一下（连接被重置、本机地址变了）时和 5xx 一样等一会儿重试；请求被取消时不重试。
func TestCFClientRetriesNetworkErrors(t *testing.T) {
	c, slept := cfTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"result":{}}`))
	})
	ft := &flakyTransport{next: c.http.Transport}
	ft.fails.Store(2)
	c.http.Transport = ft
	if err := c.call(context.Background(), http.MethodGet, "/x", cfRequest{}, nil); err != nil || len(*slept) != 2 {
		t.Fatalf("网络错误应重试后成功: slept=%v err=%v", *slept, err)
	}

	ft.fails.Store(10)
	*slept = nil
	err := c.call(context.Background(), http.MethodGet, "/x", cfRequest{}, nil)
	if err == nil || len(*slept) != len(cfRetryDelays) {
		t.Fatalf("一直连不上时应重试 %d 次后报错: slept=%v err=%v", len(cfRetryDelays), *slept, err)
	}

	ft.fails.Store(10)
	*slept = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.call(ctx, http.MethodGet, "/x", cfRequest{}, nil); err == nil || len(*slept) != 0 {
		t.Fatalf("请求被取消时不应重试: slept=%v err=%v", *slept, err)
	}
}
