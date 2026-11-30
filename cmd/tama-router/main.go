package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tsulatsitamim/tama-router/internal/admin"
	"github.com/tsulatsitamim/tama-router/internal/auth"
	"github.com/tsulatsitamim/tama-router/internal/balancer"
	"github.com/tsulatsitamim/tama-router/internal/config"
	"github.com/tsulatsitamim/tama-router/internal/proxy"
	"github.com/tsulatsitamim/tama-router/internal/quota"
	"github.com/tsulatsitamim/tama-router/internal/routing"
	"github.com/tsulatsitamim/tama-router/internal/server"
	"github.com/tsulatsitamim/tama-router/internal/store"
)

func main() {
	cfg := config.Load()

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer st.Close()

	tokens := &auth.Manager{Store: st}
	routingCfg, err := routing.Load(st)
	if err != nil {
		log.Fatalf("load routing settings: %v", err)
	}
	bal := &balancer.Balancer{Store: st, Tokens: tokens, Routing: routingCfg}
	proxyHandler := &proxy.Handler{Store: st, Balancer: bal}
	router := &routing.Router{Config: routingCfg, AskSubscription: proxyHandler.AskClaude, HTTP: &http.Client{Timeout: 15 * time.Second}}
	proxyHandler.Router = router
	poller := &quota.Poller{Store: st, Refresher: tokens, Interval: 2 * time.Minute}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go poller.Run(ctx)

	srv := &server.Server{
		Admin: &admin.Handler{
			Store:      st,
			AdminToken: cfg.AdminToken,
			PublicURL:  cfg.PublicURL,
			Poller:     poller,
			Routing:    routingCfg,
			Router:     router,
			Balancer:   bal,
		},
		Proxy: proxyHandler,
	}

	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("tama-router listening on %s (admin UI at %s/)", cfg.ListenAddr, cfg.PublicURL)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	_ = httpServer.Shutdown(shutdownCtx)
}
