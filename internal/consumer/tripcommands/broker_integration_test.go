//go:build integration

package tripcommands_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthapi "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Chillobass/fork_template/internal/config"
	"github.com/Chillobass/fork_template/internal/container"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/infra/kafka"
	"github.com/Chillobass/fork_template/internal/infra/retry"
)

func TestTripLifecycleWithBroker(t *testing.T) {
	dbURL, seeds := os.Getenv("DATABASE_URL"), os.Getenv("BROKER_BROKERS")
	if dbURL == "" || seeds == "" {
		t.Skip("requires DATABASE_URL, BROKER_BROKERS and applied migrations")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	broker, err := kgo.NewClient(kgo.SeedBrokers(strings.Split(seeds, ",")...))
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	admin := kadm.NewClient(broker)
	suffix := uuid.NewString()
	events, commands, dlq, group := "events-"+suffix, "commands-"+suffix, "dlq-"+suffix, "trip-service-"+suffix
	if _, err := admin.CreateTopics(ctx, 1, 1, nil, events, commands, dlq); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = admin.DeleteTopics(cleanup, events, commands, dlq)
	}()

	db, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	driver, nextDriver := uuid.New(), uuid.New()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := db.Exec(cleanup, "DELETE FROM trips WHERE driver_id IN ($1, $2)", driver, nextDriver); err != nil {
			t.Error(err)
		}
	}()

	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "disabled")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	logger := slog.New(slog.DiscardHandler)
	app, err := container.New(ctx, config.Config{
		Database:  config.DatabaseConfig{URL: dbURL, MaxConns: 4, MinConns: 1, ConnectTimeout: time.Second, QueryTimeout: time.Second},
		Positions: config.PositionsConfig{Workers: 2, QueueSize: 10, ScanBatchSize: 10, CheckInterval: time.Hour, StaleAfter: time.Hour},
		Cache:     config.CacheConfig{Shards: 4, MaxEntries: 16, TTL: time.Minute},
		Retry:     retry.Policy{MaxAttempts: 3, Initial: time.Millisecond, Max: time.Second, Multiplier: 2, Jitter: 0.2},
		Push: config.PushConfig{
			Breaker: config.BreakerConfig{Failures: 5, OpenFor: 15 * time.Second, Successes: 2},
			RPS:     10, Burst: 4, GRPCAddr: "127.0.0.1:1", RequestTimeout: time.Second,
		},
		Broker:          config.BrokerConfig{Brokers: strings.Split(seeds, ","), EventsTopic: events, CommandsTopic: commands, DLQTopic: dlq, ConsumerGroup: group},
		ShutdownTimeout: 5 * time.Second,
	}, "test-trip-service", logger)
	if err != nil {
		t.Fatal(err)
	}
	app.Start(ctx)
	defer func() {
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := app.Shutdown(shutdown, logger); err != nil {
			t.Error(err)
		}
	}()
	grpcListener, httpListener := listen(t, ctx), listen(t, ctx)
	go func() { _ = app.GRPC.Serve(grpcListener) }()
	go func() { _ = app.Server.Serve(httpListener) }()
	conn, err := grpc.NewClient(grpcListener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := healthapi.NewHealthClient(conn).Check(ctx, &healthapi.HealthCheckRequest{
		Service: api.TripService_ServiceDesc.ServiceName,
	}); err != nil {
		t.Fatal(err)
	}
	client := api.NewTripServiceClient(conn)

	commandID, user := uuid.New(), uuid.New()
	valid := commandBody(commandID, user, driver)
	firstOffset := send(t, ctx, broker, commands, driver.String(), valid)
	waitOffset(t, ctx, admin, group, commands, firstOffset)
	firstTrip := tripForDriver(t, ctx, db, driver)
	value, err := client.GetTrip(ctx, &api.GetTripRequest{TripId: firstTrip.String()})
	if err != nil || value.GetUserId() != user.String() || value.GetStatus() != api.TripStatus_TRIP_STATUS_ACTIVE {
		t.Fatalf("get command-created trip: %v, %v", value, err)
	}

	httpURL := "http://" + httpListener.Addr().String() + "/api/v1/trips/" + firstTrip.String()
	checkPositionStream(t, ctx, client, httpURL, firstTrip)
	event := readRecord(t, ctx, strings.Split(seeds, ","), events)
	if string(event.Key) != firstTrip.String() || headerMap(event)["event_type"] != "trip.completed" ||
		!strings.HasPrefix(headerMap(event)["traceparent"], "00-9f1d2c8e4b3a4c1f8e2d77c0b5a1e934-") {
		t.Fatalf("unexpected completion event or trace: %+v", event)
	}

	send(t, ctx, broker, commands, driver.String(), valid)
	traceID := sendTracedInvalidCommand(t, ctx, strings.Split(seeds, ","), commands, driver)
	nextID := uuid.New()
	lastOffset := send(t, ctx, broker, commands, nextDriver.String(), commandBody(nextID, user, nextDriver))
	waitOffset(t, ctx, admin, group, commands, lastOffset)
	if got := tripForDriver(t, ctx, db, driver); got != firstTrip {
		t.Fatalf("duplicate created a second trip: %s", got)
	}
	_ = tripForDriver(t, ctx, db, nextDriver)
	dead := readRecord(t, ctx, strings.Split(seeds, ","), dlq)
	headers := headerMap(dead)
	if string(dead.Value) != "{" || headers["dlq.original_topic"] != commands ||
		headers["dlq.reason"] != "invalid_message" || !strings.HasPrefix(headers["traceparent"], "00-"+traceID+"-") {
		t.Fatalf("unexpected DLQ record: %+v", dead)
	}

	// A different command for a busy driver should roll back the inbox claim.
	conflict := uuid.New()
	offset := send(t, ctx, broker, commands, nextDriver.String(), commandBody(conflict, user, nextDriver))
	waitOffset(t, ctx, admin, group, commands, offset)
	var claimed bool
	if err := db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM processed_commands WHERE command_id = $1)", conflict).Scan(&claimed); err != nil || claimed {
		t.Fatalf("failed command left an inbox claim: %v, %v", claimed, err)
	}

	if _, err := admin.DeleteTopics(ctx, events); err != nil {
		t.Fatal(err)
	}
	secondTrip := tripForDriver(t, ctx, db, nextDriver)
	finished, err := client.FinishTrip(ctx, &api.FinishTripRequest{TripId: secondTrip.String()})
	if err != nil || finished.GetStatus() != api.TripStatus_TRIP_STATUS_COMPLETED {
		t.Fatalf("gRPC finish with unavailable event topic: %v, %v", finished, err)
	}
}

func sendTracedInvalidCommand(t *testing.T, ctx context.Context, brokers []string, topic string, driver uuid.UUID) string {
	t.Helper()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample())).Tracer("test")
	ctx, span := tracer.Start(ctx, "command source")
	defer span.End()
	producer, err := kafka.NewProducer(brokers, tracer, retry.Policy{MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	if err := producer.Publish(ctx, &kgo.Record{Topic: topic, Key: []byte(driver.String()), Value: []byte("{")}); err != nil {
		t.Fatal(err)
	}
	return span.SpanContext().TraceID().String()
}

func checkPositionStream(t *testing.T, ctx context.Context, client api.TripServiceClient, httpURL string, tripID uuid.UUID) {
	t.Helper()
	watch, err := client.WatchTripPositions(ctx, &api.WatchTripPositionsRequest{TripId: tripID.String()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Header(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AddPosition(ctx, &api.AddPositionRequest{
		TripId:      tripID.String(),
		Coordinates: &api.Coordinates{Latitude: 58}, RecordedAt: timestamppb.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if point, err := watch.Recv(); err != nil || point.GetCoordinates().GetLatitude() != 58 {
		t.Fatalf("stream: %v, %v", point, err)
	}

	req := &api.GetTripRequest{TripId: tripID.String()}
	active, err := client.GetTrip(ctx, req)
	if err != nil || active.GetLastPositionAt() == nil {
		t.Fatalf("stale trip after position: %v, %v", active, err)
	}
	finishHTTP(t, ctx, httpURL, tripID)
	completed, err := client.GetTrip(ctx, req)
	if err != nil || completed.GetStatus() != api.TripStatus_TRIP_STATUS_COMPLETED {
		t.Fatalf("stale trip after finish: %v, %v", completed, err)
	}
	if _, err := watch.Recv(); err != io.EOF {
		t.Fatalf("HTTP finish did not close gRPC stream: %v", err)
	}
}

func listen(t *testing.T, ctx context.Context) net.Listener {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func send(t *testing.T, ctx context.Context, broker *kgo.Client, topic, key string, value []byte) int64 {
	t.Helper()
	record, err := broker.ProduceSync(ctx, &kgo.Record{Topic: topic, Key: []byte(key), Value: value}).First()
	if err != nil {
		t.Fatal(err)
	}
	return record.Offset
}

func waitOffset(t *testing.T, ctx context.Context, admin *kadm.Client, group, topic string, offset int64) {
	t.Helper()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		offsets, err := admin.FetchOffsets(ctx, group)
		if err == nil {
			if result, ok := offsets.Lookup(topic, 0); ok && result.Err == nil && result.At > offset {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("commit %s partition 0 offset %d: %v", topic, offset, ctx.Err())
		case <-ticker.C:
		}
	}
}

func tripForDriver(t *testing.T, ctx context.Context, db *pgxpool.Pool, driver uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	var count int
	err := db.QueryRow(ctx, "SELECT id, count(*) OVER () FROM trips WHERE driver_id = $1", driver).Scan(&id, &count)
	if err != nil || count != 1 {
		t.Fatalf("expected one trip for driver: count=%d, err=%v", count, err)
	}
	return id
}

func finishHTTP(t *testing.T, ctx context.Context, url string, tripID uuid.UUID) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/finish", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("traceparent", "00-9f1d2c8e4b3a4c1f8e2d77c0b5a1e934-1234567890abcdef-01")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var result struct {
		ID     uuid.UUID `json:"id"`
		Status string    `json:"status"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || result.ID != tripID || result.Status != "completed" {
		t.Fatalf("HTTP status %d, response %+v", response.StatusCode, result)
	}
}

func readRecord(t *testing.T, ctx context.Context, brokers []string, topic string) *kgo.Record {
	t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{
		topic: {0: kgo.NewOffset().AtStart()},
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	records := client.PollRecords(ctx, 1)
	if err := records.Err(); err != nil {
		t.Fatal(err)
	}
	for iterator := records.RecordIter(); !iterator.Done(); {
		return iterator.Next()
	}
	t.Fatalf("no record in %s", topic)
	return nil
}
