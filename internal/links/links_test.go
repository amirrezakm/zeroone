package links

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/amirrezakm/zeroone/internal/stack"
)

func TestLinkNamePreservesNetworkAcronyms(t *testing.T) {
	if got, want := linkName("ip", "cdn", "ws", "xhttp"), "ZeroOne IP CDN WS XHTTP"; got != want {
		t.Fatalf("linkName() = %q, want %q", got, want)
	}
}

func TestVLESSIncludesConfiguredClientEndpoint(t *testing.T) {
	cfg := stack.Config{
		Server: stack.ServerConfig{
			PublicIP: "203.0.113.1",
			ClientEndpoints: []stack.ClientEndpoint{{
				Name:    "pars-pack",
				Host:    "edge.example.com",
				Port:    443,
				Network: "xhttp",
				Path:    "/api/v1/events",
				Mode:    "stream-up",
				TLS:     true,
				Enabled: true,
			}},
		},
		Xray: stack.XrayConfig{Inbounds: stack.InboundConfig{VLESSWSPort: 443, VLESSXHTTPPort: 3002, VLESSXHTTPMode: "stream-up"}},
	}
	got := VLESS(cfg, stack.User{Email: "ali", UUID: "uuid", Enabled: true})
	if len(got) != 3 {
		t.Fatalf("expected legacy ws, legacy xhttp, and CDN links, got %d", len(got))
	}
	cdn := got[0]
	if cdn.Name != "ZeroOne Pars Pack" {
		t.Fatalf("unexpected CDN link name: %s", cdn.Name)
	}
	for _, want := range []string{"edge.example.com:443", "security=tls", "sni=edge.example.com", "host=edge.example.com", "path=%2Fapi%2Fv1%2Fevents", "type=xhttp", "mode=stream-up"} {
		if !strings.Contains(cdn.URL, want) {
			t.Fatalf("CDN URL missing %q: %s", want, cdn.URL)
		}
	}
	if !strings.Contains(cdn.URL, "#ZeroOne%20Pars%20Pack") || strings.Contains(cdn.URL, "#ZeroOne+") {
		t.Fatalf("fragment must encode spaces as %%20, not +: %s", cdn.URL)
	}
	if strings.Contains(got[1].URL, "edge.example.com") {
		t.Fatalf("legacy link should remain on public IP: %s", got[1].URL)
	}
}

func TestVLESSCanDisableLegacyDirectLinks(t *testing.T) {
	cfg := stack.Config{
		Server: stack.ServerConfig{
			PublicIP:                 "203.0.113.1",
			DisableLegacyDirectLinks: true,
			ClientEndpoints: []stack.ClientEndpoint{{
				Name:    "direct-xhttp",
				Host:    "direct.example.com",
				Port:    443,
				Network: "xhttp",
				Path:    "/api/v1/events",
				Mode:    "auto",
				TLS:     true,
				Enabled: true,
			}},
		},
		Xray: stack.XrayConfig{Inbounds: stack.InboundConfig{VLESSWSPort: 443, VLESSXHTTPPort: 3002}},
	}

	got := VLESS(cfg, stack.User{Email: "ali", UUID: "uuid", Enabled: true})
	if len(got) != 1 {
		t.Fatalf("expected only configured direct endpoint, got %d: %+v", len(got), got)
	}
	if got[0].Name != "ZeroOne Direct XHTTP" || !strings.Contains(got[0].URL, "direct.example.com:443") {
		t.Fatalf("unexpected direct endpoint: %+v", got[0])
	}
}

func TestVLESSEmitsXHTTPExtra(t *testing.T) {
	cfg := stack.Config{
		Server: stack.ServerConfig{
			PublicIP: "203.0.113.1",
			ClientEndpoints: []stack.ClientEndpoint{{
				Name:    "pars-pack",
				Host:    "edge.example.com",
				Port:    443,
				Network: "xhttp",
				Path:    "/api/v1/events",
				Mode:    "stream-up",
				TLS:     true,
				Enabled: true,
				Extra: stack.XHTTPClientExtra{
					XPaddingBytes:        "100-1000",
					ScMaxEachPostBytes:   "1000000",
					ScMinPostsIntervalMs: "2-5",
					Xmux: &stack.XmuxSettings{
						MaxConcurrency: "16-24",
						CMaxLifetimeMs: 90000,
					},
				},
			}},
		},
		Xray: stack.XrayConfig{Inbounds: stack.InboundConfig{VLESSWSPort: 443, VLESSXHTTPPort: 3002, VLESSXHTTPMode: "auto"}},
	}
	got := VLESS(cfg, stack.User{Email: "ali", UUID: "uuid", Enabled: true})
	cdn := got[0]
	u, err := url.Parse(cdn.URL)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	raw := u.Query().Get("extra")
	if raw == "" {
		t.Fatalf("expected extra= in URL, got %s", cdn.URL)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("extra not valid JSON: %v (%q)", err, raw)
	}
	if parsed["xPaddingBytes"] != "100-1000" {
		t.Errorf("xPaddingBytes = %v", parsed["xPaddingBytes"])
	}
	if parsed["scMaxEachPostBytes"] != float64(1000000) {
		t.Errorf("scMaxEachPostBytes = %v", parsed["scMaxEachPostBytes"])
	}
	if parsed["scMinPostsIntervalMs"] != "2-5" {
		t.Errorf("scMinPostsIntervalMs = %v", parsed["scMinPostsIntervalMs"])
	}
	mux, ok := parsed["xmux"].(map[string]any)
	if !ok {
		t.Fatalf("xmux missing or wrong type: %#v", parsed["xmux"])
	}
	if mux["maxConcurrency"] != "16-24" {
		t.Errorf("xmux.maxConcurrency = %v", mux["maxConcurrency"])
	}
	if mux["cMaxLifetimeMs"] != float64(90000) {
		t.Errorf("xmux.cMaxLifetimeMs = %v", mux["cMaxLifetimeMs"])
	}
	// legacy direct xhttp link must not carry extra= because the local
	// inbound has no client-side tuning configured.
	for _, l := range got[1:] {
		if strings.Contains(l.URL, "extra=") {
			t.Errorf("non-CDN link unexpectedly carries extra=: %s", l.URL)
		}
	}
}

func TestVLESSEmitsSplitHTTPCompatLinks(t *testing.T) {
	cfg := stack.Config{
		Server: stack.ServerConfig{
			PublicIP: "203.0.113.1",
			ClientEndpoints: []stack.ClientEndpoint{{
				Name:       "pars-pack",
				Host:       "edge.example.com",
				Port:       443,
				Network:    "xhttp",
				Path:       "/api/v1/events",
				Mode:       "stream-up",
				TLS:        true,
				Enabled:    true,
				LinkCompat: true,
				Extra: stack.XHTTPClientExtra{
					XPaddingBytes: "100-1000",
				},
			}},
		},
		Xray: stack.XrayConfig{Inbounds: stack.InboundConfig{
			VLESSWSPort:          443,
			VLESSXHTTPPort:       3002,
			VLESSXHTTPPath:       "/api/v1/events",
			VLESSXHTTPMode:       "stream-up",
			VLESSXHTTPLinkCompat: true,
		}},
	}
	got := VLESS(cfg, stack.User{Email: "ali", UUID: "uuid", Enabled: true})
	// expected order: xhttp (cdn), splithttp (cdn compat), ws,
	// xhttp (local), splithttp (local compat)
	if len(got) != 5 {
		t.Fatalf("expected 5 links, got %d: %+v", len(got), got)
	}

	localCompat := got[4]
	if localCompat.Name != "ZeroOne Direct SplitHTTP" {
		t.Fatalf("unexpected local compat name: %s", localCompat.Name)
	}
	for _, want := range []string{"type=splithttp", "host=203.0.113.1", "security=none", "path=%2Fapi%2Fv1%2Fevents", "mode=stream-up"} {
		if !strings.Contains(localCompat.URL, want) {
			t.Errorf("local compat URL missing %q: %s", want, localCompat.URL)
		}
	}
	if strings.Contains(localCompat.URL, "extra=") {
		t.Errorf("compat link must not carry extra=: %s", localCompat.URL)
	}

	cdnCompat := got[1]
	if cdnCompat.Name != "ZeroOne Pars Pack SplitHTTP" {
		t.Fatalf("unexpected CDN compat name: %s", cdnCompat.Name)
	}
	for _, want := range []string{"type=splithttp", "host=edge.example.com", "security=tls", "sni=edge.example.com", "mode=stream-up"} {
		if !strings.Contains(cdnCompat.URL, want) {
			t.Errorf("CDN compat URL missing %q: %s", want, cdnCompat.URL)
		}
	}
	if strings.Contains(cdnCompat.URL, "extra=") {
		t.Errorf("compat link must not carry extra=: %s", cdnCompat.URL)
	}
	// non-compat xhttp links must still carry the xray-native type.
	for _, l := range []Link{got[0], got[3]} {
		if !strings.Contains(l.URL, "type=xhttp") {
			t.Errorf("native xhttp link should retain type=xhttp: %s", l.URL)
		}
	}
}

// The two exact-match tests below pin the REALITY and hysteria2 link formats
// to what production clients already consume; any change here is a
// compatibility break for every subscribed device.
func TestVLESSEmitsRealityEndpointExactly(t *testing.T) {
	cfg := stack.Config{Server: stack.ServerConfig{PublicIP: "203.0.113.1", DisableLegacyDirectLinks: true,
		ClientEndpoints: []stack.ClientEndpoint{{Name: "reality-vision", Host: "203.0.113.1", Port: 443, Network: "tcp", Security: "reality",
			SNI: "www.example.com", Fingerprint: "chrome", PublicKey: "PBK", ShortID: "0123abcd", Flow: "xtls-rprx-vision", SpiderX: "/", Enabled: true}}}}
	got := VLESS(cfg, stack.User{Email: "ali", UUID: "uuid", Enabled: true})
	if len(got) != 1 {
		t.Fatalf("expected exactly one link, got %d", len(got))
	}
	want := "vless://uuid@203.0.113.1:443?encryption=none&flow=xtls-rprx-vision&fp=chrome&headerType=none&pbk=PBK&security=reality&sid=0123abcd&sni=www.example.com&spx=%2F&type=tcp#ZeroOne%20Reality%20Vision"
	if got[0].URL != want {
		t.Fatalf("reality link\n got %s\nwant %s", got[0].URL, want)
	}
}

func TestVLESSEmitsHysteria2EndpointExactly(t *testing.T) {
	cfg := stack.Config{Server: stack.ServerConfig{PublicIP: "203.0.113.1", DisableLegacyDirectLinks: true,
		ClientEndpoints: []stack.ClientEndpoint{{Name: "hysteria2-udp", Protocol: "hysteria2", Host: "203.0.113.1", Port: 8443, Network: "udp",
			TLS: true, Security: "tls", SNI: "edge.example.com", UpMbps: 50, DownMbps: 100, Enabled: true}}}}
	got := VLESS(cfg, stack.User{Email: "ali", UUID: "uuid", Enabled: true})
	if len(got) != 1 {
		t.Fatalf("expected exactly one link, got %d", len(got))
	}
	want := "hysteria2://uuid@203.0.113.1:8443/?downmbps=100&sni=edge.example.com&upmbps=50#ZeroOne%20Hysteria2%20UDP"
	if got[0].URL != want {
		t.Fatalf("hysteria2 link\n got %s\nwant %s", got[0].URL, want)
	}
}
