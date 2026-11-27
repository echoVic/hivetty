// Package client 是 hivetty headless daemon（hivettyd）的 REST 客户端。
// GUI（MyGo）与外部客户端通过它驱动同一套工作区与 Diff 评审语义。
package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Agent 是 daemon 注册的 agent 适配器（真实 CLI coding agent 的配置视图）。
type Agent struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Bin         string   `json:"bin"`
	Args        []string `json:"args"`
	Desc        string   `json:"desc"`
	InstallCmd  string   `json:"install_cmd,omitempty"`
	DocsURL     string   `json:"docs_url,omitempty"`
	Available   bool     `json:"available"`
}

// DiffFile 是一个改动的文件及其完整 diff 内容（供 GUI 逐文件预览）。
type DiffFile struct {
	Path    string `json:"path"`
	Add     int    `json:"add"`
	Del     int    `json:"del"`
	Content string `json:"content"`
}

// Diff 是工作区 diff 采集结果。
type Diff struct {
	TaskID     string     `json:"taskId"`
	Branch     string     `json:"branch"`
	BaseBranch string     `json:"baseBranch,omitempty"`
	Files      []DiffFile `json:"files"`
	Add        int        `json:"add"`
	Del        int        `json:"del"`
	Text       string     `json:"text"`
	Err        string     `json:"err"`
}

// Client 是 daemon 的 HTTP 客户端，所有方法线程安全。
type Client struct {
	Base string
	HTTP *http.Client
}

// New 创建客户端，base 形如 "127.0.0.1:18080"（自动补 http://）。
func New(base string) *Client {
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return &Client{
		Base: strings.TrimSuffix(base, "/"),
		HTTP: &http.Client{Timeout: 10 * time.Second},
	}
}

// Health 检查 daemon 是否存活，返回健康信息。
func (c *Client) Health() (map[string]any, error) {
	var v map[string]any
	err := c.getJSON("/healthz", &v)
	return v, err
}

// ---------- 内部工具 ----------

func (c *Client) getJSON(path string, v any) error {
	resp, err := c.HTTP.Get(c.Base + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (c *Client) postJSON(path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	resp, err := c.HTTP.Post(c.Base+path, "application/json", rd)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
