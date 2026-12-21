package container

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/grpc"
	grpchealth "google.golang.org/grpc/health"
	healthapi "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"github.com/Chillobass/fork_template/internal/config"
	"github.com/Chillobass/fork_template/internal/consumer/tripcommands"
	"github.com/Chillobass/fork_template/internal/gateway/push"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	grpcmiddleware "github.com/Chillobass/fork_template/internal/grpc/middleware"
	grpctrip "github.com/Chillobass/fork_template/internal/grpc/trip"
	transport "github.com/Chillobass/fork_template/internal/http"
	"github.com/Chillobass/fork_template/internal/http/health"
	"github.com/Chillobass/fork_template/internal/http/middleware"
	httpposadd "github.com/Chillobass/fork_template/internal/http/position/add"
	httpposlist "github.com/Chillobass/fork_template/internal/http/position/list"
	httpcreate "github.com/Chillobass/fork_template/internal/http/trip/create"
	httpfinish "github.com/Chillobass/fork_template/internal/http/trip/finish"
	httpget "github.com/Chillobass/fork_template/internal/http/trip/get"
	"github.com/Chillobass/fork_template/internal/infra/cache"
	"github.com/Chillobass/fork_template/internal/infra/kafka"
	"github.com/Chillobass/fork_template/internal/infra/postgres"
	"github.com/Chillobass/fork_template/internal/infra/postgres/transaction"
	"github.com/Chillobass/fork_template/internal/infra/telemetry"
	repository "github.com/Chillobass/fork_template/internal/repository/trip"
	posadd "github.com/Chillobass/fork_template/internal/usecase/position/add"
	poslist "github.com/Chillobass/fork_template/internal/usecase/position/list"
	"github.com/Chillobass/fork_template/internal/usecase/trip/create"
	"github.com/Chillobass/fork_template/internal/usecase/trip/createcommand"
	"github.com/Chillobass/fork_template/internal/usecase/trip/finish"
	"github.com/Chillobass/fork_template/internal/usecase/trip/get"
	"github.com/Chillobass/fork_template/internal/usecase/trip/updates"
	"github.com/Chillobass/fork_template/internal/worker/positions"
)

type App struct {
	Server         *http.Server
	GRPC           *grpc.Server
	grpcHealth     *grpchealth.Server
	hub            *updates.Hub
	producer       *kafka.Producer
	consumer       *kafka.Consumer
	commandHandler *tripcommands.Handler
	cancelPoll     context.CancelFunc
	cancelCommand  context.CancelFunc
	background     sync.WaitGroup
	cache          *cache.Trips
	poller         *positions.Poller
	push           *push.Client
	pool           *pgxpool.Pool
	otel           telemetry.Providers
}

func New(ctx context.Context, cfg config.Config, service string, logger *slog.Logger) (_ *App, err error) {
	providers := telemetry.New(ctx, service, logger)
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
			defer cancel()
			if shutdownErr := providers.Shutdown(cleanup); shutdownErr != nil {
				logger.WarnContext(cleanup, "telemetry shutdown failed", "error", shutdownErr)
			}
		}
	}()

	meter := providers.Metrics.Meter(service)
	tracer, err := postgres.NewTracer(providers.Traces, meter)
	if err != nil {
		return nil, err
	}
	httpMetrics, err := middleware.New(logger, providers.Traces, meter)
	if err != nil {
		return nil, err
	}
	pool, err := postgres.NewPool(ctx, cfg.Database, tracer)
	if err != nil {
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}
	defer func() {
		if err != nil {
			pool.Close()
		}
	}()

	tx := transaction.NewTxManager(pool, cfg.Database.QueryTimeout)
	trips := repository.New(tx, cfg.Database.QueryTimeout)

	cached, err := cache.New(trips, cfg.Cache, meter)
	if err != nil {
		return nil, err
	}

	events, err := telemetry.NewTrips(meter, trips, logger)
	if err != nil {
		return nil, err
	}
	posMetrics, err := telemetry.NewPositions(meter)
	if err != nil {
		return nil, err
	}

	pushClient, err := push.New(cfg.Push, cfg.Retry, providers.Traces, meter, logger)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = pushClient.Close()
		}
	}()
	poller, err := positions.New(
		positions.Options{
			CheckInterval: cfg.Positions.CheckInterval,
			StaleAfter:    cfg.Positions.StaleAfter,
			Workers:       cfg.Positions.Workers,
			QueueSize:     cfg.Positions.QueueSize,
			ScanBatchSize: cfg.Positions.ScanBatchSize,
			PushTimeout:   cfg.Push.RequestTimeout,
		},
		trips,
		pushClient,
		logger,
		providers.Traces,
		meter,
		positions.NewRealTicker,
		time.Now,
	)
	if err != nil {
		return nil, err
	}

	kafkaTracer := providers.Traces.Tracer("infra/kafka")
	producer, err := kafka.NewProducer(cfg.Broker.Brokers, kafkaTracer, cfg.Retry)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			producer.Close()
		}
	}()
	completion, err := kafka.NewCompleted(producer, cfg.Broker.EventsTopic, logger, meter, time.Now)
	if err != nil {
		return nil, err
	}
	if err := producer.RegisterLag(meter, cfg.Broker.ConsumerGroup, cfg.Broker.CommandsTopic); err != nil {
		return nil, err
	}

	creator := create.New(tx, trips, trips, time.Now)
	getter := get.New(cached)
	listing := poslist.New(trips, trips)
	hub := updates.NewHub(16)
	mutations := updates.New(posadd.New(tx, trips, trips, time.Now), finish.New(tx, trips, trips, time.Now),
		getter, hub, cached.Invalidate, poller.Cancel, completion.Publish)

	handlers := &transport.Server{
		CreateHandler:       httpcreate.New(creator, logger, events.Created),
		GetHandler:          httpget.New(getter),
		FinishHandler:       httpfinish.New(mutations, logger, events.Completed),
		AddPositionHandler:  httpposadd.New(mutations, posMetrics.Saved),
		ListPositionHandler: httpposlist.New(listing),
		HealthHandler:       health.New(pool, cfg.Database.QueryTimeout, logger),
	}

	rpcMetrics, err := grpcmiddleware.New(logger, meter)
	if err != nil {
		return nil, err
	}
	rpc := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler(otelgrpc.WithTracerProvider(providers.Traces),
			otelgrpc.WithMeterProvider(noop.NewMeterProvider()), otelgrpc.WithPropagators(propagation.TraceContext{}))),
		grpc.UnaryInterceptor(rpcMetrics.Unary), grpc.StreamInterceptor(rpcMetrics.Stream),
	)
	api.RegisterTripServiceServer(rpc, &grpctrip.Server{
		CreateHandler:        &grpctrip.CreateHandler{Usecase: creator, Created: events.Created},
		GetHandler:           &grpctrip.GetHandler{Usecase: getter},
		FinishHandler:        &grpctrip.FinishHandler{Usecase: mutations, Completed: events.Completed},
		AddPositionHandler:   &grpctrip.AddPositionHandler{Usecase: mutations, Saved: posMetrics.Saved},
		ListPositionsHandler: &grpctrip.ListPositionsHandler{Usecase: listing},
		WatchHandler:         &grpctrip.WatchHandler{Usecase: mutations},
	})
	rpcHealth := grpchealth.NewServer()
	rpcHealth.SetServingStatus(api.TripService_ServiceDesc.ServiceName, healthapi.HealthCheckResponse_SERVING)
	healthapi.RegisterHealthServer(rpc, rpcHealth)
	reflection.Register(rpc)

	commandHandler, err := tripcommands.New(createcommand.New(tx, trips, creator, cached.Invalidate), producer, cfg.Broker.DLQTopic,
		logger, kafkaTracer, meter, events.Created)
	if err != nil {
		return nil, err
	}
	consumer, err := kafka.NewConsumer(cfg.Broker.Brokers, cfg.Broker.ConsumerGroup, cfg.Broker.CommandsTopic, logger)
	if err != nil {
		return nil, err
	}

	return &App{
		Server: &http.Server{
			Addr:              cfg.HTTP.Addr,
			Handler:           transport.NewRouter(handlers, httpMetrics),
			ReadTimeout:       cfg.HTTP.ReadTimeout,
			ReadHeaderTimeout: cfg.HTTP.ReadHeaderTimeout,
			WriteTimeout:      cfg.HTTP.WriteTimeout,
			IdleTimeout:       cfg.HTTP.IdleTimeout,
			ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
		},
		GRPC: rpc, grpcHealth: rpcHealth,
		hub: hub, consumer: consumer, producer: producer, commandHandler: commandHandler,
		cache:  cached,
		poller: poller,
		push:   pushClient,
		pool:   pool,
		otel:   providers,
	}, nil
}

func (a *App) Start(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	a.poller.Start(ctx)
	pollCtx, cancelPoll := context.WithCancel(ctx)
	workCtx, cancelCommand := context.WithCancel(ctx)
	a.cancelPoll = cancelPoll
	a.cancelCommand = cancelCommand
	a.background.Go(func() { a.cache.Run(pollCtx) })
	a.background.Go(func() {
		a.consumer.Run(pollCtx, workCtx, a.commandHandler.Handle)
	})
}

func (a *App) Shutdown(ctx context.Context, logger *slog.Logger) error {
	a.grpcHealth.Shutdown()
	a.hub.Close()
	a.cancelPoll()
	defer a.cancelCommand()

	httpDone := make(chan error, 1)
	go func() {
		err := a.Server.Shutdown(ctx)
		if err != nil {
			err = errors.Join(err, a.Server.Close())
		}
		httpDone <- err
	}()
	grpcDone := make(chan struct{})
	go func() {
		a.GRPC.GracefulStop()
		close(grpcDone)
	}()

	err := <-httpDone
	select {
	case <-grpcDone:
	case <-ctx.Done():
		a.GRPC.Stop()
		err = errors.Join(err, fmt.Errorf("stop gRPC server: %w", ctx.Err()))
	}

	err = errors.Join(err, a.poller.Shutdown(ctx))
	done := make(chan struct{})
	go func() { a.background.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		a.cancelCommand()
		err = errors.Join(err, fmt.Errorf("stop background tasks: %w", ctx.Err()))
	}

	if telemetryErr := a.otel.Shutdown(ctx); telemetryErr != nil {
		logger.WarnContext(ctx, "telemetry shutdown failed", "error", telemetryErr)
	}
	err = errors.Join(err, a.push.Close())
	a.producer.Close()

	closed := make(chan struct{})
	go func() {
		a.pool.Close()
		close(closed)
	}()
	select {
	case <-closed:
		return err
	case <-ctx.Done():
		return errors.Join(err, fmt.Errorf("close database pool: %w", ctx.Err()))
	}
}
