package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log"
	_ "modernc.org/sqlite"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	maxPendingApprovals = 1000
	maxOutboxAttempts   = 10
)

type args struct {
	Ticket  string `json:"ticket_id"`
	Message string `json:"message"`
}
type identity struct{ Tenant, User string }
type binding struct {
	Version                  int
	Actor                    identity
	Server, Tool, Definition string
	Args                     args
	Recipient                string
	TicketVersion            int
}
type store struct {
	*sql.DB
	desk      *sql.DB
	endpoint  *httptest.Server
	key       string
	remoteURL string
	noRetry   bool
}

func (s store) Close() {
	if s.endpoint != nil {
		s.endpoint.Close()
	}
	if s.desk != nil {
		_ = s.desk.Close()
	}
	if s.DB != nil {
		_ = s.DB.Close()
	}
}

func open(path string) (store, error) {
	return openStore(path, "", "")
}

func openStore(path, remoteURL, key string) (store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return store{}, err
	}
	db.SetMaxOpenConns(1)
	deskPath := path + ".desk.db"
	if path == ":memory:" {
		deskPath = path
	}
	var desk *sql.DB
	if remoteURL == "" {
		desk, err = openDesk(deskPath)
		if err != nil {
			_ = db.Close()
			return store{}, err
		}
	}
	_, err = db.Exec(`PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS approvals(id TEXT PRIMARY KEY,payload TEXT,digest TEXT,state TEXT,expires INTEGER);
 CREATE INDEX IF NOT EXISTS idx_approvals_state ON approvals(state);
 CREATE TABLE IF NOT EXISTS outbox(id TEXT PRIMARY KEY,attempts INTEGER NOT NULL DEFAULT 0,next_retry INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS decisions(id TEXT,state TEXT,at INTEGER);
 CREATE TRIGGER IF NOT EXISTS created AFTER INSERT ON approvals BEGIN INSERT INTO decisions VALUES(new.id,new.state,unixepoch()); END;
 CREATE TRIGGER IF NOT EXISTS transitioned AFTER UPDATE OF state ON approvals BEGIN INSERT INTO decisions VALUES(new.id,new.state,unixepoch()); END;`)
	if err != nil {
		if desk != nil {
			_ = desk.Close()
		}
		_ = db.Close()
		return store{}, err
	}
	for _, column := range []string{"attempts", "next_retry"} {
		var exists int
		if err = db.QueryRow("SELECT count(*) FROM pragma_table_info('outbox') WHERE name=?", column).Scan(&exists); err == nil && exists == 0 {
			_, err = db.Exec("ALTER TABLE outbox ADD COLUMN " + column + " INTEGER NOT NULL DEFAULT 0")
		}
		if err != nil {
			if desk != nil {
				desk.Close()
			}
			db.Close()
			return store{}, err
		}
	}
	s := store{DB: db, desk: desk, key: key, remoteURL: remoteURL}
	if remoteURL == "" {
		s.key = rand.Text()
		s.endpoint = httptest.NewServer(s.receiver())
	}
	return s, nil
}
func canonical(x any) (string, string, error) {
	b, err := json.Marshal(x)
	if err != nil {
		return "", "", err
	}
	v := jsontext.Value(b)
	if err = v.Canonicalize(); err != nil {
		return "", "", err
	}
	return string(v), fmt.Sprintf("%x", sha256.Sum256(v)), nil
}
func parse(raw []byte, write bool) (args, error) {
	var a args
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &a, json.RejectUnknownMembers(true)) != nil {
		return a, errors.New("invalid arguments")
	}
	n, err := strconv.ParseUint(a.Ticket, 10, 53)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != a.Ticket || write != (fields["message"] != nil) || write && a.Message == "" {
		return a, errors.New("invalid fields")
	}
	return a, nil
}
func crash(point string) {
	if testing.Testing() && os.Getenv("CALLFENCE_CRASH_AT") == point {
		os.Exit(86)
	}
}
func (s store) load(id string) (binding, string, int64, error) {
	var b binding
	var payload, digest, state string
	var expiry int64
	err := s.QueryRow("SELECT payload,digest,state,expires FROM approvals WHERE id=?", id).Scan(&payload, &digest, &state, &expiry)
	if err != nil {
		return b, "", 0, err
	}
	if err = json.Unmarshal([]byte(payload), &b); err != nil {
		return b, "", 0, err
	}
	_, hash, err := canonical(b)
	if err != nil || hash != digest {
		return b, "", 0, errors.New("binding integrity failure")
	}
	return b, state, expiry, nil
}
func (s store) call(u identity, raw []byte, write bool, id string) (string, error) {
	return s.callContext(context.Background(), u, raw, write, id)
}
func (s store) callContext(ctx context.Context, u identity, raw []byte, write bool, id string) (string, error) {
	a, err := parse(raw, write)
	if err != nil {
		return "", err
	}
	if err = s.Ping(); err != nil {
		log.Println("approval store:", err)
		return "", errors.New("store unavailable")
	}
	var old binding
	if id != "" {
		var state string
		old, state, _, err = s.load(id)
		if err != nil || old.Actor != u {
			return "", errors.New("unavailable")
		}
		if state != "approved" && state != "pending" {
			return state, nil
		}
	}
	b := binding{Version: 1, Actor: u, Server: "helpdesk", Tool: "post_reply", Args: a}
	if s.remoteURL != "" {
		b.Server = s.remoteURL
	}
	if err = s.remoteContext(ctx, &b, ""); err != nil {
		return "", err
	}
	if !write {
		return fmt.Sprintf("ticket %s version %d", a.Ticket, b.TicketVersion), nil
	}
	payload, digest, err := canonical(b)
	if err != nil {
		return "", err
	}
	if id == "" {
		var pendingCount int
		if err = s.QueryRow("SELECT count(*) FROM approvals WHERE state='pending' AND expires>unixepoch()").Scan(&pendingCount); err != nil {
			return "", err
		}
		if pendingCount >= maxPendingApprovals {
			return "", errors.New("too many pending approvals")
		}
		id = rand.Text()
		_, err = s.Exec("INSERT INTO approvals VALUES(?,?,?,'pending',unixepoch()+600)", id, payload, digest)
		return "approval_required " + id, err
	}
	if old != b {
		var fields []string
		for _, v := range []struct {
			name    string
			changed bool
		}{{"ticket_id", old.Args.Ticket != a.Ticket}, {"message", old.Args.Message != a.Message}, {"recipient", old.Recipient != b.Recipient}, {"ticket_version", old.TicketVersion != b.TicketVersion}, {"tool_definition", old.Definition != b.Definition}} {
			if v.changed {
				fields = append(fields, v.name)
			}
		}
		return "", errors.New("changed: " + strings.Join(fields, ", "))
	}
	tx, err := s.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	r, err := tx.Exec("UPDATE approvals SET state='queued' WHERE id=? AND digest=? AND state='approved' AND expires>unixepoch()", id, digest)
	if err != nil {
		return "", err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return "", errors.New("not approved or expired")
	}
	if _, err = tx.Exec("INSERT INTO outbox(id,attempts,next_retry) VALUES(?,0,0)", id); err != nil {
		return "", err
	}
	crash("before_commit")
	if err = tx.Commit(); err != nil {
		return "", err
	}
	crash("after_commit")
	return "claimed", nil
}
func (s store) transitionPending(id, next, digest string) error {
	query := "UPDATE approvals SET state=? WHERE id=? AND state='pending' AND expires>unixepoch()"
	args := []any{next, id}
	if digest != "" {
		query += " AND digest=?"
		args = append(args, digest)
	}
	r, err := s.Exec(query, args...)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return errors.New("not pending or expired")
	}
	return nil
}
func (s store) approve(id string) error { return s.transitionPending(id, "approved", "") }
func (s store) approveWithDigest(id, digest string) error {
	return s.transitionPending(id, "approved", digest)
}
func (s store) deny(id string) error { return s.transitionPending(id, "denied", "") }

// reconcile retries an uncertain operation with its original binding and key.
// Only use this with the idempotent CallFence receiver. It never grants a new approval.
func (s store) reconcile(id string) error {
	if s.noRetry {
		return errors.New("receiver does not support safe retry")
	}
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.Exec("UPDATE approvals SET state='sending' WHERE id=? AND state='uncertain'", id)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("not uncertain")
	}
	if _, err = tx.Exec("INSERT INTO outbox(id,attempts,next_retry) VALUES(?,0,0) ON CONFLICT(id) DO UPDATE SET attempts=0,next_retry=0", id); err != nil {
		return err
	}
	return tx.Commit()
}
func (s store) deliver(id string) error {
	b, state, _, err := s.load(id)
	if err != nil {
		return err
	}
	finish := func(next string) error {
		tx, err := s.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.Exec("UPDATE approvals SET state=? WHERE id=? AND state IN ('queued','sending')", next, id); err != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM outbox WHERE id=?", id); err != nil {
			return err
		}
		return tx.Commit()
	}
	switch state {
	case "sending":
		if s.noRetry {
			return finish("uncertain")
		}
	case "queued":
		fresh := b
		if err = s.remote(&fresh, ""); err != nil {
			if errors.Is(err, errRejected) {
				return finish("failed")
			}
			return err
		}
		if fresh != b {
			return finish("failed")
		}
		r, err := s.Exec("UPDATE approvals SET state='sending' WHERE id=? AND state='queued'", id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n != 1 {
			return errors.New("lost claim")
		}
	default:
		return errors.New("not queued")
	}
	if err = s.remote(&b, id); err != nil {
		if errors.Is(err, errRejected) {
			return finish("failed")
		}
		if errors.Is(err, errDrift) {
			return finish("uncertain")
		}
		return err
	}
	crash("after_send")
	return finish("delivered")
}
func (s store) processOutbox() {
	rows, err := s.Query("SELECT id, attempts FROM outbox JOIN approvals USING(id) WHERE state IN ('queued','sending') AND next_retry<=unixepoch()")
	if err != nil {
		log.Println(err)
		return
	}
	type item struct {
		id       string
		attempts int
	}
	var items []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.attempts) == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		if err = s.deliver(it.id); err != nil {
			log.Println(it.id, err)
			nextAttempts := it.attempts + 1
			if nextAttempts >= maxOutboxAttempts {
				_, state, _, loadErr := s.load(it.id)
				terminal := "uncertain"
				if loadErr == nil && state == "queued" {
					terminal = "failed"
				}
				tx, txErr := s.Begin()
				if txErr != nil {
					log.Println("retry terminal transaction:", txErr)
					continue
				}
				if _, txErr = tx.Exec("UPDATE approvals SET state=? WHERE id=? AND state IN ('queued','sending')", terminal, it.id); txErr == nil {
					_, txErr = tx.Exec("DELETE FROM outbox WHERE id=?", it.id)
				}
				if txErr != nil {
					_ = tx.Rollback()
					log.Println("retry terminal update:", txErr)
				} else if txErr = tx.Commit(); txErr != nil {
					log.Println("retry terminal commit:", txErr)
				}
				continue
			}
			delay := min(60, 1<<it.attempts)
			_, _ = s.Exec("UPDATE outbox SET attempts=?, next_retry=unixepoch()+? WHERE id=?", nextAttempts, delay, it.id)
		}
	}
}
func (s store) worker(stop <-chan struct{}) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			s.processOutbox()
		}
	}
}
