package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestTerminalHubMultiTabAndCtrlC(t *testing.T) {
	tmpDir := t.TempDir()
	hub := newTerminalHub()
	defer hub.closeSession("sess_test_pty")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		termID := sanitizeTermID(r.URL.Query().Get("term_id"))
		conn, err := termWSUpgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade failed: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()

		inst, reattached, err := hub.getOrCreate("sess_test_pty", termID, "", tmpDir, 80, 24, false)
		if err != nil {
			t.Errorf("start pty failed: %v", err)
			return
		}
		client := &termClient{send: make(chan termOutMsg, 64)}
		replay, _, _ := inst.attach(client)
		defer inst.detach(client)

		ready, _ := json.Marshal(map[string]any{"type": "ready", "term_id": inst.termID, "cwd": inst.cwd, "reattached": reattached})
		_ = conn.WriteMessage(websocket.TextMessage, ready)
		if len(replay) > 0 {
			_ = conn.WriteMessage(websocket.BinaryMessage, replay)
		}

		done := make(chan struct{})
		go func() {
			for {
				select {
				case <-done:
					return
				case m := <-client.send:
					if err := conn.WriteMessage(m.msgType, m.payload); err != nil {
						return
					}
				}
			}
		}()

		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				break
			}
			var cmd struct {
				Type string `json:"type"`
				Data string `json:"data"`
				Cols int    `json:"cols"`
				Rows int    `json:"rows"`
			}
			if json.Unmarshal(raw, &cmd) == nil {
				switch cmd.Type {
				case "input":
					_ = inst.writeInput([]byte(cmd.Data))
				case "resize":
					c, rows := clampTermSize(cmd.Cols, cmd.Rows)
					inst.resize(c, rows)
				}
			}
		}
		close(done)
	}))
	defer srv.Close()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	// Open two independent terminal tabs in the same session.
	conn1, _, err := websocket.DefaultDialer.Dial(wsBase+"?term_id=term-1", nil)
	if err != nil {
		t.Fatalf("dial tab 1 failed: %v", err)
	}
	defer func() { _ = conn1.Close() }()

	conn2, _, err := websocket.DefaultDialer.Dial(wsBase+"?term_id=term-2", nil)
	if err != nil {
		t.Fatalf("dial tab 2 failed: %v", err)
	}
	defer func() { _ = conn2.Close() }()

	_ = conn1.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, ready1, err := conn1.ReadMessage()
	if err != nil || !strings.Contains(string(ready1), `"term_id":"term-1"`) {
		t.Fatalf("unexpected ready1: %q err=%v", string(ready1), err)
	}
	_ = conn2.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, ready2, err := conn2.ReadMessage()
	if err != nil || !strings.Contains(string(ready2), `"term_id":"term-2"`) {
		t.Fatalf("unexpected ready2: %q err=%v", string(ready2), err)
	}

	if got := len(hub.listSession("sess_test_pty")); got != 2 {
		t.Fatalf("expected 2 terminals in session, got %d", got)
	}

	// Tab 1: run sleep 20, interrupt with Ctrl+C (\x03), then verify shell responds immediately.
	_ = conn1.WriteJSON(map[string]any{"type": "input", "data": "sleep 20\n"})
	time.Sleep(300 * time.Millisecond)
	_ = conn1.WriteJSON(map[string]any{"type": "input", "data": "\x03"})
	time.Sleep(250 * time.Millisecond)
	_ = conn1.WriteJSON(map[string]any{"type": "input", "data": "echo TAB1_AFTER_CTRLC\n"})

	var out1 strings.Builder
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn1.SetReadDeadline(deadline)
		mt, chunk, err := conn1.ReadMessage()
		if err != nil {
			break
		}
		if mt == websocket.BinaryMessage {
			out1.Write(chunk)
			if strings.Contains(out1.String(), "TAB1_AFTER_CTRLC") {
				break
			}
		}
	}
	if !strings.Contains(out1.String(), "TAB1_AFTER_CTRLC") {
		t.Fatalf("Ctrl+C did not interrupt sleep on tab 1, got: %q", out1.String())
	}

	// Tab 2: independent shell marker.
	_ = conn2.WriteJSON(map[string]any{"type": "input", "data": "echo TAB2_ISOLATED\n"})
	var out2 strings.Builder
	deadline2 := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline2) {
		_ = conn2.SetReadDeadline(deadline2)
		mt, chunk, err := conn2.ReadMessage()
		if err != nil {
			break
		}
		if mt == websocket.BinaryMessage {
			out2.Write(chunk)
			if strings.Contains(out2.String(), "TAB2_ISOLATED") {
				break
			}
		}
	}
	if !strings.Contains(out2.String(), "TAB2_ISOLATED") {
		t.Fatalf("tab 2 did not echo marker, got: %q", out2.String())
	}

	// Closing tab 1 leaves tab 2 alive.
	hub.closeTerm("sess_test_pty", "term-1")
	list := hub.listSession("sess_test_pty")
	if len(list) != 1 || list[0].ID != "term-2" {
		t.Fatalf("expected only term-2 remaining, got %+v", list)
	}
}
