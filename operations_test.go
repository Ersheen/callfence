package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReconcileUncertainUsesOriginalKey(t *testing.T) {
	s, err := open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	raw := []byte(`{"ticket_id":"41","message":"hello"}`)
	id, err := s.call(identity{"A", "local"}, raw, true, "")
	id = strings.TrimPrefix(id, "approval_required ")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.approve(id); err != nil {
		t.Fatal(err)
	}
	if _, err = s.call(identity{"A", "local"}, raw, true, id); err != nil {
		t.Fatal(err)
	}
	b, _, _, _ := s.load(id)
	if err = s.remote(&b, id); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Exec("UPDATE approvals SET state='uncertain' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err = s.reconcile(id); err != nil {
		t.Fatal(err)
	}
	if err = s.deliver(id); err != nil {
		t.Fatal(err)
	}
	_, state, _, _ := s.load(id)
	if state != "delivered" {
		t.Fatal(state)
	}
	var n int
	if err = s.desk.QueryRow("SELECT count(*) FROM replies").Scan(&n); err != nil || n != 1 {
		t.Fatalf("replies=%d err=%v", n, err)
	}
	if err = s.reconcile(id); err == nil {
		t.Fatal("reconciled terminal delivery")
	}
}

func TestReceiverKeyCollision(t *testing.T) {
	s := setup(t)
	p := request{Tenant: "A", Ticket: "41", Message: "hello", Recipient: "alice@example.invalid", Key: "operation", Version: 1}
	if _, err := s.execute(p, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.execute(p, true); err != nil {
		t.Fatal("identical replay:", err)
	}
	for _, field := range []string{"tenant", "message", "ticket", "recipient"} {
		t.Run(field, func(t *testing.T) {
			other := p
			switch field {
			case "tenant":
				other.Tenant = "B"
			case "message":
				other.Message = "changed"
			case "ticket":
				other.Ticket = "42"
			case "recipient":
				other.Recipient = "changed"
			}
			if _, err := s.execute(other, true); err == nil {
				t.Fatal("accepted changed request under same key")
			}
		})
	}
}

func TestReviewActionValidation(t *testing.T) {
	s := setup(t)
	id := pending(t, s)
	h := api(s, "client-token-24-characters", "review-token-24-characters")
	r := httptest.NewRequest("POST", "/review/"+id+"?action=typo", nil)
	r.Header.Set("Authorization", "Bearer review-token-24-characters")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
	_, state, _, _ := s.load(id)
	if state != "pending" {
		t.Fatal(state)
	}
}

func TestDeskURLValidation(t *testing.T) {
	for _, s := range []string{"http://127.0.0.1:8142", "http://127.0.0.1:8142/"} {
		if err := validateDeskURL(s); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{"http://example.com:80", "http://localhost:80", "http://127.0.0.1", "http://user@127.0.0.1:80", "http://127.0.0.1:80/?token=x", "http://127.0.0.1:80/path", "https://127.0.0.1:80"} {
		if err := validateDeskURL(s); err == nil {
			t.Fatal("accepted", s)
		}
	}
}
