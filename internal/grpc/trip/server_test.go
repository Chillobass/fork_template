package trip_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	domain "github.com/Chillobass/fork_template/internal/domain/trip"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip"
	"github.com/Chillobass/fork_template/internal/grpc/trip/codec"
)

type stub struct {
	err   error
	data  domain.Data
	point domain.PositionData
	value domain.Trip
}

func (s *stub) Create(_ context.Context, data domain.Data) (domain.Trip, error) {
	s.data = data
	return s.value, s.err
}
func (s *stub) Get(context.Context, uuid.UUID) (domain.Trip, error)    { return s.value, s.err }
func (s *stub) Finish(context.Context, uuid.UUID) (domain.Trip, error) { return s.value, s.err }
func (s *stub) Add(_ context.Context, id uuid.UUID, data domain.PositionData) (domain.Position, error) {
	s.point = data
	return domain.Position{ID: 1, TripID: id, PositionData: data}, s.err
}

func (s *stub) List(_ context.Context, id uuid.UUID) ([]domain.Position, error) {
	return []domain.Position{{ID: 1, TripID: id, PositionData: s.point}}, s.err
}

func TestUnaryMethods(t *testing.T) {
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	value := domain.Trip{
		ID: uuid.New(), Status: domain.StatusActive, StartedAt: now,
		Data: domain.Data{
			UserID: uuid.New(), DriverID: uuid.New(), Price: 17,
			StartPoint: domain.Point{Latitude: 1.5}, EndPoint: domain.Point{Longitude: 2.5},
		},
	}
	id := value.ID.String()
	point := &api.Coordinates{Latitude: 5, Longitude: 6}
	s := &stub{value: value}
	count := 0
	increment := func(context.Context) { count++ }
	server := &trip.Server{
		CreateHandler: &trip.CreateHandler{Usecase: s, Created: increment},
		GetHandler:    &trip.GetHandler{Usecase: s}, FinishHandler: &trip.FinishHandler{Usecase: s, Completed: increment},
		AddPositionHandler:   &trip.AddPositionHandler{Usecase: s, Saved: increment},
		ListPositionsHandler: &trip.ListPositionsHandler{Usecase: s},
	}
	ctx := t.Context()
	create := &api.CreateTripRequest{
		UserId: value.UserID.String(), DriverId: value.DriverID.String(),
		Price: value.Price, StartPoint: &api.Coordinates{Latitude: 1.5}, EndPoint: &api.Coordinates{Longitude: 2.5},
	}
	add := &api.AddPositionRequest{TripId: id, Coordinates: point, RecordedAt: timestamppb.New(now)}
	for _, tc := range []struct {
		method  string
		invoke  func() (any, error)
		invalid func() error
	}{
		{"CreateTrip", func() (any, error) { return server.CreateTrip(ctx, create) }, func() error { _, err := server.CreateTrip(ctx, nil); return err }},
		{"GetTrip", func() (any, error) { return server.GetTrip(ctx, &api.GetTripRequest{TripId: id}) }, func() error { _, err := server.GetTrip(ctx, nil); return err }},
		{"FinishTrip", func() (any, error) { return server.FinishTrip(ctx, &api.FinishTripRequest{TripId: id}) }, func() error { _, err := server.FinishTrip(ctx, nil); return err }},
		{"AddPosition", func() (any, error) { return server.AddPosition(ctx, add) }, func() error {
			_, err := server.AddPosition(ctx, &api.AddPositionRequest{TripId: id, Coordinates: point})
			return err
		}},
		{"ListPositions", func() (any, error) { return server.ListPositions(ctx, &api.ListPositionsRequest{TripId: id}) }, func() error { _, err := server.ListPositions(ctx, nil); return err }},
	} {
		t.Run(tc.method, func(t *testing.T) {
			for _, expected := range []struct {
				err  error
				code codes.Code
			}{
				{nil, codes.OK},
				{&domain.ValidationError{Field: "test"}, codes.InvalidArgument},
				{domain.ErrTripNotFound, codes.NotFound},
				{domain.ErrTripCompleted, codes.FailedPrecondition},
				{domain.ErrDriverBusy, codes.AlreadyExists},
				{errors.New("private error"), codes.Internal},
			} {
				s.err = expected.err
				response, err := tc.invoke()
				if got := status.Code(err); got != expected.code {
					t.Fatalf("status = %v, want %v", got, expected.code)
				}
				if expected.err != nil {
					continue
				}
				switch response := response.(type) {
				case *api.Trip:
					if response.GetId() != id || response.GetFinishedAt() != nil || !response.GetStartedAt().AsTime().Equal(now) {
						t.Fatalf("unexpected trip: %v", response)
					}
				case *api.Position:
					if response.GetTripId() != id || response.GetCoordinates().GetLatitude() != 5 || !response.GetRecordedAt().AsTime().Equal(now) {
						t.Fatalf("unexpected position: %v", response)
					}
				case *api.ListPositionsResponse:
					if len(response.GetPositions()) != 1 || response.GetPositions()[0].GetTripId() != id {
						t.Fatalf("unexpected list: %v", response)
					}
				}
			}
			if got := status.Code(tc.invalid()); got != codes.InvalidArgument {
				t.Fatalf("invalid input: %v", got)
			}
		})
	}
	if s.data != value.Data || !s.point.RecordedAt.Equal(now) || s.point.Coordinates.Longitude != 6 || count != 3 {
		t.Fatalf("domain conversion or success callbacks: %+v %+v count=%d", s.data, s.point, count)
	}
}

func TestZeroAndUnsetTimestamps(t *testing.T) {
	zero := time.Time{}
	if result := codec.Trip(domain.Trip{FinishedAt: &zero}); result.GetStartedAt() != nil ||
		result.GetFinishedAt() != nil || result.GetLastPositionAt() != nil || result.GetStatus() != api.TripStatus_TRIP_STATUS_UNSPECIFIED {
		t.Fatalf("unexpected conversion: %v", result)
	}
	for _, invalid := range []*timestamppb.Timestamp{nil, {Seconds: 1, Nanos: -1}, timestamppb.New(zero)} {
		if _, err := codec.Time(invalid, "recorded_at"); err == nil {
			t.Fatalf("accepted invalid timestamp %v", invalid)
		}
	}
	if at, err := codec.Time(&timestamppb.Timestamp{}, "recorded_at"); err != nil || !at.Equal(time.Unix(0, 0)) {
		t.Fatalf("Unix epoch: %v, %v", at, err)
	}
}
