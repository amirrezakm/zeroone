package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amirrezakm/zeroone/internal/auth"
	"github.com/amirrezakm/zeroone/internal/stack"
)

func localStack(t *testing.T) (string, *stack.Config) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "stack.json")
	writeBootstrapConfig(t, path)
	addAdminToFile(t, path, "operator", "local-test-only")
	cfg, err := stack.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Panel.SessionSecret, err = auth.NewSessionSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := stack.Save(path, *cfg); err != nil {
		t.Fatal(err)
	}
	return path, cfg
}

// Use a panel session so a background token timestamp write cannot outlive the test.
func sessionGET(t *testing.T, h http.Handler, cfg *stack.Config, url string, want int) map[string]any {
	t.Helper()
	cookie, _, err := auth.IssueSession(cfg.Panel.SessionSecret, "operator")
	if err != nil {
		t.Fatal(err)
	}
	req := newReq(t, "GET", url, "203.0.113.7:1234", cookie, nil)
	res := do(h, req)
	if res.Code != want {
		t.Fatalf("GET %s returned %d, want %d: %.200s", url, res.Code, want, res.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestInventoryCountsHostsNotRoutes(t *testing.T) {
	path, cfg := localStack(t)
	cfg.Xray.Outbounds.Proxy = stack.Outbound{Address: "192.0.2.1", Port: 19191, Tag: "primary", UUID: "hidden"}
	cfg.Xray.Outbounds.Fallback = stack.Outbound{Address: "192.0.2.1", Port: 19191, Tag: "alternate", UUID: "hidden"}
	cfg.Tunnels = []stack.TunnelConfig{{Name: "Gateway-Exit", Type: "wireguard", Interface: "gateway"}}
	if err := stack.Save(path, *cfg); err != nil {
		t.Fatal(err)
	}
	inventory := `{"servers":[{"id":"ir-01","role":"entry","name":"Gateway","country":"IR"},{"id":"ca-01","role":"exit","name":"Exit","country":"CA"}],"links":[{"entry":"ir-01","exit":"ca-01","tunnel":"Gateway-Exit","address":"192.0.2.1","port":19191}]}`
	f := filepath.Join(filepath.Dir(path), "servers.json")
	if err := os.WriteFile(f, []byte(inventory), 0600); err != nil {
		t.Fatal(err)
	}
	h := NewServer(*cfg, path, false)
	for _, url := range []string{"/api/servers", "/api/health"} {
		res := do(h, newReq(t, "GET", url, "203.0.113.1:1234", "", nil))
		if (url == "/api/servers" && res.Code != 401) || strings.Contains(res.Body.String(), "Exit") {
			t.Fatal("private inventory disclosed")
		}
	}
	body := sessionGET(t, h, cfg, "/api/servers", 200)
	raw, _ := json.Marshal(body)
	if body["exit_count"] != float64(1) || body["redundant"] != false || len(body["servers"].([]any)) != 2 || !strings.Contains(string(raw), "alternate") || !strings.Contains(string(raw), "primary") || strings.Contains(string(raw), "hidden") || strings.Contains(string(raw), "192.0.2.1") {
		t.Fatalf("incorrect inventory: %s", raw)
	}
	if err := os.WriteFile(f, []byte(strings.Replace(inventory, "ca-01", "ir-01", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	sessionGET(t, h, cfg, "/api/servers", 409)
}
