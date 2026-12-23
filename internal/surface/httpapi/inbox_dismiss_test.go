package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
)

type fakeInboxBatchCtrl struct {
	*fakeController
	lastIDs []string
	lastAll bool
	retN    int
}

func (f *fakeInboxBatchCtrl) DismissInboxBatch(_ context.Context, ids []string, all bool) (int, error) {
	f.lastIDs = append([]string(nil), ids...)
	f.lastAll = all
	return f.retN, nil
}

func TestInboxDismissBatchEndpoint(t *testing.T) {
	ctrl := &fakeInboxBatchCtrl{
		fakeController: &fakeController{},
		retN:           3,
	}
	srv := NewServer(core.NewEventBus(), ctrl)
	mux := http.NewServeMux()
	srv.Register(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. Method not allowed on GET
	res, err := http.Get(ts.URL + "/api/v1/inbox/dismiss-batch")
	if err != nil {
		t.Fatalf("GET dismiss-batch error: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", res.StatusCode)
	}

	// 2. Empty ids + all=false -> 400
	res, err = http.Post(ts.URL+"/api/v1/inbox/dismiss-batch", "application/json", bytes.NewBufferString(`{"ids":["  "],"all":false}`))
	if err != nil {
		t.Fatalf("POST empty dismiss-batch error: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", res.StatusCode)
	}

	// 3. Multi-select IDs
	res, err = http.Post(ts.URL+"/api/v1/inbox/dismiss-batch", "application/json", bytes.NewBufferString(`{"ids":["inb_1"," inb_2 ","inb_3"]}`))
	if err != nil {
		t.Fatalf("POST ids dismiss-batch error: %v", err)
	}
	var payload struct {
		Status    string `json:"status"`
		Dismissed int    `json:"dismissed"`
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || payload.Status != "dismissed" || payload.Dismissed != 3 {
		t.Fatalf("unexpected response: status=%d payload=%+v", res.StatusCode, payload)
	}
	if ctrl.lastAll || len(ctrl.lastIDs) != 3 || ctrl.lastIDs[1] != "inb_2" {
		t.Fatalf("unexpected controller args: all=%v ids=%v", ctrl.lastAll, ctrl.lastIDs)
	}

	// 4. Ignore all
	ctrl.retN = 12
	res, err = http.Post(ts.URL+"/api/v1/inbox/dismiss-batch", "application/json", bytes.NewBufferString(`{"all":true}`))
	if err != nil {
		t.Fatalf("POST all dismiss-batch error: %v", err)
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatalf("decode all response: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !ctrl.lastAll || payload.Dismissed != 12 {
		t.Fatalf("unexpected all response: status=%d all=%v payload=%+v", res.StatusCode, ctrl.lastAll, payload)
	}
}
