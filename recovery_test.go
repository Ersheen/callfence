package main

import (
	"context"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

var actor = identity{"A", "tester"}
var raw = []byte(`{"ticket_id":"41","message":"hello"}`)

func pending(t *testing.T, s store) string {
	t.Helper()
	msg, e := s.call(actor, raw, true, "")
	if e != nil {
		t.Fatal(e)
	}
	return strings.TrimPrefix(msg, "approval_required ")
}
func approved(t *testing.T, s store) string {
	t.Helper()
	id := pending(t, s)
	if e := s.approve(id); e != nil {
		t.Fatal(e)
	}
	return id
}
func TestCrash(t *testing.T) {
	if path := os.Getenv("CF_CHILD_PATH"); path != "" {
		s, e := open(path)
		if e != nil {
			t.Fatal(e)
		}
		id := os.Getenv("CF_CHILD_ID")
		if _, e = s.call(actor, raw, true, id); e != nil {
			t.Fatal(e)
		}
		if e = s.deliver(id); e != nil {
			t.Fatal(e)
		}
		t.Fatal("crash not triggered")
	}
	for _, tc := range []struct {
		point, state string
		unsafe       bool
	}{{"before_commit", "approved", false}, {"after_commit", "queued", false}, {"after_send", "sending", false}, {"after_send", "sending", true}} {
		t.Run(tc.point, func(t *testing.T) {
			path := t.TempDir() + "/gateway.db"
			s, e := open(path)
			if e != nil {
				t.Fatal(e)
			}
			id := approved(t, s)
			s.Close()
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrash$")
			cmd.Env = append(os.Environ(), "CF_CHILD_PATH="+path, "CF_CHILD_ID="+id, "CALLFENCE_CRASH_AT="+tc.point)
			out, e := cmd.CombinedOutput()
			if e == nil || cmd.ProcessState.ExitCode() != 86 {
				t.Fatalf("%v %s", e, out)
			}
			s, e = open(path)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			_, state, _, e := s.load(id)
			if e != nil || state != tc.state {
				t.Fatal(state, e)
			}
			if state == "approved" {
				if _, e = s.call(actor, raw, true, id); e != nil {
					t.Fatal(e)
				}
			}
			s.noRetry = tc.unsafe
			if e = s.deliver(id); e != nil {
				t.Fatal(e)
			}
			want := "delivered"
			if tc.unsafe {
				want = "uncertain"
			}
			_, state, _, e = s.load(id)
			if e != nil || state != want {
				t.Fatal(state, e)
			}
			var n int
			if e = s.desk.QueryRow("SELECT count(*) FROM replies").Scan(&n); e != nil || n != 1 {
				t.Fatal(n, e)
			}
		})
	}
}
func TestReview(t *testing.T) {
	s := setup(t)
	msg, e := s.call(actor, []byte(`{"ticket_id":"41","message":"x\u202e\u001b"}`), true, "")
	if e != nil {
		t.Fatal(e)
	}
	id := strings.TrimPrefix(msg, "approval_required ")
	h := api(s, "client", "review")
	for _, tc := range []struct {
		method, key string
		code        int
	}{{"POST", "client", 403}, {"GET", "review", 200}, {"POST", "review", 200}, {"POST", "review", 409}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, "/review/"+id, nil)
		r.Header.Set("Authorization", "Bearer "+tc.key)
		h.ServeHTTP(w, r)
		if w.Code != tc.code || strings.ContainsAny(w.Body.String(), "\u202e\x1b") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"params":{"arguments":{"message":"a","message":"b"}}}`))
	r.Header.Set("Authorization", "Bearer client")
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
}
func TestChanges(t *testing.T) {
	for _, field := range []string{"ticket_id", "recipient", "ticket_version", "tool_definition", "expired", "store", "queued"} {
		t.Run(field, func(t *testing.T) {
			s := setup(t)
			id := approved(t, s)
			data := raw
			switch field {
			case "ticket_id":
				data = []byte(`{"ticket_id":"42","message":"hello"}`)
			case "recipient":
				_, _ = s.desk.Exec("UPDATE tickets SET recipient='new'")
			case "ticket_version":
				_, _ = s.desk.Exec("UPDATE tickets SET version=2")
			case "expired":
				_, _ = s.Exec("UPDATE approvals SET expires=0")
			case "store":
				s.DB.Close()
			case "tool_definition":
				b, _, _, _ := s.load(id)
				b.Definition = "previous"
				p, h, _ := canonical(b)
				_, _ = s.Exec("UPDATE approvals SET payload=?,digest=?", p, h)
			case "queued":
				if _, e := s.call(actor, raw, true, id); e != nil {
					t.Fatal(e)
				}
				_, _ = s.desk.Exec("UPDATE tickets SET version=2")
				if e := s.deliver(id); e != nil {
					t.Fatal(e)
				}
				_, state, _, _ := s.load(id)
				if state != "failed" {
					t.Fatal(state)
				}
				return
			}
			_, e := s.call(actor, data, true, id)
			if e == nil || field != "expired" && field != "store" && !strings.Contains(e.Error(), field) {
				t.Fatal(e)
			}
		})
	}
}
func TestLatency(t *testing.T) {
	s := setup(t)
	d := []time.Duration{}
	for range 100 {
		id := approved(t, s)
		start := time.Now()
		if _, e := s.call(actor, raw, true, id); e != nil {
			t.Fatal(e)
		}
		d = append(d, time.Since(start))
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	fmt.Printf("%s/%s %d CPUs %s claim n=100 p50=%v p95=%v p99=%v\n", runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.Version(), d[49], d[94], d[98])
}
func TestIntegrityAndDrift(t *testing.T) {
	t.Run("tampered_digest", func(t *testing.T) {
		s := setup(t)
		id := pending(t, s)
		if _, e := s.Exec("UPDATE approvals SET digest='tampered' WHERE id=?", id); e != nil {
			t.Fatal(e)
		}
		if _, _, _, e := s.load(id); e == nil || !strings.Contains(e.Error(), "integrity") {
			t.Fatalf("expected integrity error, got %v", e)
		}
	})
	t.Run("drift_during_sending", func(t *testing.T) {
		s := setup(t)
		id := approved(t, s)
		if _, e := s.call(actor, raw, true, id); e != nil {
			t.Fatal(e)
		}
		// Force row into sending with a drifted definition hash so deliver hits errDrift.
		b, _, _, e := s.load(id)
		if e != nil {
			t.Fatal(e)
		}
		b.Definition = "drifted"
		p, h, e := canonical(b)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.Exec("UPDATE approvals SET payload=?,digest=?,state='sending' WHERE id=?", p, h, id); e != nil {
			t.Fatal(e)
		}
		if e = s.deliver(id); e != nil {
			t.Fatal(e)
		}
		_, state, _, e := s.load(id)
		if e != nil || state != "uncertain" {
			t.Fatalf("expected uncertain, got state=%q err=%v", state, e)
		}
	})
}
func TestReviewDenyAndEdgeCases(t *testing.T) {
	s := setup(t)
	id := pending(t, s)
	h := api(s, "client-token-24-characters", "review-token-24-characters")
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"PUT", "/review/" + id, 405},
		{"GET", "/review/missing-id", 404},
		{"POST", "/review/" + id + "?action=deny", 200},
		{"POST", "/review/" + id, 409},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Authorization", "Bearer review-token-24-characters")
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("%s %s: got %d, want %d (%s)", tc.method, tc.path, w.Code, tc.code, w.Body.String())
		}
	}
	_, state, _, e := s.load(id)
	if e != nil || state != "denied" {
		t.Fatalf("expected denied, got %q err=%v", state, e)
	}
	if msg, e := s.call(actor, raw, true, id); e != nil || msg != "denied" {
		t.Fatalf("expected denied status, got %q err=%v", msg, e)
	}

	// Non-string approvalId in _meta must be rejected without creating a new pending approval.
	var before int
	if e := s.QueryRow("SELECT count(*) FROM approvals").Scan(&before); e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, e := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer("client-token-24-characters")}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer cs.Close()
	res, e := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "post_reply",
		Arguments: map[string]string{"ticket_id": "41", "message": "hello"},
		Meta:      mcp.Meta{metaKey: 123},
	})
	if e != nil {
		t.Fatal(e)
	}
	if !res.IsError {
		t.Fatalf("expected IsError for non-string approvalId, got %+v", res)
	}
	var after int
	if e := s.QueryRow("SELECT count(*) FROM approvals").Scan(&after); e != nil {
		t.Fatal(e)
	}
	if after != before {
		t.Fatalf("expected no new approval row, before=%d after=%d", before, after)
	}
}
func TestOutboxRetryAndPrune(t *testing.T) {
	t.Run("pruned_on_delivery", func(t *testing.T) {
		s := setup(t)
		id := approved(t, s)
		if _, e := s.call(actor, raw, true, id); e != nil {
			t.Fatal(e)
		}
		s.processOutbox()
		var n int
		if e := s.QueryRow("SELECT count(*) FROM outbox WHERE id=?", id).Scan(&n); e != nil || n != 0 {
			t.Fatalf("expected outbox pruned, count=%d err=%v", n, e)
		}
	})
	t.Run("bounded_retry_exhaustion", func(t *testing.T) {
		s := setup(t)
		id := approved(t, s)
		if _, e := s.call(actor, raw, true, id); e != nil {
			t.Fatal(e)
		}
		// Simulate unreachable downstream receiver.
		s.endpoint.Close()
		s.processOutbox()
		var attempts int
		if e := s.QueryRow("SELECT attempts FROM outbox WHERE id=?", id).Scan(&attempts); e != nil || attempts != 1 {
			t.Fatalf("expected attempts=1, got %d err=%v", attempts, e)
		}
		// Advance to final attempt and make it due immediately.
		if _, e := s.Exec("UPDATE outbox SET attempts=?, next_retry=0 WHERE id=?", maxOutboxAttempts-1, id); e != nil {
			t.Fatal(e)
		}
		s.processOutbox()
		_, state, _, e := s.load(id)
		if e != nil || state != "failed" {
			t.Fatalf("expected failed after retry budget exhausted, got state=%q err=%v", state, e)
		}
		var n int
		if e := s.QueryRow("SELECT count(*) FROM outbox WHERE id=?", id).Scan(&n); e != nil || n != 0 {
			t.Fatalf("expected outbox pruned after exhaustion, count=%d err=%v", n, e)
		}
	})
}
func TestDigestPinning(t *testing.T) {
	s := setup(t)
	id := pending(t, s)
	b, _, _, e := s.load(id)
	if e != nil {
		t.Fatal(e)
	}
	_, digest, e := canonical(b)
	if e != nil {
		t.Fatal(e)
	}
	h := api(s, "client-token-24-characters", "review-token-24-characters")
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/review/"+id+"?digest=bad", nil)
	r.Header.Set("Authorization", "Bearer review-token-24-characters")
	h.ServeHTTP(w, r)
	if w.Code != 409 {
		t.Fatalf("expected 409 on digest mismatch, got %d", w.Code)
	}
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/review/"+id+"?digest="+digest, nil)
	r.Header.Set("Authorization", "Bearer review-token-24-characters")
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("expected 200 on matching digest, got %d", w.Code)
	}
}
