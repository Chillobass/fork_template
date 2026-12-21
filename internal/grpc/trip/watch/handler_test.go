package watch_test

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip/watch"
	"github.com/Chillobass/fork_template/internal/usecase/trip/updates"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type store struct{ status trip.Status }

func (s *store) Add(_ context.Context, id uuid.UUID, data trip.PositionData) (trip.Position, error) {
	return trip.Position{ID: 1, TripID: id, PositionData: data}, nil
}

func (s *store) Finish(_ context.Context, id uuid.UUID) (trip.Trip, error) {
	s.status = trip.StatusCompleted
	return trip.Trip{ID: id, Status: s.status}, nil
}

func (s *store) Get(_ context.Context, id uuid.UUID) (trip.Trip, error) {
	return trip.Trip{ID: id, Status: s.status}, nil
}

type server struct {
	api.UnimplementedTripServiceServer
	handler *watch.Handler
}

func (s *server) WatchTripPositions(req *api.WatchTripPositionsRequest, stream api.TripService_WatchTripPositionsServer) error {
	return s.handler.WatchTripPositions(req, stream)
}

func setup(t *testing.T, queueSize int) (*updates.Usecase, *updates.Hub, *watch.Handler) {
	t.Helper()
	store := &store{status: trip.StatusActive}
	hub := updates.NewHub(queueSize)
	t.Cleanup(hub.Close)
	uc := updates.New(store, store, store, hub, func(context.Context, uuid.UUID) {}, func(context.Context, uuid.UUID) bool { return false }, func(context.Context, trip.Trip) {})
	return uc, hub, &watch.Handler{Usecase: uc}
}

func TestWatchBroadcastFinishAndDisconnect(t *testing.T) {
	uc, _, handler := setup(t, 4)
	listener := bufconn.Listen(1 << 20)
	rpc := grpc.NewServer()
	api.RegisterTripServiceServer(rpc, &server{handler: handler})
	done := make(chan struct{})
	go func() { defer close(done); _ = rpc.Serve(listener) }()
	t.Cleanup(func() { rpc.Stop(); <-done })
	conn, err := grpc.NewClient("passthrough:///test",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := api.NewTripServiceClient(conn)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := uuid.New()
	req := &api.WatchTripPositionsRequest{TripId: id.String()}
	first, err := client.WatchTripPositions(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Header(); err != nil {
		t.Fatal(err)
	}
	second, err := client.WatchTripPositions(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.Header(); err != nil {
		t.Fatal(err)
	}

	point := trip.PositionData{RecordedAt: time.Now().UTC()}
	if _, err := uc.Add(ctx, id, point); err != nil {
		t.Fatal(err)
	}
	if _, err := uc.Finish(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, stream := range []api.TripService_WatchTripPositionsClient{first, second} {
		got, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if got.GetTripId() != id.String() || !got.GetRecordedAt().AsTime().Equal(point.RecordedAt) {
			t.Fatalf("point %v", got)
		}
		if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
			t.Fatalf("watch after finish: %v", err)
		}
	}

	_, hub, handler := setup(t, 4)
	// A separate handler invocation exercises client cancellation and shutdown
	// with no further points being written.
	for _, cause := range []codes.Code{codes.Canceled, codes.Unavailable} {
		streamCtx, cancelStream := context.WithCancel(ctx)
		stream := newFakeStream(streamCtx)
		result := make(chan error, 1)
		go func() { result <- handler.WatchTripPositions(req, stream) }()
		select {
		case <-stream.ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if cause == codes.Canceled {
			cancelStream()
		} else {
			hub.Close()
		}
		select {
		case err := <-result:
			if status.Code(err) != cause {
				t.Errorf("watch closed with %v, want %v", err, cause)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		cancelStream()
	}
}

type fakeStream struct {
	grpc.ServerStream
	ctx     context.Context
	ready   chan struct{}
	sending chan struct{}
}

func newFakeStream(ctx context.Context) *fakeStream {
	return &fakeStream{ctx: ctx, ready: make(chan struct{}), sending: make(chan struct{})}
}

func (s *fakeStream) Context() context.Context     { return s.ctx }
func (s *fakeStream) SendHeader(metadata.MD) error { close(s.ready); return nil }
func (s *fakeStream) Send(*api.Position) error {
	close(s.sending)
	<-s.ctx.Done()
	return s.ctx.Err()
}

func TestSlowSubscriberIsDropped(t *testing.T) {
	uc, _, handler := setup(t, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := uuid.New()
	req := &api.WatchTripPositionsRequest{TripId: id.String()}
	stream := newFakeStream(ctx)
	result := make(chan error, 1)
	go func() { result <- handler.WatchTripPositions(req, stream) }()
	select {
	case <-stream.ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	fast, unsubscribe, err := uc.Watch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	point := trip.PositionData{RecordedAt: time.Now().UTC()}
	add := func() {
		t.Helper()
		if _, err := uc.Add(ctx, id, point); err != nil {
			t.Fatal(err)
		}
		select {
		case received := <-fast.Points():
			if received.TripID != id {
				t.Fatal(received)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	add()
	select {
	case <-stream.sending:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	add()
	add()
	select {
	case err := <-result:
		if status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("overflow: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Returning from a real RPC cancels its stream context.
	cancel()
}
