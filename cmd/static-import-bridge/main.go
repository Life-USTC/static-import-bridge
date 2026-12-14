package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/bridge"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	err := run(ctx, os.Args[1:])
	cancel()
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Print(err)
		os.Exit(1)
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func run(ctx context.Context, args []string) error {
	const usage = "usage: static-import-bridge webhook|worker|healthcheck|load|load-manifest|review-rooms|update"
	if len(args) > 0 && args[0] == "review-rooms" {
		return reviewRoomsCommand(ctx, args[1:])
	}
	if len(args) != 1 {
		return errors.New(usage)
	}
	switch mode := args[0]; mode {
	case "update":
		return bridge.Update(bridge.DockerCLI(ctx))
	case "healthcheck":
		return healthcheck(ctx)
	case "webhook":
		secret := os.Getenv("STATIC_IMPORT_WEBHOOK_SECRET")
		if secret == "" {
			return errors.New("STATIC_IMPORT_WEBHOOK_SECRET required")
		}
		queue, err := openQueue()
		if err != nil {
			return err
		}
		defer queue.Close()
		handler := bridge.Webhook(queue, secret, env("STATIC_IMPORT_ALLOWED_HOST", "static.life-ustc.tiankaima.dev"))
		return serve(ctx, handler)
	case "worker", "load", "load-manifest":
		return importCommand(ctx, mode)
	default:
		return errors.New(usage)
	}
}

func openQueue() (*bridge.Queue, error) {
	q, err := bridge.OpenQueue(env("STATIC_IMPORT_QUEUE_DIR", "/data"))
	if err != nil {
		return nil, errors.New("delivery queue unavailable")
	}
	return q, nil
}

func healthcheck(ctx context.Context) error {
	client := http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:8787/healthz", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(req)
	if err != nil {
		return errors.New("webhook unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("webhook health check returned HTTP %d", response.StatusCode)
	}
	return nil
}

func serve(ctx context.Context, handler http.Handler) error {
	server := http.Server{Addr: ":8787", Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	stopped := make(chan error, 1)
	go func() { stopped <- server.ListenAndServe() }()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(drain)
	}
}
