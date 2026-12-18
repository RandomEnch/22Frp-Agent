package enroll

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEnrollSendsInstallTokenAndReturnsSecret(t *testing.T) {
	var gotAuth, gotNodeID, gotPath string
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotNodeID = r.Header.Get("X-Node-ID")
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"node":"node1","node_secret":"fresh-secret-0123456789"}`))
	}))
	defer srv.Close()

	c := New(srv.URL, srv.Client())
	secret, err := c.Enroll(context.Background(), "node1", "install-token")
	if err != nil {
		t.Fatalf("Enroll: %v", err)
	}
	if secret != "fresh-secret-0123456789" {
		t.Fatalf("secret = %q", secret)
	}
	if gotAuth != "Bearer install-token" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotNodeID != "node1" {
		t.Fatalf("X-Node-ID = %q", gotNodeID)
	}
	if gotPath != pathEnroll {
		t.Fatalf("path = %q", gotPath)
	}
	if gotBody["node_id"] != "node1" {
		t.Fatalf("body = %v", gotBody)
	}
}

func TestEnrollSurfacesBackendError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":401,"message":"节点鉴权失败","detail":"安装令牌不匹配"}`))
	}))
	defer srv.Close()

	_, err := New(srv.URL, srv.Client()).Enroll(context.Background(), "node1", "bad")
	if err == nil || !strings.Contains(err.Error(), "安装令牌不匹配") {
		t.Fatalf("err = %v", err)
	}
}

func TestEnrollRequiresToken(t *testing.T) {
	_, err := New("https://example.com", nil).Enroll(context.Background(), "node1", "  ")
	if err == nil {
		t.Fatal("want error for empty token")
	}
}

func TestPublicKeyValidatesLength(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathWellKnown {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"algorithm":"ed25519","public_key":"` + key + `"}`))
	}))
	defer srv.Close()

	got, err := New(srv.URL, srv.Client()).PublicKey(context.Background())
	if err != nil {
		t.Fatalf("PublicKey: %v", err)
	}
	if got != key {
		t.Fatalf("public key = %q", got)
	}
}

func TestPublicKeyRejectsWrongLength(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("too-short"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"public_key":"` + short + `"}`))
	}))
	defer srv.Close()

	_, err := New(srv.URL, srv.Client()).PublicKey(context.Background())
	if err == nil || !strings.Contains(err.Error(), "32 字节") {
		t.Fatalf("err = %v", err)
	}
}
