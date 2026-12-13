package api

import "testing"

func TestMissingJournal(t *testing.T) {
	path, cfg := localStack(t)
	h := NewServer(*cfg, path, false)
	t.Setenv("PATH", t.TempDir())
	snapshot := sessionGET(t, h, cfg, "/api/users/online?seconds=317", 200)
	if snapshot["unavailable"] != true {
		t.Fatal("a missing journal must not imply all users are offline")
	}
}
