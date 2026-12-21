// Package main is the entry point for the Integration Aggregator service.
//
// It wires together the OpenBao client, in-memory stores, async worker, and
// HTTP server based on configuration read from environment variables.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Rizwank123/integration-aggregator-takehome/internal/aggregator"
	"github.com/Rizwank123/integration-aggregator-takehome/internal/server"
)

func main() {
	var (
		addr         = flag.String("addr", ":8080", "HTTP listen address")
		openbaoURL   = flag.String("openbao-url", env("OPENBAO_URL", "http://localhost:8200"), "OpenBao base URL")
		openbaoMount = flag.String("openbao-mount", env("OPENBAO_MOUNT", "oauth2"), "OpenBao oauthapp plugin mount path")
		openbaoToken = flag.String("openbao-token", env("OPENBAO_TOKEN", ""), "OpenBao token")
		redirectURL  = flag.String("redirect-url", env("REDIRECT_URL", ""), "OAuth redirect/callback URL")
		scopesFlag   = flag.String("scopes", env("SCOPES", ""), "comma-separated OAuth scopes")
	)
	flag.Parse()

	var scopes []string
	if *scopesFlag != "" {
		for _, s := range splitScopes(*scopesFlag) {
			if s != "" {
				scopes = append(scopes, s)
			}
		}
	}

	cfg := aggregator.Config{
		OpenBaoURL:   *openbaoURL,
		OpenBaoMount: *openbaoMount,
		OpenBaoToken: *openbaoToken,
		RedirectURL:  *redirectURL,
		Scopes:       scopes,
	}

	service := aggregator.New(cfg)
	handler := server.New(service)

	mux := http.NewServeMux()
	handler.Routes(mux)

	srv := server.NewServer(*addr, mux)

	// Start server in a goroutine.
	go func() {
		log.Printf("integration-aggregator listening on %s", *addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server: %v", err)
		}
	}()

	// Wait for interrupt signal for graceful shutdown.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	log.Println("shutting down...")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
	log.Println("stopped")
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func splitScopes(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}
