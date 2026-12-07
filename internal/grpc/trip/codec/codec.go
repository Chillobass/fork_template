package codec

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
)

func ID(value, field string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, &trip.ValidationError{Field: field, Detail: "must be a non-empty UUID"}
	}
	return id, nil
}

func Point(value *api.Coordinates, field string) (trip.Point, error) {
	if value == nil {
		return trip.Point{}, &trip.ValidationError{Field: field, Detail: "is required"}
	}
	return trip.Point{Latitude: value.GetLatitude(), Longitude: value.GetLongitude()}, nil
}

func Time(value *timestamppb.Timestamp, field string) (time.Time, error) {
	if value == nil || value.CheckValid() != nil || value.AsTime().IsZero() {
		return time.Time{}, &trip.ValidationError{Field: field, Detail: "must be a valid timestamp"}
	}
	return value.AsTime(), nil
}

func timestamp(value time.Time) *timestamppb.Timestamp {
	if value.IsZero() {
		return nil
	}
	return timestamppb.New(value)
}

func optionalTimestamp(value *time.Time) *timestamppb.Timestamp {
	if value == nil {
		return nil
	}
	return timestamp(*value)
}

func coordinates(point trip.Point) *api.Coordinates {
	return &api.Coordinates{Latitude: point.Latitude, Longitude: point.Longitude}
}

func Trip(value trip.Trip) *api.Trip {
	state := api.TripStatus_TRIP_STATUS_UNSPECIFIED
	switch value.Status {
	case trip.StatusActive:
		state = api.TripStatus_TRIP_STATUS_ACTIVE
	case trip.StatusCompleted:
		state = api.TripStatus_TRIP_STATUS_COMPLETED
	}
	return &api.Trip{
		Id: value.ID.String(), UserId: value.UserID.String(), DriverId: value.DriverID.String(),
		StartPoint: coordinates(value.StartPoint), EndPoint: coordinates(value.EndPoint),
		Price: value.Price, Status: state, StartedAt: timestamp(value.StartedAt),
		FinishedAt: optionalTimestamp(value.FinishedAt), LastPositionAt: optionalTimestamp(value.LastPositionAt),
	}
}

func Position(value trip.Position) *api.Position {
	return &api.Position{
		Id: value.ID, TripId: value.TripID.String(),
		Coordinates: coordinates(value.Coordinates), RecordedAt: timestamp(value.RecordedAt),
	}
}

func Error(err error) error {
	var validation *trip.ValidationError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &validation):
		return status.Error(codes.InvalidArgument, validation.Error())
	case errors.Is(err, trip.ErrTripNotFound):
		return status.Error(codes.NotFound, "trip not found")
	case errors.Is(err, trip.ErrTripCompleted):
		return status.Error(codes.FailedPrecondition, "trip already completed")
	case errors.Is(err, trip.ErrDriverBusy):
		return status.Error(codes.AlreadyExists, "driver already has an active trip")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return status.FromContextError(err).Err()
	default:
		return status.Error(codes.Internal, "internal server error")
	}
}
