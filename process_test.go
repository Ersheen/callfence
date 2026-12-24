package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHelpdeskChild(t *testing.T) {
	dir := os.Getenv("CALLFENCE_TEST_CHILD")
	if dir == "" {
		return
	}
	db, err := openDesk(filepath.Join(dir, "desk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "address"), []byte("http://"+ln.Addr().String()), 0600); err != nil {
		t.Fatal(err)
	}
	s := store{desk: db, key: "child-test-only-token-123456"}
	if err = http.Serve(ln, s.receiver()); err != nil {
		t.Fatal(err)
	}
}

func TestIndependentReceiverLostResponse(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHelpdeskChild$")
	cmd.Env = append(os.Environ(), "CALLFENCE_TEST_CHILD="+dir)
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var address []byte
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		address, err = os.ReadFile(filepath.Join(dir, "address"))
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal("child failed to become ready:", err)
	}
	var dropped atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read", 500)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, string(address), bytes.NewReader(body))
		if err != nil {
			http.Error(w, "request", 500)
			return
		}
		req.Header = r.Header.Clone()
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, "backend", 502)
			return
		}
		defer res.Body.Close()
		payload, err := io.ReadAll(res.Body)
		if err != nil {
			http.Error(w, "response", 502)
			return
		}
		if bytes.Contains(body, []byte(`"tools/call"`)) && bytes.Contains(body, []byte(`"post_reply"`)) && dropped.CompareAndSwap(false, true) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(payload)
	}))
	defer proxy.Close()
	s, err := openStore(filepath.Join(dir, "gateway.db"), proxy.URL, "child-test-only-token-123456")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	raw := []byte(`{"ticket_id":"41","message":"one reply across processes"}`)
	reply, err := s.call(identity{"A", "local"}, raw, true, "")
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimPrefix(reply, "approval_required ")
	if err = s.approve(id); err != nil {
		t.Fatal(err)
	}
	if _, err = s.call(identity{"A", "local"}, raw, true, id); err != nil {
		t.Fatal(err)
	}
	if err = s.deliver(id); err == nil {
		t.Fatal("expected lost response")
	}
	if !dropped.Load() {
		t.Fatal("did not drop committed write response")
	}
	if err = s.deliver(id); err != nil {
		t.Fatal(err)
	}
	_, state, _, err := s.load(id)
	if err != nil || state != "delivered" {
		t.Fatalf("state=%s err=%v", state, err)
	}
	db, err := openDesk(filepath.Join(dir, "desk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err = db.QueryRow("SELECT count(*) FROM replies").Scan(&count); err != nil || count != 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}
