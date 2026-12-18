// Package enroll 实现节点安装期的一次性入网。
//
//	POST /v1/node/enroll  Bearer <安装令牌>  为已登记节点签发节点密钥
//	GET  /.well-known/plan-key              获取后端 Plan 签名公钥（公开）
//
// 两个请求只在 `22frp-node init` 生成配置时调用；节点运行时不再访问，
// 因此这里不依赖 store/日志等运行时设施，保持可单独测试。
package enroll

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	pathEnroll    = "/v1/node/enroll"
	pathWellKnown = "/.well-known/plan-key"

	defaultTimeout = 20 * time.Second
	maxBodyBytes   = 1 << 20
)

// Client 是入网客户端。
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

// New 创建客户端；hc 为 nil 时使用默认超时。
func New(baseURL string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: defaultTimeout}
	}
	client := *hc
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), HTTP: &client}
}

// Enroll 用安装令牌为已登记节点签发密钥，返回明文节点密钥（仅此一次）。
func (c *Client) Enroll(ctx context.Context, nodeID, token string) (string, error) {
	if c.BaseURL == "" {
		return "", fmt.Errorf("master.url 为空，无法入网")
	}
	if strings.TrimSpace(token) == "" {
		return "", fmt.Errorf("安装令牌为空")
	}
	body, err := json.Marshal(map[string]string{"node_id": nodeID})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+pathEnroll, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Node-ID", nodeID)

	raw, err := c.do(req)
	if err != nil {
		return "", err
	}
	var out struct {
		NodeSecret string `json:"node_secret"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("解析入网响应失败: %w", err)
	}
	if out.NodeSecret == "" {
		return "", fmt.Errorf("入网响应缺少 node_secret")
	}
	return out.NodeSecret, nil
}

// PublicKey 获取后端 Plan 签名公钥（base64 编码的 32 字节 Ed25519 公钥）。
func (c *Client) PublicKey(ctx context.Context) (string, error) {
	if c.BaseURL == "" {
		return "", fmt.Errorf("master.url 为空，无法获取公钥")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+pathWellKnown, nil)
	if err != nil {
		return "", err
	}
	raw, err := c.do(req)
	if err != nil {
		return "", err
	}
	var out struct {
		PublicKey string `json:"public_key"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("解析公钥响应失败: %w", err)
	}
	if out.PublicKey == "" {
		return "", fmt.Errorf("后端未返回 public_key")
	}
	decoded, err := base64.StdEncoding.DecodeString(out.PublicKey)
	if err != nil || len(decoded) != ed25519.PublicKeySize {
		return "", fmt.Errorf("后端返回的公钥不是 32 字节 Ed25519 公钥")
	}
	return out.PublicKey, nil
}

// do 发请求并返回 2xx 响应体；错误响应优先取后端的 message/detail。
func (c *Client) do(req *http.Request) ([]byte, error) {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := http.StatusText(resp.StatusCode)
		var e struct {
			Message string `json:"message"`
			Detail  string `json:"detail"`
		}
		if json.Unmarshal(raw, &e) == nil {
			switch {
			case e.Message != "" && e.Detail != "":
				msg = e.Message + "：" + e.Detail
			case e.Message != "":
				msg = e.Message
			case e.Detail != "":
				msg = e.Detail
			}
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	return raw, nil
}
