package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSuperSpawnRequestID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/sessions/parent/delegate" || json.NewDecoder(r.Body).Decode(&body) != nil ||
			body["request_id"] != "req-123" || body["task"] != "review" || body["worker"] != "mock" {
			t.Errorf("unexpected delegation request %s %s %#v", r.Method, r.URL.Path, body)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"deferred"}`))
	}))
	defer server.Close()
	t.Setenv("AXON_ADDR", server.URL)
	runSuperSpawn([]string{"--session", "parent", "--request-id", " req-123 ", "--worker", "mock", "review"})
}
