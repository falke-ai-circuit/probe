package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestP43_03R_RetryResume verifies the P43-01 §4.1 retry contract: a failed
// transfer with a transient error code (AGENT_GONE) resumes to active and
// advances Attempt; non-retryable failed codes stay terminal and return 409.
func TestP43_03R_RetryResume(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	makeFailed := func(t *testing.T, code string) *FileTransfer {
		t.Helper()
		tr, _, err := srv.transferMgr.CreateWithOptions("a1", "download", "/remote/"+code+".bin", "", 4096, TransferCreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.transferMgr.beginExecution(tr.ID); err != nil {
			t.Fatal(err)
		}
		srv.transferMgr.MarkFailedCode(tr.ID, code, "boom")
		got, ok := srv.transferMgr.Get(tr.ID)
		if !ok || got.State != TransferStateFailed || got.ErrorCode != code {
			t.Fatalf("setup: state=%q code=%q", got.State, got.ErrorCode)
		}
		return got
	}

	resume := func(t *testing.T, id string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/transfers/"+id+"/resume", nil)
		srv.mux.ServeHTTP(rec, req)
		return rec
	}

	t.Run("AGENT_GONE resumes", func(t *testing.T) {
		tr := makeFailed(t, TransferErrAgentGone)
		before := tr.Attempt
		rec := resume(t, tr.ID)
		if rec.Code != http.StatusOK {
			t.Fatalf("resume = %d body=%s", rec.Code, rec.Body.String())
		}
		var resp APIResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.OK {
			t.Fatalf("ok=false body=%s", rec.Body.String())
		}
		got, _ := srv.transferMgr.Get(tr.ID)
		if got.State != TransferStateActive || got.Attempt != before+1 {
			t.Fatalf("state=%q attempt=%d want active/%d", got.State, got.Attempt, before+1)
		}
		if got.ErrorCode != "" || got.Error != "" {
			t.Fatalf("error not cleared: code=%q err=%q", got.ErrorCode, got.Error)
		}
	})

	t.Run("non-retryable failed codes stay failed with 409", func(t *testing.T) {
		for _, code := range []string{TransferErrPartDiverged, TransferErrSHAMismatch, TransferErrSourceChanged} {
			tr := makeFailed(t, code)
			before := tr.Attempt
			rec := resume(t, tr.ID)
			if rec.Code != http.StatusConflict {
				t.Fatalf("%s resume = %d body=%s", code, rec.Code, rec.Body.String())
			}
			var resp APIResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.OK || resp.Error == nil || resp.Error.Message == "" {
				t.Fatalf("%s error shape = %+v body=%s", code, resp, rec.Body.String())
			}
			got, _ := srv.transferMgr.Get(tr.ID)
			if got.State != TransferStateFailed || got.ErrorCode != code || got.Attempt != before {
				t.Fatalf("%s after resume: state=%q code=%q attempt=%d want failed/%s/%d",
					code, got.State, got.ErrorCode, got.Attempt, code, before)
			}
		}
	})
}
