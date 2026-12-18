package frps

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Dashboard 是 frps 本地观测接口的客户端（只应访问 127.0.0.1）。
type Dashboard struct {
	base string
	user string
	pass string
	hc   *http.Client
}

// NewDashboard 创建客户端。
func NewDashboard(addr string, port int, user, pass string) *Dashboard {
	return &Dashboard{
		base: fmt.Sprintf("http://%s", joinHostPort(addr, port)),
		user: user,
		pass: pass,
		hc:   &http.Client{Timeout: 5 * time.Second},
	}
}

func joinHostPort(host string, port int) string {
	h := host
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		h = "[" + host + "]"
	}
	return h + ":" + strconv.Itoa(port)
}

// ServerInfo 对应 /api/serverinfo。
type ServerInfo struct {
	Version         string           `json:"version"`
	TotalTrafficIn  int64            `json:"totalTrafficIn"`
	TotalTrafficOut int64            `json:"totalTrafficOut"`
	CurConns        int64            `json:"curConns"`
	ClientCounts    int64            `json:"clientCounts"`
	ProxyTypeCount  map[string]int64 `json:"proxyTypeCount"`
}

// ProxyStat 对应 /api/proxy/{type} 里的单个代理。
type ProxyStat struct {
	Name            string          `json:"name"`
	Conf            json.RawMessage `json:"conf"`
	ClientVersion   string          `json:"clientVersion"`
	Generation      uint64          `json:"generation"` // 0 表示旧 frps 未提供代号。
	PayloadIn       *int64          `json:"payloadIn"`
	PayloadOut      *int64          `json:"payloadOut"`
	TodayTrafficIn  int64           `json:"todayTrafficIn"`
	TodayTrafficOut int64           `json:"todayTrafficOut"`
	CurConns        int64           `json:"curConns"`
	Status          string          `json:"status"`
}

// ServerInfo 拉取服务端汇总。
func (d *Dashboard) ServerInfo(ctx context.Context) (ServerInfo, error) {
	var out ServerInfo
	return out, d.getJSON(ctx, "/api/serverinfo", &out)
}

// Proxies 拉取某类型下的全部代理。
func (d *Dashboard) Proxies(ctx context.Context, proxyType string) ([]ProxyStat, error) {
	var out struct {
		Proxies []ProxyStat `json:"proxies"`
	}
	if err := d.getJSON(ctx, "/api/proxy/"+url.PathEscape(proxyType), &out); err != nil {
		return nil, err
	}
	return out.Proxies, nil
}

// getJSON 处理 frps 的 {code,msg} 包封（msg 可能是二次编码的 JSON 字符串）。
func (d *Dashboard) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+path, nil)
	if err != nil {
		return err
	}
	if d.user != "" {
		req.SetBasicAuth(d.user, d.pass)
	}
	resp, err := d.hc.Do(req)
	if err != nil {
		return fmt.Errorf("请求 frps 接口 %s 失败: %w", path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("frps 接口 %s 返回 %d: %s", path, resp.StatusCode, truncate(string(body), 200))
	}

	var env struct {
		Code *int            `json:"code"`
		Msg  json.RawMessage `json:"msg"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("解析 frps 响应失败: %w", err)
	}

	// frps 的接口有两种返回形态：
	//   1) 直接把业务 JSON 作为响应体（/api/serverinfo、/api/proxy/{type}）；
	//   2) {code, msg} 包封，且 msg 可能是二次编码的 JSON 字符串。
	payload := body
	if env.Code != nil {
		if *env.Code != 200 {
			return fmt.Errorf("frps 接口 %s 业务码 %d", path, *env.Code)
		}
		payload = env.Msg
		if len(payload) > 0 && payload[0] == '"' {
			var s string
			if err := json.Unmarshal(payload, &s); err != nil {
				return err
			}
			payload = []byte(s)
		}
	}
	if len(payload) == 0 {
		return nil
	}
	return json.Unmarshal(payload, out)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
