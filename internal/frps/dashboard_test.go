package frps_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/frps"
)

func TestDashboardHandlesBothResponseShapes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/serverinfo", func(w http.ResponseWriter, r *http.Request) {
		// 形态 1：业务 JSON 直接作为响应体。
		_, _ = w.Write([]byte(`{"version":"0.61.0","totalTrafficIn":12,"curConns":3}`))
	})
	mux.HandleFunc("/api/proxy/tcp", func(w http.ResponseWriter, r *http.Request) {
		// 形态 2：{code,msg}，msg 为二次编码的字符串。
		_, _ = w.Write([]byte(`{"code":200,"msg":"{\"proxies\":[{\"name\":\"u.t-1000\",\"status\":\"online\",\"todayTrafficIn\":5}]}"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	addr := srv.Listener.Addr().String()
	host, port := splitHostPort(t, addr)
	d := frps.NewDashboard(host, port, "", "")

	info, err := d.ServerInfo(context.Background())
	if err != nil {
		t.Fatalf("serverinfo 解析失败: %v", err)
	}
	if info.Version != "0.61.0" || info.TotalTrafficIn != 12 || info.CurConns != 3 {
		t.Fatalf("serverinfo 内容错误: %+v", info)
	}

	list, err := d.Proxies(context.Background(), "tcp")
	if err != nil {
		t.Fatalf("proxy 列表解析失败: %v", err)
	}
	if len(list) != 1 || list[0].Name != "u.t-1000" || list[0].TodayTrafficIn != 5 {
		t.Fatalf("proxy 列表内容错误: %+v", list)
	}
}

func splitHostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}
