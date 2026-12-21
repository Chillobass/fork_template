package addposition

import (
	"context"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip/codec"
)

type Usecase interface {
	Add(context.Context, uuid.UUID, trip.PositionData) (trip.Position, error)
}

type Handler struct {
	Usecase Usecase
	Saved   func(context.Context)
}

func (h *Handler) AddPosition(ctx context.Context, req *api.AddPositionRequest) (*api.Position, error) {
	id, err := codec.ID(req.GetTripId(), "trip_id")
	if err != nil {
		return nil, codec.Error(err)
	}
	point, err := codec.Point(req.GetCoordinates(), "coordinates")
	if err != nil {
		return nil, codec.Error(err)
	}
	at, err := codec.Time(req.GetRecordedAt(), "recorded_at")
	if err != nil {
		return nil, codec.Error(err)
	}
	value, err := h.Usecase.Add(ctx, id, trip.PositionData{Coordinates: point, RecordedAt: at})
	if err != nil {
		return nil, codec.Error(err)
	}
	h.Saved(ctx)
	return codec.Position(value), nil
}
