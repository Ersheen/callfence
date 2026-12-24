package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func validateDeskURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("CALLFENCE_DESK_URL must be http://127.0.0.1:PORT/")
	}
	return nil
}

func serveHelpdesk() error {
	key := os.Getenv("CALLFENCE_DESK_TOKEN")
	if len(key) < 24 {
		return errors.New("set CALLFENCE_DESK_TOKEN (24+ characters)")
	}
	db, err := openDesk("helpdesk.db")
	if err != nil {
		return err
	}
	defer db.Close()
	s := store{desk: db, key: key}
	srv := &http.Server{Addr: "127.0.0.1:8142", Handler: s.receiver(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := srv.Shutdown(shutdown); err != nil {
			return err
		}
		err := <-done
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
