//go:build !linux

package metrics

// nicSpeedMbps 在非 Linux 平台不做探测（节点端只部署在 Linux）。
func nicSpeedMbps(string) int { return 0 }
