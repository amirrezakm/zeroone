package api

import "testing"

func TestPanelReportsVersion(t *testing.T) {
	path, cfg := localStack(t)
	h := NewServerWithOptions(*cfg, path, false, Options{Version: "v1.2.3"})
	summary := sessionGET(t, h, cfg, "/api/config/summary", 200)
	if summary["version"] != "v1.2.3" {
		t.Fatal("missing server version")
	}
}
