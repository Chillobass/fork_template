package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"google.golang.org/grpc"

	"github.com/Chillobass/fork_template/internal/config"
	"github.com/Chillobass/fork_template/internal/container"
	"github.com/Chillobass/fork_template/internal/infra/telemetry"
)

const serviceName = "trip-service"

func main() {
	cfg, err := config.Load()
	if err != nil {
		telemetry.NewLogger(serviceName, slog.LevelInfo).Error("configuration failed", "error", err)
		os.Exit(1)
	}
	logger := telemetry.NewLogger(serviceName, cfg.LogLevel)
	if err := run(cfg, logger); err != nil {
		logger.Error("service stopped with error", "error", err)
		os.Exit(1)
	}
}

func run(cfg config.Config, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var listen net.ListenConfig
	grpcListener, err := listen.Listen(ctx, "tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen gRPC: %w", err)
	}
	defer func() { _ = grpcListener.Close() }()

	app, err := container.New(ctx, cfg, serviceName, logger)
	if err != nil {
		return err
	}

	app.Start(ctx)
	serverErr := make(chan error, 2)
	go func() {
		logger.Info("gRPC server started", "addr", grpcListener.Addr())
		err := app.GRPC.Serve(grpcListener)
		if errors.Is(err, grpc.ErrServerStopped) {
			err = nil
		} else if err != nil {
			err = fmt.Errorf("gRPC server: %w", err)
		}
		serverErr <- err
	}()
	go func() {
		logger.Info("http server started", "addr", cfg.HTTP.Addr)
		err := app.Server.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		} else if err != nil {
			err = fmt.Errorf("HTTP server: %w", err)
		}
		serverErr <- err
	}()

	select {
	case err = <-serverErr:
	case <-ctx.Done():
	}

	stop()
	logger.Info("shutdown started", "timeout", cfg.ShutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	err = errors.Join(err, app.Shutdown(shutdownCtx, logger))
	if err == nil {
		logger.Info("service stopped")
	}
	return err
}
