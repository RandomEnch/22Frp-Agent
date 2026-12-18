//go:build linux

package metrics

import (
	"os"
	"strconv"
	"strings"
)

// nicSpeedMbps 读取网卡标称速率（Mbps）；读不到返回 0。
func nicSpeedMbps(iface string) int {
	if iface == "" {
		iface = defaultRouteIface()
	}
	if iface == "" {
		return 0
	}
	b, err := os.ReadFile("/sys/class/net/" + iface + "/speed")
	if err != nil {
		return 0
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

// defaultRouteIface 从 /proc/net/route 找出默认路由网卡。
func defaultRouteIface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()

	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	for _, line := range strings.Split(string(buf[:n]), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[1] == "00000000" {
			return fields[0]
		}
	}
	return ""
}
