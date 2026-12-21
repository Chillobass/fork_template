package get

import (
	"context"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip/codec"
)

type Usecase interface {
	Get(context.Context, uuid.UUID) (trip.Trip, error)
}

type Handler struct {
	Usecase Usecase
}

func (h *Handler) GetTrip(ctx context.Context, req *api.GetTripRequest) (*api.Trip, error) {
	id, err := codec.ID(req.GetTripId(), "trip_id")
	if err != nil {
		return nil, codec.Error(err)
	}
	value, err := h.Usecase.Get(ctx, id)
	if err != nil {
		return nil, codec.Error(err)
	}
	return codec.Trip(value), nil
}
