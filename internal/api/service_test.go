package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amirrezakm/zeroone/internal/auth"
	"github.com/amirrezakm/zeroone/internal/stack"
	"github.com/amirrezakm/zeroone/internal/system"
	"github.com/amirrezakm/zeroone/internal/usage"
	"github.com/amirrezakm/zeroone/internal/xray"
)

type localRestart struct {
	calls int
	fail  bool
}

func (r *localRestart) Restart(context.Context, system.Runner) error {
	r.calls++
	if r.fail && r.calls == 1 {
		return fmt.Errorf("listener unavailable")
	}
	return nil
}

func deploymentStack(t *testing.T) (string, *stack.Config) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "stack.json")
	writeBootstrapConfig(t, path)
	cfg, err := stack.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Panel.Tokens = []stack.APIToken{{ID: "local", Hash: auth.Hash("fixture")}}
	cfg.Server.BackupDir = dir
	cfg.Server.XrayBinary = filepath.Join(dir, "xray")
	// No daemon or systemd calls. Emulate successful validation and stats.
	if err := os.WriteFile(cfg.Server.XrayBinary, []byte("#!/bin/sh\necho '{}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg.Server.XrayConfigPath = filepath.Join(dir, "xray.json")
	cfg.Server.UserUsagePath = filepath.Join(dir, "usage.json")
	cfg.Xray.Inbounds.VLESSXHTTPPort = 18082
	if err := stack.Save(path, *cfg); err != nil {
		t.Fatal(err)
	}
	return path, cfg
}

func deploymentRequest(t *testing.T, h http.Handler, method, url string, input any, want int) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(input)
	req := newReq(t, method, url, "203.0.113.7:1234", "", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer fixture")
	res := do(h, req)
	if res.Code != want {
		t.Fatalf("%s %s returned %d, want %d: %.200s", method, url, res.Code, want, res.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestOneService(t *testing.T) {
	path, cfg := deploymentStack(t)
	for n := 1; n <= 5; n++ {
		if err := cfg.AddUser(fmt.Sprintf("pending-%d", n), fmt.Sprintf("12345678-1234-4321-8123-%012d", n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := xray.EnsureConfigFile(*cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Xray.Users = nil
	if err := stack.Save(path, *cfg); err != nil {
		t.Fatal(err)
	}
	restarts := &localRestart{}
	previous := xray.SetRestarter(restarts)
	t.Cleanup(func() { xray.SetRestarter(previous) })
	h := NewServer(*cfg, path, true)
	// Monitoring was registered after panel startup.
	cfg.Tunnels = []stack.TunnelConfig{{Name: "Gateway-Exit", Type: "wireguard", Interface: "gateway"}}
	cfg.Failover.Probes = []stack.ProbeTarget{{Address: "192.0.2.1", Port: 19191}}
	if err := stack.Save(path, *cfg); err != nil {
		t.Fatal(err)
	}
	const id = "12345678-1234-4321-8123-000000000099"
	deploymentRequest(t, h, "POST", "/api/users", map[string]string{"email": "new", "uuid": id}, 200)
	saved, err := stack.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Tunnels) != 1 || len(saved.Failover.Probes) != 1 {
		t.Error("user save erased tunnel or probe")
	}
	h = NewServer(*saved, path, true)
	const url = "/api/users/deployment?email=new"
	preview := deploymentRequest(t, h, "GET", url, nil, 200)
	if preview["changed"] != true {
		t.Fatal("missing identity should be pending")
	}
	body := map[string]any{"email": "new", "revision": preview["revision"]}
	deploymentRequest(t, h, "POST", "/api/users/deployment", body, 200)
	if restarts.calls != 1 {
		t.Fatal("expected one Xray restart")
	}
	raw, err := os.ReadFile(cfg.Server.XrayConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	var live struct {
		Inbounds []struct {
			Tag      string
			Settings struct{ Clients []struct{ Email, ID string } }
		}
	}
	if err := json.Unmarshal(raw, &live); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, in := range live.Inbounds {
		if in.Tag != "vless-public" && in.Tag != "vless-xhttp-local" {
			continue
		}
		found++
		clients := in.Settings.Clients
		if len(clients) != 6 || clients[5].ID != id || clients[5].Email != "new" {
			t.Fatal("expected only one addition on", in.Tag)
		}
		for n, c := range clients[:5] {
			if c.Email != fmt.Sprintf("pending-%d", n+1) {
				t.Fatal("pending removal applied")
			}
		}
	}
	if found != 2 {
		t.Fatal("missing listener")
	}
	current := deploymentRequest(t, h, "GET", url, nil, 200)
	if current["changed"] != false {
		t.Fatal("still pending")
	}
	saved, err = stack.Load(path)
	if err != nil || len(saved.Xray.Users) != 1 || len(saved.Tunnels) != 1 || len(saved.Failover.Probes) != 1 {
		t.Fatal("lost desired state")
	}
}

func TestDeploymentRecovery(t *testing.T) {
	path, cfg := deploymentStack(t)
	if err := xray.EnsureConfigFile(*cfg); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(cfg.Server.XrayConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	restarts := &localRestart{fail: true}
	previous := xray.SetRestarter(restarts)
	defer xray.SetRestarter(previous)
	h := NewServer(*cfg, path, true)
	deploymentRequest(t, h, "POST", "/api/users", map[string]string{"email": "trial"}, 200)
	preview := deploymentRequest(t, h, "GET", "/api/users/deployment?email=trial", nil, 200)
	body := map[string]any{"email": "trial", "revision": preview["revision"]}
	deploymentRequest(t, h, "POST", "/api/users/deployment", body, 409)
	after, err := os.ReadFile(cfg.Server.XrayConfigPath)
	if err != nil || string(before) != string(after) || restarts.calls != 2 {
		t.Fatal("lost previous config or failed to restart after rollback")
	}
	deploymentRequest(t, h, "POST", "/api/users/deployment", body, 200)
	deploymentRequest(t, h, "POST", "/api/users/deployment", body, 409)
	if restarts.calls != 3 {
		t.Fatal("stale preview restarted Xray")
	}
}

func TestOneServiceAccountingAndRevoke(t *testing.T) {
	path, cfg := deploymentStack(t)
	if err := cfg.AddUser("trial", "12345678-1234-4321-8123-000000000099"); err != nil {
		t.Fatal(err)
	}
	if err := xray.EnsureConfigFile(*cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Xray.Users[0].Enabled = false
	cfg.Server.XrayBinary = filepath.Join(cfg.Server.BackupDir, "xray")
	if err := os.WriteFile(cfg.Server.XrayBinary, []byte(`#!/bin/sh
if [ "$1" = api ]; then echo '{"stat":[{"name":"user>>>trial>>>traffic>>>downlink","value":126}]}'; fi
`), 0700); err != nil {
		t.Fatal(err)
	}
	if err := stack.Save(path, *cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Server.UserUsagePath, []byte(`{"totals":{"trial":{"downlink":500}},"last_raw":{"trial":{"downlink":100}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	previous := xray.SetRestarter(&localRestart{})
	defer xray.SetRestarter(previous)
	h := NewServer(*cfg, path, true)
	preview := deploymentRequest(t, h, "GET", "/api/users/deployment?email=trial", nil, 200)
	body := map[string]any{"email": "trial", "revision": preview["revision"]}
	deploymentRequest(t, h, "POST", "/api/users/deployment", body, 200)
	live, err := os.ReadFile(cfg.Server.XrayConfigPath)
	if err != nil || strings.Contains(string(live), "trial") {
		t.Fatal("revocation failed")
	}
	state, err := usage.LoadUserState(cfg.Server.UserUsagePath)
	if err != nil || state.Totals["trial"].Downlink != 526 || len(state.LastRaw) > 0 {
		t.Fatal("restart lost uncollected usage or retained stale counter offsets", state.Totals)
	}
}

func TestUnsafeServicePlansNeverWrite(t *testing.T) {
	for _, scenario := range []string{"missing", "transport", "disabled", "identity conflict", "rejected", "stale"} {
		t.Run(scenario, func(t *testing.T) {
			path, cfg := deploymentStack(t)
			if err := cfg.AddUser("trial", "12345678-1234-4321-8123-000000000099"); err != nil {
				t.Fatal(err)
			}
			if err := stack.Save(path, *cfg); err != nil {
				t.Fatal(err)
			}
			cfg.Xray.Users = nil
			if scenario == "identity conflict" {
				if err := cfg.AddUser("someone-else", "12345678-1234-4321-8123-000000000099"); err != nil {
					t.Fatal(err)
				}
			}
			if err := xray.EnsureConfigFile(*cfg); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(cfg.Server.XrayConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			before := string(raw)
			switch scenario {
			case "missing":
				before = strings.Replace(before, "vless-xhttp-local", "unmanaged", 1)
			case "transport":
				before = strings.Replace(before, `"network": "xhttp"`, `"network": "tcp"`, 1)
			case "rejected":
				if err := os.WriteFile(cfg.Server.XrayBinary, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(cfg.Server.XrayConfigPath, []byte(before), 0600); err != nil {
				t.Fatal(err)
			}
			r := &localRestart{}
			prev := xray.SetRestarter(r)
			defer xray.SetRestarter(prev)
			h := NewServer(*cfg, path, scenario != "disabled")
			const url = "/api/users/deployment?email=trial"
			switch scenario {
			case "missing", "transport", "identity conflict":
				deploymentRequest(t, h, "GET", url, nil, 409)
			default:
				preview := deploymentRequest(t, h, "GET", url, nil, 200)
				if scenario == "stale" {
					deploymentRequest(t, h, "POST", "/api/users/quota", map[string]any{"email": "trial", "quota_bytes": 123}, 200)
				}
				code := 409
				if scenario == "disabled" {
					code = 403
				}
				deploymentRequest(t, h, "POST", "/api/users/deployment", map[string]any{"email": "trial", "revision": preview["revision"]}, code)
			}
			after, err := os.ReadFile(cfg.Server.XrayConfigPath)
			if err != nil || string(after) != before || r.calls != 0 {
				t.Fatal("unsafe change applied")
			}
		})
	}
}

func TestServiceKeyRotationAndNoOp(t *testing.T) {
	path, cfg := deploymentStack(t)
	const oldID = "12345678-1234-4321-8123-000000000099"
	const newID = "12345678-1234-4321-8123-000000000077"
	if err := cfg.AddUser("trial", oldID); err != nil {
		t.Fatal(err)
	}
	if err := xray.EnsureConfigFile(*cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Xray.Users[0].UUID = newID
	if err := stack.Save(path, *cfg); err != nil {
		t.Fatal(err)
	}
	r := &localRestart{}
	prev := xray.SetRestarter(r)
	defer xray.SetRestarter(prev)
	h := NewServer(*cfg, path, true)
	for _, changed := range []bool{true, false} {
		preview := deploymentRequest(t, h, "GET", "/api/users/deployment?email=trial", nil, 200)
		if preview["changed"] != changed {
			t.Fatal("wrong preview status")
		}
		input := map[string]any{"email": "trial", "revision": preview["revision"]}
		deploymentRequest(t, h, "POST", "/api/users/deployment", input, 200)
	}
	raw, err := os.ReadFile(cfg.Server.XrayConfigPath)
	if err != nil || strings.Contains(string(raw), oldID) || strings.Count(string(raw), newID) != 2 || r.calls != 1 {
		t.Fatal("credential rotation or no-op failed")
	}
}
