package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func setup(t *testing.T) store {
	t.Helper()
	s, err := open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func TestDemo(t *testing.T) {
	if err := demo(setup(t)); err != nil {
		t.Fatal(err)
	}
}
func TestNoBearer(t *testing.T) {
	w := httptest.NewRecorder()
	gateway(setup(t), nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}
func TestReviewerTenantScope(t *testing.T) {
	s := setup(t)
	msg, err := s.call(identity{"B", "b"}, []byte(`{"ticket_id":"77","message":"hello"}`), true, "")
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimPrefix(msg, "approval_required ")

	h := apiWithReviewerTenant(s, "client", "review", "B")
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/review/"+id, nil)
	r.Header.Set("Authorization", "Bearer review")
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("tenant B review got %d: %s", w.Code, w.Body.String())
	}

	msg, err = s.call(identity{"A", "a"}, []byte(`{"ticket_id":"41","message":"hello"}`), true, "")
	if err != nil {
		t.Fatal(err)
	}
	id = strings.TrimPrefix(msg, "approval_required ")
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/review/"+id, nil)
	r.Header.Set("Authorization", "Bearer review")
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("tenant mismatch got %d, want 404", w.Code)
	}
}
func TestClaim(t *testing.T) {
	s := setup(t)
	a := identity{"A", "a"}
	raw := []byte(`{"ticket_id":"41","message":"original"}`)
	for _, write := range []bool{true, false} {
		if _, err := s.call(identity{"B", "b"}, raw, write, ""); err == nil {
			t.Fatal("tenant leak")
		}
	}
	if _, err := s.call(identity{"B", "b"}, []byte(`{"ticket_id":"41"}`), false, ""); err == nil {
		t.Fatal("tenant read")
	}
	msg, err := s.call(a, raw, true, "")
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimPrefix(msg, "approval_required ")
	if _, err = s.call(a, raw, true, id); err == nil {
		t.Fatal("pending")
	}
	if err = s.approve(id); err != nil {
		t.Fatal(err)
	}
	if _, err = s.call(identity{"A", "b"}, raw, true, id); err == nil {
		t.Fatal("requester")
	}
	if _, err = s.call(a, []byte(`{"ticket_id":"41","message":"edited"}`), true, id); err == nil {
		t.Fatal("edit")
	}
	var wg sync.WaitGroup
	var wins atomic.Int32
	for range 50 {
		wg.Go(func() {
			if msg, err := s.call(a, []byte(`{"message":"original","ticket_id":"41"}`), true, id); err == nil && msg == "claimed" {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal(wins.Load())
	}
	if err = s.deliver(id); err != nil {
		t.Fatal(err)
	}
	if s.deliver(id) == nil {
		t.Fatal("duplicate delivery")
	}
	var n int
	if err = s.desk.QueryRow("select count(*) from replies").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
func TestInvalid(t *testing.T) {
	for _, raw := range []string{`{"ticket_id":"41","ticket_id":"42"}`, `{"ticket_id":"9007199254740992"}`, `{"ticket_id":"41","x":0}`, `{"ticket_id":41}`} {
		if _, err := parse([]byte(raw), false); err == nil {
			t.Fatal(raw)
		}
	}
}
func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"ticket_id":"41","message":"ok"}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if a, err := parse(b, true); err == nil && (a.Ticket == "" || a.Message == "") {
			t.Fatal(a)
		}
	})
}
