package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/cwrau/aoe-plugin-wakeup/internal/jsonrpc"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := jsonrpc.NewConn(os.Stdout)
	app := wire(conn, Options{Getenv: os.Getenv, Logger: logger})
	go app.Run(ctx)

	if err := conn.Serve(ctx, os.Stdin); err != nil {
		logger.Error("read stdin", "error", err)
		os.Exit(1)
	}
	logger.Info("stdin closed, shutting down")
}
