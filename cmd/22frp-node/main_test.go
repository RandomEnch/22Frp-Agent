package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/config"
)

func TestDefaultConfigPath(t *testing.T) {
	got := defaultConfigPath()
	if runtime.GOOS == "windows" {
		want := filepath.Join(exeDir(), "config.toml")
		if got != want {
			t.Fatalf("Windows 默认配置路径 = %q，期望 %q", got, want)
		}
		return
	}
	if got != linuxDefaultConfigPath {
		t.Fatalf("Linux 默认配置路径 = %q，期望 %q", got, linuxDefaultConfigPath)
	}
}

func TestNewDefaultConfigLayout(t *testing.T) {
	base := t.TempDir()
	cfg, err := newDefaultConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NodeID == "" || cfg.Name == "" {
		t.Fatalf("node_id/name 不应为空: %+v", cfg)
	}
	if cfg.FRP.DashboardPassword == "" {
		t.Fatal("生成的默认配置应带随机面板密码")
	}
	if cfg.DataDir != filepath.Join(base, "data") {
		t.Fatalf("data_dir = %q", cfg.DataDir)
	}
	if cfg.FRP.Bin != filepath.Join(base, "frps.exe") {
		t.Fatalf("frp.bin = %q", cfg.FRP.Bin)
	}
	if cfg.FRP.ConfigPath != filepath.Join(base, "frps.toml") {
		t.Fatalf("frp.config_path = %q", cfg.FRP.ConfigPath)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("生成的默认配置未通过校验: %v", err)
	}
}

func TestWriteDefaultConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	if err := writeDefaultConfig(path); err != nil {
		t.Fatalf("生成默认配置失败: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("生成的配置无法加载: %v", err)
	}
	if cfg.NodeID == "" || cfg.DataDir == "" {
		t.Fatalf("生成的配置字段缺失: %+v", cfg)
	}
	if cfg.Master.URL != "" {
		t.Fatalf("自动生成的配置应为离线模式，实际 master.url=%q", cfg.Master.URL)
	}
}

func TestResolveConfigPathExplicitMissing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.toml")
	if _, _, err := resolveConfigPath(missing); err == nil {
		t.Fatal("显式指定的配置不存在时应报错")
	}
}

func TestResolveConfigPathExistingNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const marker = "node_id = \"marker\"\n"
	if err := os.WriteFile(path, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	got, created, err := resolveConfigPath(path)
	if err != nil {
		t.Fatalf("解析已存在的显式配置失败: %v", err)
	}
	if created {
		t.Fatal("已存在的配置不应被重新生成")
	}
	if got != path {
		t.Fatalf("返回路径 = %q，期望 %q", got, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != marker {
		t.Fatalf("已存在的配置被覆盖: %q", data)
	}
}

func TestInitPreservesIdentityAndAcceptsPrivateFiles(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	if cmdInit([]string{"--config", cfgPath, "--node-id", "other"}) == 0 {
		t.Error("overwrote identity")
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != "sentinel" {
		t.Error("config changed")
	}
	key := filepath.Join(dir, "secret")
	if err := os.WriteFile(key, []byte("0123456789abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "new.toml")
	if cmdInit([]string{"--config", path, "--master", "https://example.org", "--node-id", "demo", "--secret-file", key,
		"--public-key", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "--control-port", "7100", "--data-dir", dir}) != 0 {
		t.Fatal("init")
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.Master.Secret != "0123456789abcdef" || cfg.FRP.ControlPort != 7100 || cfg.FRP.ConfigPath != filepath.Join(dir, "frps.toml") {
		t.Fatal("wrong generated config", err)
	}
}

func TestInitIgnoresEnrollmentTokenEnvironment(t *testing.T) {
	t.Setenv("NODE_ENROLL_TOKEN", "must-not-be-used")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if got := cmdInit([]string{"--config", path, "--node-id", "offline-env-test", "--data-dir", filepath.Join(dir, "data")}); got != 0 {
		t.Fatalf("offline init with an ambient enrollment token returned %d", got)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("generated config cannot be loaded: %v", err)
	}
	if cfg.Master.Secret == "" || cfg.Master.Secret == "must-not-be-used" {
		t.Fatalf("offline init did not generate an independent local secret: %q", cfg.Master.Secret)
	}
}

func TestInitRejectsRandomReadFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"node-id", 4},
		{"dashboard-password", 16},
		{"offline-secret", 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := randomRead
			t.Cleanup(func() { randomRead = read })
			randomRead = func(b []byte) (int, error) {
				if len(b) == tc.size {
					return 0, errors.New("random source unavailable")
				}
				return read(b)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			if got := cmdInit([]string{"--config", path, "--node-id", "offline", "--data-dir", dir}); got != 1 {
				t.Errorf("init returned %d after random read failure, want 1", got)
			}
			for _, file := range []string{path, path + ".init"} {
				if _, err := os.Lstat(file); !os.IsNotExist(err) {
					t.Errorf("expected %s to be absent, got %v", file, err)
				}
			}
		})
	}
}
