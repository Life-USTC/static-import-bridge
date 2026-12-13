package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/Life-USTC/static-import-bridge/internal/bridge"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "update" {
		log.Fatal("usage: static-import-bridge update")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := bridge.Update(bridge.DockerCLI(ctx)); err != nil {
		log.Fatal(err)
	}
}
