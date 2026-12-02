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

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
func run(ctx context.Context) error {
	if len(os.Args) != 2 {
		return fmt.Errorf("usage: static-import-bridge webhook|worker|update|healthcheck")
	}
	mode := os.Args[1]
	if mode == "update" {
		return bridge.Update(bridge.DockerCLI(ctx), "previous-images.json")
	}
	if mode == "healthcheck" {
		client := http.Client{Timeout: 3 * time.Second}
		response, err := client.Get("http://127.0.0.1:8787/healthz")
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			return errors.New("unhealthy webhook")
		}
		return nil
	}
	if mode != "worker" && mode != "webhook" {
		return fmt.Errorf("unknown mode %q", mode)
	}
	directory := env("STATIC_IMPORT_QUEUE_DIR", "/data")
	queue, err := bridge.OpenQueue(directory)
	if err != nil {
		return err
	}
	defer queue.Close()
	if mode == "worker" {
		manifest := os.Getenv("STATIC_SNAPSHOT_MANIFEST_URL")
		if manifest == "" {
			return errors.New("STATIC_SNAPSHOT_MANIFEST_URL required")
		}
		root, err := os.Getwd()
		if err != nil {
			return err
		}
		return (bridge.Worker{Queue: queue, Manifest: manifest, Import: bridge.NewImporter(root, directory, env("STATIC_SNAPSHOT_CACHE_DIR", "/cache"))}).Run(ctx)
	}
	secret := os.Getenv("STATIC_IMPORT_WEBHOOK_SECRET")
	if secret == "" {
		return errors.New("STATIC_IMPORT_WEBHOOK_SECRET required")
	}
	server := &http.Server{
		Addr:              ":8787",
		Handler:           bridge.Webhook(queue, secret, env("STATIC_IMPORT_ALLOWED_HOST", "static.life-ustc.tiankaima.dev")),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      35 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16384,
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	err = server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		<-drained
		return nil
	}
	return err
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if err := run(ctx); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
