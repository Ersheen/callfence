package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"time"
)

var errRejected = errors.New("not found or stale")
var errDrift = errors.New("definition changed during send")

type request struct {
	Tenant, Ticket, Message, Recipient, Key string
	Version                                 int
}
type ticket struct {
	Recipient string
	Version   int
}

func openDesk(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS replies(id TEXT PRIMARY KEY,ticket TEXT,recipient TEXT,message TEXT);
 CREATE TABLE IF NOT EXISTS tickets(id TEXT PRIMARY KEY,tenant TEXT,recipient TEXT,version INTEGER);
 INSERT OR IGNORE INTO tickets VALUES('41','A','alice@example.invalid',1),('42','A','bob@example.invalid',1),('77','B','eve@example.invalid',1);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (s store) execute(p request, write bool) (string, error) {
	tx, err := s.desk.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if write {
		if p.Key == "" {
			return "", errRejected
		}
		var ticketID, recipient, message, tenant string
		err = tx.QueryRow("SELECT r.ticket,r.recipient,r.message,t.tenant FROM replies r JOIN tickets t ON t.id=r.ticket WHERE r.id=?", p.Key).Scan(&ticketID, &recipient, &message, &tenant)
		if err == nil {
			if p.Ticket != ticketID || p.Recipient != recipient || p.Message != message || p.Tenant != tenant {
				return "", errRejected
			}
			return "ok", nil
		}
		if err != sql.ErrNoRows {
			return "", err
		}
	}
	var t ticket
	err = tx.QueryRow("SELECT recipient,version FROM tickets WHERE tenant=? AND id=?", p.Tenant, p.Ticket).Scan(&t.Recipient, &t.Version)
	if err == sql.ErrNoRows {
		return "", errRejected
	}
	if err != nil {
		return "", err
	}
	if !write {
		b, e := json.Marshal(t)
		return string(b), e
	}
	if p.Version != t.Version || p.Recipient != t.Recipient {
		return "", errRejected
	}
	if _, err = tx.Exec("INSERT INTO replies VALUES(?,?,?,?)", p.Key, p.Ticket, p.Recipient, p.Message); err != nil {
		return "", err
	}
	if _, err = tx.Exec("UPDATE tickets SET version=version+1 WHERE id=?", p.Ticket); err != nil {
		return "", err
	}
	return "ok", tx.Commit()
}
func (s store) receiver() http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: "helpdesk", Version: "1"}, nil)
	for _, t := range []*mcp.Tool{tool("read_ticket", "Tenant", "Ticket"), tool("post_reply", "Tenant", "Ticket", "Message", "Recipient", "Key", "Version")} {
		if t.Name == "post_reply" {
			t.InputSchema.(map[string]any)["properties"].(map[string]any)["Version"] = map[string]string{"type": "integer"}
		}
		srv.AddTool(t, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var p request
			if err := json.Unmarshal(r.Params.Arguments, &p, json.RejectUnknownMembers(true)); err != nil {
				return nil, err
			}
			msg, err := s.execute(p, t.Name == "post_reply")
			if err != nil && !errors.Is(err, errRejected) {
				return nil, err
			}
			return &mcp.CallToolResult{IsError: err != nil, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, nil
		})
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.key)) != 1 {
			w.WriteHeader(401)
			return
		}
		h.ServeHTTP(w, r)
	})
}
func (s store) remote(b *binding, id string) error {
	return s.remoteContext(context.Background(), b, id)
}
func (s store) remoteContext(parent context.Context, b *binding, id string) error {
	expectedServer := "helpdesk"
	if s.remoteURL != "" {
		expectedServer = s.remoteURL
	}
	if b.Server != expectedServer {
		return errDrift
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	c := mcp.NewClient(&mcp.Implementation{Name: "gateway", Version: "1"}, nil)
	endpoint := s.remoteURL
	if endpoint == "" && s.endpoint != nil {
		endpoint = s.endpoint.URL
	}
	cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: bearer(s.key), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil)
	if err != nil {
		return err
	}
	defer cs.Close()
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		return err
	}
	var hash string
	for _, t := range list.Tools {
		if t.Name == "post_reply" {
			_, hash, err = canonical(t)
			if err != nil {
				return err
			}
		}
	}
	if hash == "" {
		return errDrift
	}
	var input any = map[string]string{"Tenant": b.Actor.Tenant, "Ticket": b.Args.Ticket}
	name := "read_ticket"
	if id != "" {
		if hash != b.Definition {
			return errDrift
		}
		name = "post_reply"
		input = request{b.Actor.Tenant, b.Args.Ticket, b.Args.Message, b.Recipient, id, b.TicketVersion}
	}
	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
	if err != nil {
		return err
	}
	if r.IsError {
		return errRejected
	}
	if len(r.Content) != 1 {
		return errors.New("missing response")
	}
	msg, ok := r.Content[0].(*mcp.TextContent)
	if !ok {
		return errors.New("unexpected response")
	}
	if id != "" {
		if msg.Text != "ok" {
			return errors.New("unconfirmed")
		}
		return nil
	}
	var t ticket
	if err = json.Unmarshal([]byte(msg.Text), &t); err != nil {
		return err
	}
	b.Recipient = t.Recipient
	b.TicketVersion = t.Version
	b.Definition = hash
	return nil
}
