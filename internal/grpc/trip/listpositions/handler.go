package listpositions

import (
	"context"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip/codec"
)

type Usecase interface {
	List(context.Context, uuid.UUID) ([]trip.Position, error)
}

type Handler struct{ Usecase Usecase }

func (h *Handler) ListPositions(ctx context.Context, req *api.ListPositionsRequest) (*api.ListPositionsResponse, error) {
	id, err := codec.ID(req.GetTripId(), "trip_id")
	if err != nil {
		return nil, codec.Error(err)
	}
	points, err := h.Usecase.List(ctx, id)
	if err != nil {
		return nil, codec.Error(err)
	}
	out := make([]*api.Position, 0, len(points))
	for _, point := range points {
		out = append(out, codec.Position(point))
	}
	return &api.ListPositionsResponse{Positions: out}, nil
}
