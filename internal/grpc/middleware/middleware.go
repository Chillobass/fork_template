package middleware

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Server struct {
	logger   *slog.Logger
	duration metric.Float64Histogram
}

func New(logger *slog.Logger, meter metric.Meter) (*Server, error) {
	duration, err := meter.Float64Histogram("rpc.server.call.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	return &Server{logger: logger, duration: duration}, nil
}

func (s *Server) Unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (response any, err error) {
	defer s.observe(ctx, info.FullMethod, time.Now(), &err)
	return handler(ctx, req)
}

func (s *Server) Stream(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer s.observe(stream.Context(), info.FullMethod, time.Now(), &err)
	return handler(srv, stream)
}

func (s *Server) observe(ctx context.Context, method string, started time.Time, err *error) {
	if recover() != nil {
		s.logger.ErrorContext(ctx, "panic in gRPC handler", "method", method, "stack", string(debug.Stack()))
		*err = status.Error(codes.Internal, "internal server error")
	}
	code := status.Code(*err)
	elapsed := time.Since(started)
	s.duration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(
		attribute.String("rpc.system.name", "grpc"), attribute.String("rpc.method", method),
		attribute.String("rpc.response.status_code", code.String()),
	))
	level := slog.LevelInfo
	if code == codes.Internal {
		level = slog.LevelError
	}
	s.logger.Log(ctx, level, "gRPC request handled", "method", method, "code", code.String(), "duration_ms", elapsed.Milliseconds())
}
