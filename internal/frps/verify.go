package frps

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Verify 调用 `frps verify -c <path>` 校验配置，返回错误时带上 frps 的原始输出。
func Verify(ctx context.Context, bin, cfgPath string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "verify", "-c", cfgPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("frps 配置校验失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Version 返回 frps 二进制自身的版本号。
func Version(ctx context.Context, bin string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, bin, "-v").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("读取 frps 版本失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
