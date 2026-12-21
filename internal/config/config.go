package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Chillobass/fork_template/internal/infra/retry"
)

type Config struct {
	HTTP            HTTPConfig
	GRPCAddr        string
	Database        DatabaseConfig
	Positions       PositionsConfig
	Push            PushConfig
	Broker          BrokerConfig
	Cache           CacheConfig
	Retry           retry.Policy
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
}

type HTTPConfig struct {
	Addr              string
	ReadTimeout       time.Duration
	ReadHeaderTimeout time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
}

type DatabaseConfig struct {
	URL             string
	MaxConns        int32
	MinConns        int32
	MaxConnLifetime time.Duration
	ConnectTimeout  time.Duration
	QueryTimeout    time.Duration
}

type PositionsConfig struct {
	CheckInterval time.Duration
	StaleAfter    time.Duration
	Workers       int
	QueueSize     int
	ScanBatchSize int
}

type CacheConfig struct {
	Shards     int
	TTL        time.Duration
	MaxEntries int
}

type BreakerConfig struct {
	Failures  int
	OpenFor   time.Duration
	Successes int
}

type PushConfig struct {
	Breaker        BreakerConfig
	RPS            int
	Burst          int
	GRPCAddr       string
	RequestTimeout time.Duration
}

type BrokerConfig struct {
	Brokers       []string
	EventsTopic   string
	CommandsTopic string
	DLQTopic      string
	ConsumerGroup string
}

const (
	defaultHTTPReadTimeout       = 10 * time.Second
	defaultHTTPReadHeaderTimeout = 5 * time.Second
	defaultHTTPWriteTimeout      = 15 * time.Second
	defaultHTTPIdleTimeout       = 60 * time.Second

	defaultPositionCheckInterval = 30 * time.Second
	defaultPositionStaleAfter    = 60 * time.Second
	defaultPositionWorkers       = 4
	defaultPositionQueueSize     = 100
	defaultPositionScanBatchSize = 100
	defaultPushRequestTimeout    = 1 * time.Second
)

func Load() (Config, error) {
	r := &envReader{}

	cfg := Config{
		HTTP: HTTPConfig{
			Addr:              r.String("HTTP_ADDR"),
			ReadTimeout:       r.DurationOr("HTTP_READ_TIMEOUT", defaultHTTPReadTimeout),
			ReadHeaderTimeout: r.DurationOr("HTTP_READ_HEADER_TIMEOUT", defaultHTTPReadHeaderTimeout),
			WriteTimeout:      r.DurationOr("HTTP_WRITE_TIMEOUT", defaultHTTPWriteTimeout),
			IdleTimeout:       r.DurationOr("HTTP_IDLE_TIMEOUT", defaultHTTPIdleTimeout),
		},
		GRPCAddr: r.StringOr("GRPC_ADDR", ":9091"),
		Database: DatabaseConfig{
			URL:             r.String("DATABASE_URL"),
			MaxConns:        r.Int32("DATABASE_MAX_CONNS"),
			MinConns:        r.Int32("DATABASE_MIN_CONNS"),
			MaxConnLifetime: r.Duration("DATABASE_MAX_CONN_LIFETIME"),
			ConnectTimeout:  r.Duration("DATABASE_CONNECT_TIMEOUT"),
			QueryTimeout:    r.Duration("DATABASE_QUERY_TIMEOUT"),
		},
		Positions: PositionsConfig{
			CheckInterval: r.DurationOr("POSITION_CHECK_INTERVAL", defaultPositionCheckInterval),
			StaleAfter:    r.DurationOr("POSITION_STALE_AFTER", defaultPositionStaleAfter),
			Workers:       r.IntOr("POSITION_WORKERS", defaultPositionWorkers),
			QueueSize:     r.IntOr("POSITION_QUEUE_SIZE", defaultPositionQueueSize),
			ScanBatchSize: r.IntOr("POSITION_SCAN_BATCH_SIZE", defaultPositionScanBatchSize),
		},
		Cache: CacheConfig{
			Shards:     r.IntOr("CACHE_SHARDS", 16),
			TTL:        r.DurationOr("CACHE_TTL", 30*time.Second),
			MaxEntries: r.IntOr("CACHE_MAX_ENTRIES", 1024),
		},
		Retry: retry.Policy{
			MaxAttempts: r.IntOr("PUSH_RETRY_MAX_ATTEMPTS", 3),
			Initial:     r.DurationOr("PUSH_BACKOFF_INITIAL", 100*time.Millisecond),
			Max:         r.DurationOr("PUSH_BACKOFF_MAX", 2*time.Second),
			Multiplier:  r.floatOr("PUSH_BACKOFF_MULTIPLIER", 2, 1, math.MaxFloat64),
			Jitter:      r.floatOr("PUSH_BACKOFF_JITTER", 0.2, 0, 1),
		},
		Push: PushConfig{
			Breaker: BreakerConfig{
				Failures:  r.IntOr("PUSH_BREAKER_FAILURES", 5),
				OpenFor:   r.DurationOr("PUSH_BREAKER_OPEN_FOR", 15*time.Second),
				Successes: r.IntOr("PUSH_BREAKER_SUCCESSES", 2),
			},
			RPS:            r.IntOr("PUSH_RATE_LIMIT_RPS", 10),
			Burst:          r.IntOr("PUSH_RATE_LIMIT_BURST", 4),
			GRPCAddr:       r.String("PUSH_GRPC_ADDR"),
			RequestTimeout: r.DurationOr("PUSH_REQUEST_TIMEOUT", defaultPushRequestTimeout),
		},
		Broker: BrokerConfig{
			Brokers:       r.CommaList("BROKER_BROKERS"),
			EventsTopic:   r.StringOr("TRIP_EVENTS_TOPIC", "trip.events.v1"),
			CommandsTopic: r.StringOr("TRIP_COMMANDS_TOPIC", "trip.commands.v1"),
			DLQTopic:      r.StringOr("TRIP_COMMANDS_DLQ_TOPIC", "trip.commands.v1.dlq"),
			ConsumerGroup: r.StringOr("CONSUMER_GROUP", "trip-service"),
		},
		LogLevel:        r.LogLevel("LOG_LEVEL"),
		ShutdownTimeout: r.Duration("SHUTDOWN_TIMEOUT"),
	}

	if cfg.Cache.Shards > cfg.Cache.MaxEntries {
		r.addError("CACHE_SHARDS", errors.New("must not exceed CACHE_MAX_ENTRIES"))
	}
	if cfg.Retry.Initial > cfg.Retry.Max {
		r.addError("PUSH_BACKOFF_INITIAL", errors.New("must not exceed PUSH_BACKOFF_MAX"))
	}
	if cfg.Database.MinConns > cfg.Database.MaxConns {
		r.addError("DATABASE_MIN_CONNS", errors.New("must not be greater than DATABASE_MAX_CONNS"))
	}
	if cfg.Broker.EventsTopic == cfg.Broker.CommandsTopic || cfg.Broker.EventsTopic == cfg.Broker.DLQTopic || cfg.Broker.CommandsTopic == cfg.Broker.DLQTopic {
		r.addError("broker topics", errors.New("events, commands and DLQ topics must be distinct"))
	}

	if len(r.errs) > 0 {
		return Config{}, fmt.Errorf("invalid configuration: %w", errors.Join(r.errs...))
	}

	return cfg, nil
}

type envReader struct {
	errs []error
}

func (r *envReader) addError(name string, err error) {
	r.errs = append(r.errs, fmt.Errorf("%s: %w", name, err))
}

func (r *envReader) required(name string) (string, bool) {
	value, ok := os.LookupEnv(name)
	if !ok || value == "" {
		r.addError(name, errors.New("is required but not set"))
		return "", false
	}

	return value, true
}

func (r *envReader) String(name string) string {
	value, _ := r.required(name)
	return value
}

func (r *envReader) StringOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func (r *envReader) CommaList(name string) []string {
	value, ok := r.required(name)
	if !ok {
		return nil
	}
	values := strings.Split(value, ",")
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
		if values[i] == "" {
			r.addError(name, errors.New("contains an empty address"))
			return nil
		}
	}
	return values
}

func (r *envReader) Int32(name string) int32 {
	value, ok := r.required(name)
	if !ok {
		return 0
	}

	n, err := strconv.ParseInt(value, 10, 32)
	if err != nil {
		r.addError(name, fmt.Errorf("must be an integer, got %q", value))
		return 0
	}
	if n <= 0 {
		r.addError(name, fmt.Errorf("must be positive, got %d", n))
		return 0
	}

	return int32(n)
}

func (r *envReader) IntOr(name string, def int) int {
	value, ok := os.LookupEnv(name)
	if !ok || value == "" {
		return def
	}

	n, err := strconv.Atoi(value)
	if err != nil {
		r.addError(name, fmt.Errorf("must be an integer, got %q", value))
		return 0
	}
	if n <= 0 {
		r.addError(name, fmt.Errorf("must be positive, got %d", n))
		return 0
	}

	return n
}

func (r *envReader) Duration(name string) time.Duration {
	value, ok := r.required(name)
	if !ok {
		return 0
	}

	return r.parseDuration(name, value)
}

func (r *envReader) DurationOr(name string, def time.Duration) time.Duration {
	value, ok := os.LookupEnv(name)
	if !ok || value == "" {
		return def
	}

	return r.parseDuration(name, value)
}

func (r *envReader) parseDuration(name, value string) time.Duration {
	d, err := time.ParseDuration(value)
	if err != nil {
		r.addError(name, fmt.Errorf("must be a duration like 5s or 30m, got %q", value))
		return 0
	}
	if d <= 0 {
		r.addError(name, fmt.Errorf("must be positive, got %s", d))
		return 0
	}

	return d
}

func (r *envReader) LogLevel(name string) slog.Level {
	value, ok := r.required(name)
	if !ok {
		return slog.LevelInfo
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(value)); err != nil {
		r.addError(name, fmt.Errorf("must be one of debug, info, warn, error, got %q", value))
		return slog.LevelInfo
	}

	return level
}

func (r *envReader) floatOr(name string, def, lower, upper float64) float64 {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(n) || n < lower || n > upper {
		r.addError(name, fmt.Errorf("expected a number in [%g, %g]", lower, upper))
		return def
	}
	return n
}
