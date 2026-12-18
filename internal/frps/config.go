// Package frps 负责生成 frps 配置、校验并守护 frps 子进程、访问其本地观测接口。
package frps

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/RandomEnch/22frp-node/internal/config"
)

// RenderConfig 生成 frps 的 TOML 配置。
//
// 关键取舍：
//   - 不设置 auth.token：frp 的 token 是全局共享密钥，发给用户等于发给所有人；
//     租户鉴权完全交给 server plugin（见 internal/plugin）。
//   - 不开启 vhostHTTPPort / vhostHTTPSPort：80/443 不由节点承担。
//   - 只接受 TLS：保证 plugin 拿到的 metas（含隧道令牌）不明文传输。
func RenderConfig(cfg *config.Config, pool []config.Range) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# 由 22frp-node 生成，请勿手工修改；改动会在下次启动时被覆盖。\n")
	fmt.Fprintf(&b, "bindAddr = %s\n", quote(cfg.FRP.BindAddr))
	fmt.Fprintf(&b, "bindPort = %d\n", cfg.FRP.ControlPort)
	b.WriteString("detailedErrorsToClient = false\n")
	b.WriteString("maxPortsPerClient = 0\n")
	b.WriteString("enablePrometheus = true\n\n")

	// 注意：TOML 中表头之后的所有键都属于该表，因此顶层键必须写在第一个表头之前。
	b.WriteString("# 端口池仅作兜底，真实配额由 server plugin 按隧道校验\n")
	b.WriteString("allowPorts = [\n")
	for _, r := range pool {
		if r.Start == r.End {
			fmt.Fprintf(&b, "  { single = %d },\n", r.Start)
		} else {
			fmt.Fprintf(&b, "  { start = %d, end = %d },\n", r.Start, r.End)
		}
	}
	b.WriteString("]\n\n")

	b.WriteString("[transport]\n")
	b.WriteString("tls.force = true\n")
	// tcpMux 会关闭应用层心跳，导致插件 Ping 不再被调用（无法主动踢掉过期隧道）。
	fmt.Fprintf(&b, "tcpMux = %t\n", cfg.FRP.TCPMux)
	fmt.Fprintf(&b, "maxPoolCount = %d\n\n", cfg.FRP.MaxPoolCount)

	b.WriteString("[webServer]\n")
	fmt.Fprintf(&b, "addr = %s\n", quote(cfg.FRP.DashboardAddr))
	fmt.Fprintf(&b, "port = %d\n", cfg.FRP.DashboardPort)
	fmt.Fprintf(&b, "user = %s\n", quote(cfg.FRP.DashboardUser))
	fmt.Fprintf(&b, "password = %s\n\n", quote(cfg.FRP.DashboardPassword))

	b.WriteString("[[httpPlugins]]\n")
	b.WriteString("name = \"node-auth\"\n")
	fmt.Fprintf(&b, "addr = %s\n", quote(cfg.Plugin.Addr))
	b.WriteString("path = \"/handler\"\n")
	b.WriteString("ops = [\"Login\", \"NewProxy\", \"CloseProxy\", \"Ping\"]\n\n")

	b.WriteString("[log]\n")
	b.WriteString("to = \"console\"\n")
	fmt.Fprintf(&b, "level = %s\n", quote(cfg.FRP.LogLevel))
	b.WriteString("maxDays = 3\n")
	b.WriteString("disablePrintColor = true\n")

	return b.String()
}

// WriteConfig 以 0600 权限写入配置文件。
func WriteConfig(path string, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return fmt.Errorf("写入临时配置失败: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("替换配置文件失败: %w", err)
	}
	return nil
}

func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}
