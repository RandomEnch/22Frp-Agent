// 22frp-node 是 22Frp 的节点端：单二进制，内置 frps 守护、租户鉴权插件、
// 端口分配、流量计量与后端同步。
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/RandomEnch/22frp-node/internal/app"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/enroll"
	"github.com/RandomEnch/22frp-node/internal/frps"
	"github.com/RandomEnch/22frp-node/internal/store"
	"github.com/RandomEnch/22frp-node/internal/version"
)

// linuxDefaultConfigPath 是 Linux 部署约定下的默认配置路径。
const linuxDefaultConfigPath = "/etc/22frp/config.toml"

// defaultConfigPath 返回当前平台的默认配置路径。
//
// Linux 沿用部署约定 /etc/22frp/config.toml；Windows 没有 /etc，改为
// 可执行文件同目录的 config.toml，便于解压即用、单目录自包含。
func defaultConfigPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(exeDir(), "config.toml")
	}
	return linuxDefaultConfigPath
}

// exeDir 返回可执行文件所在目录（解析符号链接）；取不到时退回当前工作目录。
func exeDir() string {
	p, err := os.Executable()
	if err != nil {
		return "."
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return filepath.Dir(p)
}

// platformBaseDir 是生成默认配置时的基准目录：
// Windows 为 exe 同目录（所有路径单目录自包含），其他平台为空（沿用内置 Linux 路径）。
func platformBaseDir() string {
	if runtime.GOOS == "windows" {
		return exeDir()
	}
	return ""
}

// newDefaultConfig 返回平台相关的默认配置；baseDir 非空时把数据目录与
// frps 相关路径全部指向该目录。
func newDefaultConfig(baseDir string) (*config.Config, error) {
	id, err := randomHex(4)
	if err != nil {
		return nil, fmt.Errorf("生成节点 ID 失败: %w", err)
	}
	password, err := randomHex(16)
	if err != nil {
		return nil, fmt.Errorf("生成面板密码失败: %w", err)
	}
	cfg := config.Default()
	cfg.NodeID = "node-" + id
	cfg.Name = "自动生成节点"
	cfg.FRP.DashboardPassword = password
	if baseDir != "" {
		cfg.DataDir = filepath.Join(baseDir, "data")
		cfg.FRP.Bin = filepath.Join(baseDir, "frps.exe")
		cfg.FRP.ConfigPath = filepath.Join(baseDir, "frps.toml")
	}
	return cfg, nil
}

func main() {
	os.Exit(dispatch(os.Args[1:]))
}

func dispatch(args []string) int {
	if len(args) == 0 {
		return cmdRun(nil)
	}
	switch args[0] {
	case "run":
		return cmdRun(args[1:])
	case "doctor":
		return cmdDoctor(args[1:])
	case "status":
		return cmdStatus(args[1:])
	case "drain":
		return cmdDrain(args[1:], true)
	case "undrain":
		return cmdDrain(args[1:], false)
	case "init":
		return cmdInit(args[1:])
	case "version", "-v", "--version":
		printVersion()
		return 0
	case "help", "-h", "--help":
		usage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "未知命令: %s\n\n", args[0])
		usage()
		return 2
	}
}

func usage() {
	fmt.Print(`22frp-node — 22Frp 节点端

用法:
  22frp-node run      [--config PATH] [--log-level LEVEL]   启动节点
  22frp-node doctor   [--config PATH]                       环境自检
  22frp-node status   [--config PATH]                       查看本地状态（JSON）
  22frp-node drain    [--config PATH]                       排空：不再接新隧道
  22frp-node undrain  [--config PATH]                       取消排空
  22frp-node init     --node-id ID --master URL [--enroll-token-file PATH | --secret-file PATH]  生成配置文件
  22frp-node version                                        版本信息

默认配置路径: Linux /etc/22frp/config.toml；Windows 为 exe 同目录 config.toml。
未显式指定 --config 且文件不存在时，会自动生成一份默认配置（离线模式）；
显式指定的 --config 不存在则直接报错。
`)
}

func printVersion() {
	fmt.Printf("22frp-node %s (commit %s, built %s)\n", version.Version, version.Commit, version.BuildTime)
	fmt.Printf("frp        %s\n", version.FRP)
}

func newLogger(level string) *slog.Logger {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: lv}))
}

func loadConfig(path string) (*config.Config, *slog.Logger, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return nil, nil, err
	}
	return cfg, newLogger(cfg.LogLevel), nil
}

// resolveConfigPath 解析配置文件路径。
//
//   - 显式指定 --config：路径不存在直接报错，避免笔误被静默掩盖；
//   - 未指定：使用平台默认路径，不存在则生成一份默认配置（离线模式）。
//
// 返回 created 表示本次是否新建了配置文件。
func resolveConfigPath(flagVal string) (path string, created bool, err error) {
	explicit := strings.TrimSpace(flagVal) != ""
	path = flagVal
	if !explicit {
		path = defaultConfigPath()
	}
	if _, statErr := os.Stat(path); statErr == nil {
		return path, false, nil
	} else if !os.IsNotExist(statErr) {
		return "", false, fmt.Errorf("检查配置文件 %s 失败: %w", path, statErr)
	}
	if explicit {
		return "", false, fmt.Errorf("配置文件不存在: %s", path)
	}
	if err := writeDefaultConfig(path); err != nil {
		return "", false, err
	}
	return path, true, nil
}

// writeDefaultConfig 在 path 生成一份平台默认配置（父目录不存在则创建）。
func writeDefaultConfig(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}
	cfg, err := newDefaultConfig(platformBaseDir())
	if err != nil {
		return err
	}
	header := "# 22Frp 节点端配置（由 22frp-node 自动生成，可手工编辑；已存在时不会被覆盖）\n"
	if err := writeConfigFile(path, cfg, header); err != nil {
		return fmt.Errorf("生成默认配置失败: %w", err)
	}
	return nil
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "配置文件路径（缺省：Linux /etc/22frp/config.toml，Windows exe 同目录）")
	logLevel := fs.String("log-level", "", "覆盖日志级别")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	path, created, err := resolveConfigPath(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return 1
	}
	if created {
		fmt.Fprintf(os.Stderr, "未找到配置文件，已生成默认配置: %s（离线模式）\n", path)
	}
	cfg, log, err := loadConfig(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return 1
	}
	if *logLevel != "" {
		cfg.LogLevel = *logLevel
		log = newLogger(*logLevel)
	}

	a, err := app.New(cfg, log)
	if err != nil {
		log.Error("初始化失败", "error", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := a.Run(ctx); err != nil {
		log.Error("运行失败", "error", err)
		return 1
	}
	return 0
}

func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "配置文件路径（缺省：Linux /etc/22frp/config.toml，Windows exe 同目录）")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	path, created, err := resolveConfigPath(*cfgPath)
	if err != nil {
		fmt.Printf("❌ 配置: %v\n", err)
		return 1
	}
	if created {
		fmt.Printf("ℹ️  未找到配置文件，已生成默认配置: %s（离线模式）\n", path)
	}
	cfg, _, err := loadConfig(path)
	if err != nil {
		fmt.Printf("❌ 配置: %v\n", err)
		return 1
	}
	fmt.Printf("✅ 配置: %s\n", path)

	ranges, total, err := cfg.PortRanges()
	if err != nil {
		fmt.Printf("❌ 端口池: %v\n", err)
		return 1
	}
	fmt.Printf("✅ 端口池: %d 个端口（%s）\n", total, ranges[0])

	fail := false
	check := func(name string, err error, detail string) {
		if err != nil {
			fmt.Printf("❌ %s: %v\n", name, err)
			fail = true
			return
		}
		fmt.Printf("✅ %s: %s\n", name, detail)
	}

	check("frps 二进制", fileExists(cfg.FRP.Bin), cfg.FRP.Bin)
	if v, err := frps.Version(context.Background(), cfg.FRP.Bin); err == nil {
		check("frps 版本", versionMatch(v), v)
		if cfg.Limits.Mode == config.LimitModeTunnel {
			// 隧道级聚合限速依赖 frps 补丁（按 user 共享限速器），
			// 原版 frps 在 tunnel 模式下会静默退化成「每端口全额」。
			check("frps 限速补丁", patchedFRP(v), "需要 0.61.0-22frp2 或更高")
		}
	} else {
		check("frps 版本", err, "")
	}

	tmpDir, err := os.MkdirTemp("", "22frp-doctor-*")
	if err != nil {
		return 1
	}
	defer os.RemoveAll(tmpDir)
	tmp := filepath.Join(tmpDir, "frps.toml")
	if err := frps.WriteConfig(tmp, frps.RenderConfig(cfg, ranges)); err == nil {
		check("frps 配置校验", frps.Verify(context.Background(), cfg.FRP.Bin, tmp), "")
	} else {
		check("frps 配置写入", err, "")
	}

	dbPath := filepath.Join(cfg.DataDir, "node.db")
	if _, err := os.Stat(dbPath); err == nil {
		st, err := store.Open(dbPath)
		if err == nil {
			_ = st.Close()
		}
		check("节点数据库", err, dbPath)
	} else if _, identityErr := os.Stat(filepath.Join(cfg.DataDir, "node.identity")); identityErr == nil {
		check("节点数据库", err, dbPath)
	} else {
		_, dirErr := os.Stat(cfg.DataDir)
		check("数据目录", dirErr, cfg.DataDir)
	}

	probeErrs := 0
	for _, r := range ranges {
		for p := r.Start; p <= r.End && p < r.Start+5; p++ {
			if err := probe("tcp", p); err != nil {
				probeErrs++
				fmt.Printf("⚠️  端口 %d 已被占用\n", p)
			}
		}
	}
	if probeErrs > 0 {
		fmt.Printf("⚠️  端口池前若干端口被占用（共 %d 个），分配器会自动跳过\n", probeErrs)
	} else {
		fmt.Println("✅ 端口探测: 端口池起始端口可用")
	}

	if cfg.Master.URL != "" {
		fmt.Printf("ℹ️  后端: %s（连通性在 run 时验证）\n", cfg.Master.URL)
	} else {
		fmt.Println("ℹ️  后端: 未配置，处于离线模式")
	}

	if fail {
		return 1
	}
	fmt.Println("全部检查通过")
	return 0
}

func versionMatch(v string) error {
	if v == "0.61.0" || v == "0.61.0-22frp1" || v == "0.61.0-22frp2" {
		return nil
	}
	return fmt.Errorf("期望 v0.61.x，实际 %s", v)
}

// patchedFRP 校验 frps 是否包含 22Frp 的隧道级限速补丁。
func patchedFRP(v string) error {
	if v == "0.61.0-22frp2" {
		return nil
	}
	return fmt.Errorf("%s 是原版 frps；隧道级聚合限速需要打补丁的构建（make frps）", v)
}

func fileExists(p string) error {
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%s 是目录", p)
	}
	return nil
}

func probe(proto string, port int) error {
	addr := fmt.Sprintf("0.0.0.0:%d", port)
	if proto == "udp" {
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			return err
		}
		return pc.Close()
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return ln.Close()
}

func cmdStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	health := fs.Bool("health", false, "检查 frps 和控制面同步状态")
	cfgPath := fs.String("config", "", "配置文件路径（缺省：Linux /etc/22frp/config.toml，Windows exe 同目录）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path, _, err := resolveConfigPath(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return 1
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return 1
	}

	body, err := adminCall(cfg, http.MethodGet, "/status")
	if err != nil {
		fmt.Fprintf(os.Stderr, "连接本地管理接口失败: %v\n", err)
		return 1
	}
	if *health {
		var s struct {
			Node string      `json:"node_id"`
			FRPS frps.Status `json:"frps"`
			Sync struct {
				Connected      bool      `json:"connected"`
				Revision       int64     `json:"revision"`
				LastHeartbeat  time.Time `json:"last_heartbeat"`
				LastPoll       time.Time `json:"last_poll"`
				Error          string    `json:"last_error"`
				HeartbeatError string    `json:"heartbeat_error"`
			} `json:"sync"`
		}
		if json.Unmarshal(body, &s) != nil || s.Node != cfg.NodeID || !s.FRPS.Running || !s.Sync.Connected ||
			s.Sync.Revision <= 0 || s.Sync.Error != "" || s.Sync.HeartbeatError != "" ||
			time.Since(s.Sync.LastHeartbeat) > 3*cfg.Master.Heartbeat.Std() ||
			time.Since(s.Sync.LastPoll) > 2*cfg.Master.PollTimeout.Std()+30*time.Second {
			fmt.Fprintln(os.Stderr, "节点尚未就绪，请查看 status 和日志")
			return 1
		}
		d := frps.NewDashboard(cfg.FRP.DashboardAddr, cfg.FRP.DashboardPort, cfg.FRP.DashboardUser, cfg.FRP.DashboardPassword)
		if _, err := d.ServerInfo(context.Background()); err != nil {
			return 1
		}
		return 0
	}
	var pretty any
	if err := json.Unmarshal(body, &pretty); err != nil {
		fmt.Println(string(body))
		return 0
	}
	out, _ := json.MarshalIndent(pretty, "", "  ")
	fmt.Println(string(out))
	return 0
}

func cmdDrain(args []string, drain bool) int {
	fs := flag.NewFlagSet("drain", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "配置文件路径（缺省：Linux /etc/22frp/config.toml，Windows exe 同目录）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path, _, err := resolveConfigPath(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return 1
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return 1
	}
	apiPath := "/undrain"
	if drain {
		apiPath = "/drain"
	}
	body, err := adminCall(cfg, http.MethodPost, apiPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "操作失败: %v\n", err)
		return 1
	}
	fmt.Println(strings.TrimSpace(string(body)))
	return 0
}

func adminCall(cfg *config.Config, method, path string) ([]byte, error) {
	addr := cfg.Admin.Addr
	if strings.HasPrefix(addr, "0.0.0.0") || strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + strings.TrimPrefix(addr, "0.0.0.0")
	}
	hc := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(method, "http://"+addr+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func cmdInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "输出路径（缺省：Linux /etc/22frp/config.toml，Windows exe 同目录）")
	nodeID := fs.String("node-id", "", "节点 ID")
	name := fs.String("name", "", "节点显示名")
	master := fs.String("master", "", "后端地址")
	secret := fs.String("secret", "", "节点密钥（离线或手动签发时使用；留空且无 --enroll-token 则离线随机生成）")
	secretFile := fs.String("secret-file", "", "节点密钥文件")
	enrollFile := fs.String("enroll-token-file", "", "安装令牌文件")
	frpsBin := fs.String("frps-bin", "", "frps 可执行文件")
	controlPort := fs.Int("control-port", 7000, "frps 控制端口")
	enrollToken := fs.String("enroll-token", "", "安装令牌：向后端换取节点密钥（与 --secret 二选一）")
	pubKey := fs.String("public-key", "", "后端 Ed25519 公钥（base64，留空则自动从后端获取）")
	insecure := fs.Bool("insecure-skip-verify", false, "允许明文 HTTP 并跳过 TLS 校验（仅调试用）")
	dataDir := fs.String("data-dir", "", "数据目录（缺省：Linux /var/lib/22frp，Windows exe 同目录 data）")
	portRange := fs.String("port-range", "55000-55999", "端口池")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *nodeID == "" {
		fmt.Fprintln(os.Stderr, "--node-id 必填")
		return 2
	}

	path := strings.TrimSpace(*cfgPath)
	if path == "" {
		path = defaultConfigPath()
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		fmt.Fprintln(os.Stderr, "配置已存在或无法检查，拒绝重新入网")
		return 1
	}
	for file, dst := range map[*string]*string{secretFile: secret, enrollFile: enrollToken} {
		if *file == "" {
			continue
		}
		b, err := os.ReadFile(*file)
		if err != nil || *dst != "" || strings.TrimSpace(string(b)) == "" {
			fmt.Fprintln(os.Stderr, "凭据文件不可读、为空或重复指定")
			return 2
		}
		*dst = strings.TrimSpace(string(b))
	}
	if *secret != "" && *enrollToken != "" {
		fmt.Fprintln(os.Stderr, "只能使用一种凭据")
		return 2
	}
	base := platformBaseDir()
	cfg, err := newDefaultConfig(base)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cfg.NodeID = *nodeID
	cfg.Name = orDefault(*name, *nodeID)
	dd := strings.TrimSpace(*dataDir)
	if dd == "" {
		if base != "" {
			dd = filepath.Join(base, "data")
		} else {
			dd = "/var/lib/22frp"
		}
	}
	cfg.DataDir = dd
	cfg.FRP.ConfigPath = filepath.Join(dd, "frps.toml")
	cfg.FRP.ControlPort = *controlPort
	if *frpsBin != "" {
		cfg.FRP.Bin = *frpsBin
	}
	cfg.Master.URL = strings.TrimSpace(*master)
	cfg.Master.Secret = strings.TrimSpace(*secret)
	cfg.Master.PublicKey = strings.TrimSpace(*pubKey)
	cfg.Master.InsecureSkipVerify = *insecure
	cfg.Ports.Ranges = []string{*portRange}

	// 先验证地址和端口，避免把安装令牌发送到未获准的明文地址或无效节点。
	preview := *cfg
	if preview.Master.PublicKey == "" {
		preview.Master.PublicKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	}
	if *enrollToken != "" {
		preview.Master.Secret = strings.Repeat("x", 16)
	}
	if err := preview.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	lock, err := os.OpenFile(path+".init", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	lock.Close()
	defer os.Remove(path + ".init")
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return 1
	}
	if err := prepareMasterCredentials(cfg, *enrollToken); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	header := "# 22Frp 节点端配置（由 22frp-node init 生成）\n"
	if err := writeConfigFile(path, cfg, header); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("已生成配置: %s\n", path)
	fmt.Printf("node_id=%s master=%s\n", cfg.NodeID, orDefault(cfg.Master.URL, "offline"))
	return 0
}

// prepareMasterCredentials 在写配置前补齐 master 侧的密钥与签名公钥。
//
//   - 有安装令牌：调后端入网接口换取一次性节点密钥（自动签发）；
//   - 公钥缺省：从后端 /.well-known/plan-key 自动获取；
//   - 离线模式（master.url 为空）：保持本地随机密钥，不访问网络。
func prepareMasterCredentials(cfg *config.Config, enrollToken string) error {
	masterURL := strings.TrimSpace(cfg.Master.URL)
	enrollToken = strings.TrimSpace(enrollToken)
	if enrollToken != "" && masterURL == "" {
		return fmt.Errorf("--enroll-token 需要同时指定 --master")
	}
	if masterURL == "" {
		if cfg.Master.Secret == "" {
			secret, err := randomHex(32)
			if err != nil {
				return fmt.Errorf("生成离线节点密钥失败: %w", err)
			}
			cfg.Master.Secret = secret
		}
		return nil
	}

	ec := enroll.New(masterURL, enrollHTTPClient(cfg.Master.InsecureSkipVerify))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if cfg.Master.PublicKey == "" {
		pub, err := ec.PublicKey(ctx)
		if err != nil {
			return fmt.Errorf("获取后端签名公钥失败: %w（可用 --public-key 手动指定）", err)
		}
		cfg.Master.PublicKey = pub
		fmt.Fprintln(os.Stderr, "已从后端获取计划签名公钥")
	}
	if enrollToken != "" {
		sec, err := ec.Enroll(ctx, cfg.NodeID, enrollToken)
		if err != nil {
			return fmt.Errorf("入网失败: %w", err)
		}
		cfg.Master.Secret = sec
		fmt.Fprintln(os.Stderr, "已通过入网接口签发节点密钥")
	}
	if cfg.Master.Secret == "" {
		return fmt.Errorf("master.url 已配置时必须提供 --secret 或 --enroll-token")
	}
	return nil
}

// enrollHTTPClient 返回入网用的 HTTP 客户端；调试模式下跳过 TLS 校验。
func enrollHTTPClient(insecure bool) *http.Client {
	if !insecure {
		return nil
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			// #nosec G402 -- 仅在显式 --insecure-skip-verify 时启用。
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
}

// writeConfigFile 把配置写成 TOML；密钥字段单独落到 0600 文件权限。
func writeConfigFile(path string, cfg *config.Config, header string) error {
	var b strings.Builder
	b.WriteString(header)
	fmt.Fprintf(&b, "node_id = %q\n", cfg.NodeID)
	fmt.Fprintf(&b, "name = %q\n", cfg.Name)
	fmt.Fprintf(&b, "data_dir = %q\n", cfg.DataDir)
	fmt.Fprintf(&b, "log_level = %q\n\n", cfg.LogLevel)

	b.WriteString("[master]\n")
	fmt.Fprintf(&b, "url = %q\n", cfg.Master.URL)
	fmt.Fprintf(&b, "secret = %q\n", cfg.Master.Secret)
	fmt.Fprintf(&b, "public_key = %q\n", cfg.Master.PublicKey)
	fmt.Fprintf(&b, "insecure_skip_verify = %t\n", cfg.Master.InsecureSkipVerify)
	fmt.Fprintf(&b, "poll_timeout = %q\n", cfg.Master.PollTimeout.Std().String())
	fmt.Fprintf(&b, "heartbeat = %q\n", cfg.Master.Heartbeat.Std().String())
	fmt.Fprintf(&b, "request_timeout = %q\n\n", cfg.Master.RequestTimeout.Std().String())

	b.WriteString("[frp]\n")
	fmt.Fprintf(&b, "bin = %q\n", cfg.FRP.Bin)
	fmt.Fprintf(&b, "config_path = %q\n", cfg.FRP.ConfigPath)
	fmt.Fprintf(&b, "bind_addr = %q\n", cfg.FRP.BindAddr)
	fmt.Fprintf(&b, "control_port = %d\n", cfg.FRP.ControlPort)
	fmt.Fprintf(&b, "dashboard_addr = %q\n", cfg.FRP.DashboardAddr)
	fmt.Fprintf(&b, "dashboard_port = %d\n", cfg.FRP.DashboardPort)
	fmt.Fprintf(&b, "dashboard_user = %q\n", cfg.FRP.DashboardUser)
	fmt.Fprintf(&b, "dashboard_password = %q\n", cfg.FRP.DashboardPassword)
	fmt.Fprintf(&b, "max_pool_count = %d\n", cfg.FRP.MaxPoolCount)
	fmt.Fprintf(&b, "tcp_mux = %t\n", cfg.FRP.TCPMux)
	fmt.Fprintf(&b, "log_level = %q\n\n", cfg.FRP.LogLevel)

	b.WriteString("[plugin]\n")
	fmt.Fprintf(&b, "addr = %q\n\n", cfg.Plugin.Addr)

	b.WriteString("[admin]\n")
	fmt.Fprintf(&b, "addr = %q\n\n", cfg.Admin.Addr)

	b.WriteString("[ports]\n")
	quoted := make([]string, 0, len(cfg.Ports.Ranges))
	for _, r := range cfg.Ports.Ranges {
		quoted = append(quoted, fmt.Sprintf("%q", r))
	}
	fmt.Fprintf(&b, "ranges = [%s]\n", strings.Join(quoted, ", "))
	fmt.Fprintf(&b, "max_per_tunnel = %d\n\n", cfg.Ports.MaxPerTunnel)

	b.WriteString("[limits]\n")
	fmt.Fprintf(&b, "mode = %q\n", cfg.Limits.Mode)

	tmp, err := os.CreateTemp(filepath.Dir(path), ".node-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(b.String())
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}

var randomRead = rand.Read

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := randomRead(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
