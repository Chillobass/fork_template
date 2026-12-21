package finish

import (
	"context"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip/codec"
)

type Usecase interface {
	Finish(context.Context, uuid.UUID) (trip.Trip, error)
}

type Handler struct {
	Usecase   Usecase
	Completed func(context.Context)
}

func (h *Handler) FinishTrip(ctx context.Context, req *api.FinishTripRequest) (*api.Trip, error) {
	id, err := codec.ID(req.GetTripId(), "trip_id")
	if err != nil {
		return nil, codec.Error(err)
	}
	value, err := h.Usecase.Finish(ctx, id)
	if err != nil {
		return nil, codec.Error(err)
	}
	h.Completed(ctx)
	return codec.Trip(value), nil
}
