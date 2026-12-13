package subscription

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amirrezakm/zeroone/internal/stack"
)

func TestSubscriptionRefreshMinimum(t *testing.T) {
	var cfg stack.Config
	cfg.Server.PublicIP = "192.0.2.1"
	cfg.Server.DisableLegacyDirectLinks = true
	cfg.Server.SubscriptionMinLinks = 2
	cfg.Server.ClientEndpoints = []stack.ClientEndpoint{
		{Name: "first", Host: "one.example.org", Network: "ws", Path: "/ws", Port: 443, TLS: true, Enabled: true},
		{Name: "second", Host: "two.example.org", Network: "ws", Path: "/ws", Port: 443, TLS: true, Enabled: true},
	}
	cfg.Xray.Users = []stack.User{{Email: "alice", UUID: "example", Enabled: true, SubToken: "test-token"}}
	deps := Deps{Config: func() stack.Config { return cfg }, PortalBaseURL: func(*http.Request) string { return "https://example.org" }}
	mux := http.NewServeMux()
	mux.HandleFunc("/sub/", HandleSubscription(deps))
	mux.HandleFunc("/me/", HandlePortal(deps))
	fetch := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	const sub = "/sub/test-token"
	check := func(want int) {
		t.Helper()
		w := fetch(sub)
		body, err := base64.StdEncoding.DecodeString(w.Body.String())
		if w.Code != http.StatusOK || err != nil || len(strings.Fields(string(body))) != want {
			t.Fatalf("want %d links, got HTTP %d with %d links", want, w.Code, len(strings.Fields(string(body))))
		}
	}
	check(2)
	cfg.Server.ClientEndpoints[1].Enabled = false
	for _, path := range []string{sub, sub + "?format=sing-box", sub + "?format=clash", "/me/test-token"} {
		w := fetch(path)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Profile-Title") != "" || strings.Contains(w.Body.String(), "one.example.org") {
			t.Fatalf("%s exposed an incomplete list or omitted retry headers (HTTP %d)", path, w.Code)
		}
	}
	if w := fetch("/sub/invalid"); w.Code != http.StatusNotFound {
		t.Fatalf("invalid token returned %d", w.Code)
	}
	cfg.Server.ClientEndpoints[1].Enabled = true
	check(2)
	cfg.Xray.Users[0].BandwidthPort = 9443
	cfg.Xray.Users[0].DownloadMbps = 10
	check(1)
	cfg.Xray.Users[0].BandwidthPort = 0
	cfg.Xray.Users[0].Enabled = false
	check(0)
	cfg.Xray.Users[0].Enabled = true
	cfg.Server.ClientEndpoints[1].Enabled = false
	cfg.Server.SubscriptionMinLinks = 0
	check(1)
}
