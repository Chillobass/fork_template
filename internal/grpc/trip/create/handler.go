package create

import (
	"context"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip/codec"
)

type Usecase interface {
	Create(context.Context, trip.Data) (trip.Trip, error)
}

type Handler struct {
	Usecase Usecase
	Created func(context.Context)
}

func (h *Handler) CreateTrip(ctx context.Context, req *api.CreateTripRequest) (*api.Trip, error) {
	input, err := decode(req)
	if err != nil {
		return nil, codec.Error(err)
	}
	value, err := h.Usecase.Create(ctx, input)
	if err != nil {
		return nil, codec.Error(err)
	}
	h.Created(ctx)
	return codec.Trip(value), nil
}

func decode(req *api.CreateTripRequest) (trip.Data, error) {
	user, err := codec.ID(req.GetUserId(), "user_id")
	if err != nil {
		return trip.Data{}, err
	}
	driver, err := codec.ID(req.GetDriverId(), "driver_id")
	if err != nil {
		return trip.Data{}, err
	}
	start, err := codec.Point(req.GetStartPoint(), "start_point")
	if err != nil {
		return trip.Data{}, err
	}
	end, err := codec.Point(req.GetEndPoint(), "end_point")
	if err != nil {
		return trip.Data{}, err
	}
	return trip.Data{UserID: user, DriverID: driver, StartPoint: start, EndPoint: end, Price: req.GetPrice()}, nil
}
