// Package config 负责节点端配置的加载、默认值与校验。
//
// 配置优先级：命令行参数 > 环境变量 > 配置文件 > 内置默认值。
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration 让 TOML 里可以写 "25s"、"1m30s" 这种人类可读的时长。
type Duration time.Duration

// UnmarshalText 实现 encoding.TextUnmarshaler。
func (d *Duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(strings.TrimSpace(string(text)))
	if err != nil {
		return fmt.Errorf("解析时长 %q 失败: %w", string(text), err)
	}
	*d = Duration(v)
	return nil
}

// MarshalText 实现 encoding.TextMarshaler。
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// Std 返回标准库时长。
func (d Duration) Std() time.Duration { return time.Duration(d) }

// Range 是一个闭区间端口段。
type Range struct {
	Start int
	End   int
}

// Contains 判断端口是否落在段内。
func (r Range) Contains(p int) bool { return p >= r.Start && p <= r.End }

// String 返回 "start-end" 形式，单端口返回 "start"。
func (r Range) String() string {
	if r.Start == r.End {
		return strconv.Itoa(r.Start)
	}
	return fmt.Sprintf("%d-%d", r.Start, r.End)
}

// Config 是节点端的完整配置。
type Config struct {
	NodeID   string `toml:"node_id"`
	Name     string `toml:"name"`
	DataDir  string `toml:"data_dir"`
	LogLevel string `toml:"log_level"`

	Master MasterConfig `toml:"master"`
	FRP    FRPConfig    `toml:"frp"`
	Plugin PluginConfig `toml:"plugin"`
	Admin  AdminConfig  `toml:"admin"`
	Ports  PortsConfig  `toml:"ports"`
	Limits LimitsConfig `toml:"limits"`
}

// MasterConfig 是后端（控制面）的连接配置。
type MasterConfig struct {
	URL                string   `toml:"url"`
	Secret             string   `toml:"secret"`
	PublicKey          string   `toml:"public_key"`
	PollTimeout        Duration `toml:"poll_timeout"`
	Heartbeat          Duration `toml:"heartbeat"`
	RequestTimeout     Duration `toml:"request_timeout"`
	InsecureSkipVerify bool     `toml:"insecure_skip_verify"`
}

// FRPConfig 是 frps 子进程相关配置。
type FRPConfig struct {
	Version           string `toml:"-"`
	Bin               string `toml:"bin"`
	ConfigPath        string `toml:"config_path"`
	BindAddr          string `toml:"bind_addr"`
	ControlPort       int    `toml:"control_port"`
	DashboardAddr     string `toml:"dashboard_addr"`
	DashboardPort     int    `toml:"dashboard_port"`
	DashboardUser     string `toml:"dashboard_user"`
	DashboardPassword string `toml:"dashboard_password"`
	MaxPoolCount      int    `toml:"max_pool_count"`
	// TCPMux 开启多路复用以减少连接数，但会让 frpc 停止发送应用层心跳，
	// 从而无法通过插件 Ping 主动踢掉已停用/过期的隧道。默认关闭以优先保证可控性。
	TCPMux   bool   `toml:"tcp_mux"`
	LogLevel string `toml:"log_level"`
}

// PluginConfig 是 frps server plugin 的监听地址。
type PluginConfig struct {
	Addr string `toml:"addr"`
}

// AdminConfig 是本地运维接口的监听地址（只绑回环）。
type AdminConfig struct {
	Addr string `toml:"addr"`
}

// PortsConfig 描述可分配的端口池。
type PortsConfig struct {
	Ranges       []string `toml:"ranges"`
	MaxPerTunnel int      `toml:"max_per_tunnel"`
}

// LimitsConfig 控制多端口隧道的限速计算方式。
//
// tunnel：限速作用于整条隧道（所有端口之和）。需要配套的 frps 补丁
// （third_party/frp/patches），frps 会按 user 共享同一个限速器。
// split ：每个端口分到 限额/端口数，总量不超限，但单端口用不满（降级手段）。
// full  ：每个端口都拿全额；配原版 frps 时 N 个端口会超卖 N 倍。
type LimitsConfig struct {
	Mode string `toml:"mode"`
}

const (
	// LimitModeSplit 均分限速。
	LimitModeSplit = "split"
	// LimitModeFull 每 proxy 全额（原版 frps 下会超卖）。
	LimitModeFull = "full"
	// LimitModeTunnel 隧道级聚合限速（默认，需要 patched frps）。
	LimitModeTunnel = "tunnel"
)

var nodeIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// Default 返回内置默认配置（路径按 Linux 部署约定）。
func Default() *Config {
	return &Config{
		NodeID:   "node001",
		Name:     "默认节点",
		DataDir:  "/var/lib/22frp",
		LogLevel: "info",
		Master: MasterConfig{
			PollTimeout:    Duration(25 * time.Second),
			Heartbeat:      Duration(20 * time.Second),
			RequestTimeout: Duration(15 * time.Second),
		},
		FRP: FRPConfig{
			Bin:           "/opt/22frp/bin/frps",
			ConfigPath:    "/var/lib/22frp/frps.toml",
			BindAddr:      "0.0.0.0",
			ControlPort:   7000,
			DashboardAddr: "127.0.0.1",
			DashboardPort: 7400,
			DashboardUser: "node",
			MaxPoolCount:  20,
			TCPMux:        false,
			LogLevel:      "info",
		},
		Plugin: PluginConfig{Addr: "127.0.0.1:7500"},
		Admin:  AdminConfig{Addr: "127.0.0.1:7600"},
		Ports:  PortsConfig{Ranges: []string{"55000-55999"}, MaxPerTunnel: 8},
		// 默认 split：不依赖任何 frp 补丁，聚合流量不会超过隧道配额。
		// 若要「单端口也能跑满隧道带宽」，切到 tunnel 并使用打补丁的 frps。
		Limits: LimitsConfig{Mode: LimitModeSplit},
	}
}

// Load 读取 TOML 配置并与默认值合并。
func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
		}
		if err := toml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
		}
	}
	applyEnv(cfg)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config) {
	set := func(dst *string, key string) {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			*dst = v
		}
	}
	set(&cfg.NodeID, "22FRP_NODE_ID")
	set(&cfg.Name, "22FRP_NODE_NAME")
	set(&cfg.DataDir, "22FRP_DATA_DIR")
	set(&cfg.LogLevel, "22FRP_LOG_LEVEL")
	set(&cfg.Master.URL, "22FRP_MASTER_URL")
	set(&cfg.Master.Secret, "22FRP_MASTER_SECRET")
	set(&cfg.Master.PublicKey, "22FRP_MASTER_PUBLIC_KEY")
	set(&cfg.FRP.Bin, "22FRP_FRP_BIN")
	set(&cfg.FRP.ConfigPath, "22FRP_FRP_CONFIG")
	if value := strings.TrimSpace(os.Getenv("22FRP_PORT_RANGES")); value != "" {
		cfg.Ports.Ranges = strings.Split(value, ",")
	}
}

// Validate 校验配置，返回所有不合法项。
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !nodeIDRe.MatchString(c.NodeID) {
		add("node_id %q 不合法：只允许字母数字与 _ . -，长度 1..64", c.NodeID)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		add("data_dir 不能为空")
	}
	switch strings.ToLower(c.LogLevel) {
	case "debug", "info", "warn", "error":
	default:
		add("log_level 必须是 debug/info/warn/error 之一，当前 %q", c.LogLevel)
	}

	// 离线模式允许 master.url 为空（此时只跑 frps + 插件，不拉期望状态）。
	if c.Master.URL != "" {
		if u, err := url.Parse(c.Master.URL); err != nil {
			add("master.url 解析失败: %v", err)
		} else if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && c.Master.InsecureSkipVerify)) {
			add("master.url 必须是 https（如需明文调试请显式设置 insecure_skip_verify = true）")
		}
		if len(c.Master.Secret) < 16 {
			add("master.secret 至少 16 字符（安装脚本会生成随机值）")
		}
		if c.Master.PublicKey == "" {
			add("master.public_key 不能为空：节点必须校验下发配置的签名")
		}
	}
	if c.Master.PublicKey != "" {
		raw, err := base64.StdEncoding.DecodeString(c.Master.PublicKey)
		if err != nil || len(raw) != 32 {
			add("master.public_key 必须是 32 字节 Ed25519 公钥的 base64")
		}
	}
	if c.Master.RequestTimeout.Std() <= 0 || c.Master.PollTimeout.Std() <= 0 || c.Master.Heartbeat.Std() <= 0 {
		add("master.poll_timeout 与 master.heartbeat 必须为正时长")
	}

	if c.FRP.ControlPort < 1 || c.FRP.ControlPort > 65535 {
		add("frp.control_port 必须在 1..65535")
	}
	if c.FRP.DashboardPort < 1 || c.FRP.DashboardPort > 65535 {
		add("frp.dashboard_port 必须在 1..65535")
	}
	seen := map[int]bool{}
	for _, port := range []int{c.FRP.ControlPort, c.FRP.DashboardPort, portOf(c.Plugin.Addr), portOf(c.Admin.Addr)} {
		if port == 0 || seen[port] {
			add("本地监听端口无效或重复: %d", port)
		}
		seen[port] = true
	}
	if c.FRP.MaxPoolCount < 1 {
		add("frp.max_pool_count 必须 >= 1")
	}

	if _, _, err := c.PortRanges(); err != nil {
		add("%v", err)
	} else {
		// 端口池会被 frps 以 0.0.0.0 绑定，不能与任何本地监听端口重叠。
		for _, r := range mustRanges(c) {
			for _, p := range []struct {
				name string
				port int
			}{
				{"frp 控制端口", c.FRP.ControlPort},
				{"frp 面板端口", c.FRP.DashboardPort},
				{"插件端口", portOf(c.Plugin.Addr)},
				{"管理端口", portOf(c.Admin.Addr)},
			} {
				if p.port > 0 && r.Contains(p.port) {
					add("端口池 %s 与 %s %d 重叠", r, p.name, p.port)
				}
			}
		}
	}
	if c.Ports.MaxPerTunnel < 1 || c.Ports.MaxPerTunnel > 64 {
		add("ports.max_per_tunnel 必须在 1..64")
	}
	switch c.Limits.Mode {
	case LimitModeTunnel, LimitModeSplit, LimitModeFull:
	default:
		add("limits.mode 必须是 tunnel/split/full，当前 %q", c.Limits.Mode)
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

func mustRanges(c *Config) []Range {
	rs, _, err := c.PortRanges()
	if err != nil {
		return nil
	}
	return rs
}

// portOf 从 "host:port" 里取出端口，解析失败返回 0。
func portOf(addr string) int {
	i := strings.LastIndex(addr, ":")
	if i < 0 || i == len(addr)-1 {
		return 0
	}
	p, err := strconv.Atoi(addr[i+1:])
	if err != nil || p < 1 || p > 65535 {
		return 0
	}
	return p
}

// PortRanges 解析并合并端口段，返回排序后的区间与总端口数。
func (c *Config) PortRanges() ([]Range, int, error) {
	var out []Range
	for _, raw := range c.Ports.Ranges {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		parts := strings.SplitN(raw, "-", 2)
		start, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			return nil, 0, fmt.Errorf("端口段 %q 起始端口不是数字", raw)
		}
		end := start
		if len(parts) == 2 {
			end, err = strconv.Atoi(strings.TrimSpace(parts[1]))
			if err != nil {
				return nil, 0, fmt.Errorf("端口段 %q 结束端口不是数字", raw)
			}
		}
		if start < 1 || end > 65535 || start > end {
			return nil, 0, fmt.Errorf("端口段 %q 不合法：需满足 1 <= start <= end <= 65535", raw)
		}
		out = append(out, Range{Start: start, End: end})
	}
	if len(out) == 0 {
		return nil, 0, errors.New("ports.ranges 不能为空")
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	total := 0
	for i, r := range out {
		if i > 0 && r.Start <= out[i-1].End {
			return nil, 0, fmt.Errorf("端口段 %s 与 %s 重叠", out[i-1], r)
		}
		total += r.End - r.Start + 1
	}
	return out, total, nil
}

// SampleTOML 返回一份可直接写入 /etc/22frp/config.toml 的模板（密钥留空待填）。
func SampleTOML() string {
	return `# 22Frp 节点端配置
node_id      = "node001"
name         = "默认节点"
data_dir     = "/var/lib/22frp"
log_level    = "info"

[master]
url              = "https://hub.example.com"
secret           = ""            # 安装时写入的一次性节点密钥
public_key       = ""            # 后端 Ed25519 公钥（base64，32 字节）
poll_timeout     = "25s"
heartbeat        = "20s"
request_timeout  = "15s"

[frp]
bin                = "/opt/22frp/bin/frps"
config_path        = "/var/lib/22frp/frps.toml"
bind_addr          = "0.0.0.0"
control_port       = 7000
dashboard_addr     = "127.0.0.1"
dashboard_port     = 7400
dashboard_user     = "node"
dashboard_password = ""          # 安装时随机生成
max_pool_count     = 20
tcp_mux            = false
log_level          = "info"

[plugin]
addr = "127.0.0.1:7500"

[admin]
addr = "127.0.0.1:7600"

[ports]
ranges         = ["55000-55999"]
max_per_tunnel = 8

[limits]
# split=按端口均分（默认，聚合不超限）；tunnel=隧道级聚合（需打补丁的 frps）；full=每端口全额
mode = "split"
`
}
