package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const metaKey = "io.github.ersheen/approvalId"

func tool(name string, keys ...string) *mcp.Tool {
	props := map[string]any{}
	for _, k := range keys {
		props[k] = map[string]string{"type": "string"}
	}
	return &mcp.Tool{Name: name, Description: "Local helpdesk " + name, InputSchema: map[string]any{"type": "object", "properties": props, "additionalProperties": false, "required": keys}}
}
func postTool() *mcp.Tool { return tool("post_reply", "ticket_id", "message") }
func gateway(db store, tokens map[string]identity) http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: "callfence", Version: "0.1.0"}, nil)
	for _, t := range []*mcp.Tool{tool("read_ticket", "ticket_id"), postTool()} {
		srv.AddTool(t, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			u := auth.TokenInfoFromContext(ctx)
			if u == nil {
				return nil, errors.New("unauthorized")
			}
			var id string
			if rawID, ok := r.Params.Meta[metaKey]; ok {
				sID, ok := rawID.(string)
				if !ok {
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "invalid approvalId"}}}, nil
				}
				id = sID
			}
			msg, err := db.callContext(ctx, identity{u.Extra["tenant"].(string), u.UserID}, r.Params.Arguments, t.Name == "post_reply", id)
			if err != nil {
				msg = err.Error()
			}
			return &mcp.CallToolResult{IsError: err != nil, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, nil
		})
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	expiry := time.Now().Add(time.Hour)
	return auth.RequireBearerToken(func(_ context.Context, key string, _ *http.Request) (*auth.TokenInfo, error) {
		u, ok := tokens[key]
		if !ok {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{UserID: u.User, Expiration: expiry, Extra: map[string]any{"tenant": u.Tenant}}, nil
	}, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil || !jsontext.Value(body).IsValid() {
				http.Error(w, "invalid JSON", 400)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		h.ServeHTTP(w, r)
	}))
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}
func demo(db store) error {
	key := rand.Text()
	h := httptest.NewServer(gateway(db, map[string]identity{key: {"A", "demo"}}))
	defer h.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c := mcp.NewClient(&mcp.Implementation{Name: "demo", Version: "1"}, nil)
	s, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL, HTTPClient: &http.Client{Transport: bearer(key)}}, nil)
	if err != nil {
		return err
	}
	defer s.Close()
	invoke := func(p *mcp.CallToolParams) (string, error) {
		r, err := s.CallTool(ctx, p)
		if err != nil {
			return "", err
		}
		msg := r.Content[0].(*mcp.TextContent).Text
		fmt.Println(msg)
		if r.IsError {
			return "", errors.New(msg)
		}
		return msg, nil
	}
	if _, err = invoke(&mcp.CallToolParams{Name: "read_ticket", Arguments: map[string]string{"ticket_id": "41"}}); err != nil {
		return err
	}
	p := &mcp.CallToolParams{Name: "post_reply", Arguments: map[string]string{"ticket_id": "41", "message": "Demo reply"}}
	msg, err := invoke(p)
	if err != nil {
		return err
	}
	id := strings.TrimPrefix(msg, "approval_required ")
	// Only this disposable demo simulates the reviewer.
	if err = db.approve(id); err != nil {
		return err
	}
	p.Meta = mcp.Meta{metaKey: id}
	if _, err = invoke(p); err != nil {
		return err
	}
	if err = db.deliver(id); err != nil {
		return err
	}
	fmt.Println("delivered to local SQLite")
	return nil
}
func bearerMatch(header, token string) bool {
	if token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(header), []byte("Bearer "+token)) == 1
}
func api(s store, key, review string) http.Handler {
	return apiWithIdentityTenant(s, key, review, "A", "A")
}
func apiWithReviewerTenant(s store, key, review, reviewerTenant string) http.Handler {
	return apiWithIdentityTenant(s, key, review, "A", reviewerTenant)
}
func apiWithIdentityTenant(s store, key, review, requesterTenant, reviewerTenant string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", gateway(s, map[string]identity{key: {requesterTenant, "local"}}))
	mux.HandleFunc("/review/", func(w http.ResponseWriter, r *http.Request) {
		if review == "" || review == key || !bearerMatch(r.Header.Get("Authorization"), review) {
			w.WriteHeader(403)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/review/")
		b, state, expiry, err := s.load(id)
		if err != nil || b.Actor.Tenant != reviewerTenant {
			w.WriteHeader(404)
			return
		}
		if r.Method == "POST" {
			next := "approved"
			switch r.URL.Query().Get("action") {
			case "", "approve":
			case "deny":
				next = "denied"
			case "reconcile":
				next = "sending"
			default:
				w.WriteHeader(400)
				return
			}
			if next == "sending" {
				err = s.reconcile(id)
			} else if next == "denied" {
				err = s.deny(id)
			} else {
				err = s.approveWithDigest(id, r.URL.Query().Get("digest"))
			}
			if err != nil {
				w.WriteHeader(409)
				return
			}
			state = next
		} else if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		payload, digest, err := canonical(b)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, "%s expires %s\ndigest %s\n%s\n", state, time.Unix(expiry, 0).UTC(), digest, strconv.QuoteToASCII(payload))
	})
	return mux
}
func run() error {
	if len(os.Args) > 1 && os.Args[1] == "helpdesk" {
		return serveHelpdesk()
	}
	if len(os.Args) == 1 {
		db, err := open(":memory:")
		if err != nil {
			return err
		}
		defer db.Close()
		return demo(db)
	}
	review := os.Getenv("CALLFENCE_REVIEW_TOKEN")
	if len(review) < 24 {
		return errors.New("set CALLFENCE_REVIEW_TOKEN (24+ characters)")
	}
	const addr = "127.0.0.1:8141"
	if os.Args[1] == "serve" {
		key := os.Getenv("CALLFENCE_TOKEN")
		if len(key) < 24 || key == review {
			return errors.New("use distinct random requester and reviewer tokens (24+ characters)")
		}
		requesterTenant := os.Getenv("CALLFENCE_TENANT")
		if requesterTenant == "" {
			requesterTenant = "A"
		}
		reviewerTenant := os.Getenv("CALLFENCE_REVIEW_TENANT")
		if reviewerTenant == "" {
			reviewerTenant = "A"
		}
		if strings.TrimSpace(requesterTenant) == "" || strings.TrimSpace(reviewerTenant) == "" ||
			strings.ContainsAny(requesterTenant, "\r\n\x00") || strings.ContainsAny(reviewerTenant, "\r\n\x00") {
			return errors.New("tenant names must be non-empty single-line values")
		}
		endpoint, deskKey := os.Getenv("CALLFENCE_DESK_URL"), os.Getenv("CALLFENCE_DESK_TOKEN")
		if endpoint != "" {
			if err := validateDeskURL(endpoint); err != nil {
				return err
			}
			if len(deskKey) < 24 || deskKey == key || deskKey == review {
				return errors.New("use a distinct CALLFENCE_DESK_TOKEN (24+ characters)")
			}
		}
		db, err := openStore("local.db", endpoint, deskKey)
		if err != nil {
			return err
		}
		defer db.Close()
		stop := make(chan struct{})
		workerDone := make(chan struct{})
		defer func() { close(stop); <-workerDone }()
		go func() { defer close(workerDone); db.worker(stop) }()
		srv := http.Server{
			Addr:              addr,
			Handler:           apiWithIdentityTenant(db, key, review, requesterTenant, reviewerTenant),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       20 * time.Second,
			WriteTimeout:      20 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
		sigCtx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- srv.ListenAndServe() }()
		select {
		case err := <-errCh:
			return err
		case <-sigCtx.Done():
			shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer shutCancel()
			_ = srv.Shutdown(shutCtx)
			err := <-errCh
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
	}
	if (len(os.Args) == 3 || len(os.Args) == 4 && os.Args[1] == "approve") && (os.Args[1] == "show" || os.Args[1] == "approve" || os.Args[1] == "deny" || os.Args[1] == "reconcile") {
		method := "GET"
		suffix := ""
		if os.Args[1] == "approve" {
			method = "POST"
			if len(os.Args) == 4 {
				suffix = "?digest=" + url.QueryEscape(os.Args[3])
			}
		} else if os.Args[1] == "deny" {
			method = "POST"
			suffix = "?action=deny"
		} else if os.Args[1] == "reconcile" {
			method = "POST"
			suffix = "?action=reconcile"
		}
		req, err := http.NewRequest(method, "http://"+addr+"/review/"+url.PathEscape(os.Args[2])+suffix, nil)
		if err != nil {
			return err
		}
		c := http.Client{Transport: bearer(review), Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return errors.New(res.Status)
		}
		_, err = io.Copy(os.Stdout, res.Body)
		return err
	}
	return errors.New("usage: callfence [serve | helpdesk | show ID | approve ID [DIGEST] | deny ID | reconcile ID]")
}
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
