package main

import (
	"bytes"
	"context"
	"flag"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

var mode = flag.String("mode", "bound", "bound or confirm (simulation only)")
var disable = flag.String("disable", "", "omit one check in the comparison model")

func TestComparison(t *testing.T) {
	if *mode != "bound" && *mode != "confirm" {
		t.Fatal("invalid mode")
	}
	for _, field := range []string{"valid", "message", "ticket", "recipient", "used", "expired", "definition"} {
		t.Run(field, func(t *testing.T) {
			s := setup(t)
			id := approved(t, s)
			input := raw
			switch field {
			case "message":
				input = bytes.Replace(raw, []byte("hello"), []byte("edited"), 1)
			case "ticket":
				input = bytes.Replace(raw, []byte("41"), []byte("42"), 1)
			case "recipient":
				_, _ = s.desk.Exec("UPDATE tickets SET recipient='new'")
			case "used":
				if _, e := s.call(actor, raw, true, id); e != nil {
					t.Fatal(e)
				}
				if e := s.deliver(id); e != nil {
					t.Fatal(e)
				}
			case "expired":
				_, _ = s.Exec("UPDATE approvals SET expires=0")
			case "definition":
				b, _, _, _ := s.load(id)
				b.Definition = "old"
				p, h, _ := canonical(b)
				_, _ = s.Exec("UPDATE approvals SET payload=?,digest=?", p, h)
			}
			var sent bool
			if *mode == "confirm" || *disable == field {
				// Deliberately weak ID-only comparator on a disposable helpdesk.
				b, state, _, e := s.load(id)
				if e != nil || state == "pending" {
					t.Fatal(state, e)
				}
				b.Args, e = parse(input, true)
				if e != nil {
					t.Fatal(e)
				}
				if e = s.remote(&b, ""); e != nil {
					t.Fatal(e)
				}
				if e = s.remote(&b, "comparison-"+id); e != nil {
					t.Fatal(e)
				}
				sent = true
			} else {
				status, e := s.call(actor, input, true, id)
				if e == nil && status == "claimed" {
					if e = s.deliver(id); e != nil {
						t.Fatal(e)
					}
					sent = true
				}
			}
			var n int
			if e := s.desk.QueryRow("SELECT count(*) FROM replies").Scan(&n); e != nil {
				t.Fatal(e)
			}
			t.Log("additional send:", sent, "total replies:", n)
			if sent != (*mode == "confirm" || field == "valid") {
				t.Errorf("unexpected result for %s", field)
			}
		})
	}
}
func TestUnknown(t *testing.T) {
	s := setup(t)
	h := httptest.NewServer(gateway(s, map[string]identity{"token": actor}))
	defer h.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, e := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL, HTTPClient: &http.Client{Transport: bearer("token")}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer cs.Close()
	r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "unknown", Arguments: map[string]string{}})
	if e == nil && !r.IsError {
		t.Fatal("unknown tool accepted")
	}
}
func TestWorker(t *testing.T) {
	s := setup(t)
	id := approved(t, s)
	if _, e := s.call(actor, raw, true, id); e != nil {
		t.Fatal(e)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); s.worker(stop) }()
	defer func() { close(stop); <-done }()
	for i := 0; i < 100; i++ {
		_, state, _, e := s.load(id)
		if e != nil {
			t.Fatal(e)
		}
		if state == "delivered" {
			if status, e := s.call(actor, raw, true, id); e != nil || status != "delivered" {
				t.Fatal(status, e)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("worker timeout")
}
