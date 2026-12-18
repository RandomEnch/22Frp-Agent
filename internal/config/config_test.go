package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/config"
)

func TestPortRanges(t *testing.T) {
	cfg := config.Default()
	cfg.Ports.Ranges = []string{"55000-55009", "56000", "57000-57002"}

	ranges, total, err := cfg.PortRanges()
	if err != nil {
		t.Fatal(err)
	}
	if total != 14 {
		t.Fatalf("总端口数期望 14，实际 %d", total)
	}
	if len(ranges) != 3 || ranges[1].Start != 56000 || ranges[1].End != 56000 {
		t.Fatalf("区间解析错误: %+v", ranges)
	}

	cfg.Ports.Ranges = []string{"55000-55100", "55050-55200"}
	if _, _, err := cfg.PortRanges(); err == nil {
		t.Fatal("重叠区间应报错")
	}

	cfg.Ports.Ranges = []string{"0-10"}
	if _, _, err := cfg.PortRanges(); err == nil {
		t.Fatal("非法端口应报错")
	}
}

func TestValidate(t *testing.T) {
	cfg := config.Default()
	cfg.Master.URL = "https://hub.example.com"
	cfg.Master.Secret = "0123456789abcdef"
	cfg.Master.PublicKey = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("缺少公钥应报错")
	}

	cfg.Master.PublicKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" // 32 字节
	if err := cfg.Validate(); err != nil {
		t.Fatalf("合法配置不应报错: %v", err)
	}

	// 离线模式：不配 master 也能通过。
	off := config.Default()
	if err := off.Validate(); err != nil {
		t.Fatalf("离线模式应合法: %v", err)
	}

	// 端口池与控制端口重叠应报错。
	bad := config.Default()
	bad.Ports.Ranges = []string{"7000-7100"}
	bad.Master.InsecureSkipVerify = true
	if err := bad.Validate(); err == nil {
		t.Fatal("端口池与控制端口重叠应报错")
	}
}

func TestLoadFromFileAndEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := config.SampleTOML()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("22FRP_MASTER_SECRET", "0123456789abcdef")
	t.Setenv("22FRP_MASTER_PUBLIC_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("示例配置应能加载: %v", err)
	}
	if cfg.NodeID != "node001" || cfg.Ports.MaxPerTunnel != 8 {
		t.Fatalf("配置未正确解析: %+v", cfg)
	}

	t.Setenv("22FRP_NODE_ID", "us2")
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NodeID != "us2" {
		t.Fatalf("环境变量未覆盖 node_id: %s", cfg.NodeID)
	}
}

func TestRejectsMissingSignatureAndConflictingPorts(t *testing.T) {
	c := config.Default()
	c.Master.URL = "http://localhost"
	c.Master.InsecureSkipVerify = true
	c.Master.Secret = "0123456789abcdef"
	if c.Validate() == nil {
		t.Error("debug transport disabled signature check")
	}
	c = config.Default()
	c.FRP.ControlPort = 7500
	if c.Validate() == nil {
		t.Error("control port conflicts with plugin")
	}
}
