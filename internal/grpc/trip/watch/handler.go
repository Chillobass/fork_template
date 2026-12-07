package watch

import (
	"context"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip/codec"
	"github.com/Chillobass/fork_template/internal/usecase/trip/updates"
)

const finishDrainTimeout = time.Second

type Usecase interface {
	Watch(context.Context, uuid.UUID) (*updates.Subscription, func(), error)
}

type Handler struct{ Usecase Usecase }

func (h *Handler) WatchTripPositions(req *api.WatchTripPositionsRequest, stream api.TripService_WatchTripPositionsServer) error {
	ctx := stream.Context()
	id, err := codec.ID(req.GetTripId(), "trip_id")
	if err != nil {
		return codec.Error(err)
	}
	sub, cancel, err := h.Usecase.Watch(ctx, id)
	if err != nil {
		return codec.Error(err)
	}
	defer cancel()
	if err := stream.SendHeader(metadata.MD{}); err != nil {
		return err
	}

	// Ending the RPC aborts any Send blocked by the client's HTTP/2 flow control.
	sendCtx, stopSend := context.WithCancel(ctx)
	defer stopSend()
	sent := make(chan error, 1)
	go func() { sent <- sendPositions(sendCtx, stream, sub) }()
	select {
	case err := <-sent:
		if err != nil {
			return err
		}
		return endStatus(sub.Reason())
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	case <-sub.Done():
		return drain(ctx, sub.Reason(), sent)
	}
}

func sendPositions(ctx context.Context, stream api.TripService_WatchTripPositionsServer, sub *updates.Subscription) error {
	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case point, ok := <-sub.Points():
			if !ok {
				return nil
			}
			if err := stream.Send(codec.Position(point)); err != nil {
				return err
			}
		}
	}
}

func drain(ctx context.Context, reason updates.EndReason, sent <-chan error) error {
	if reason != updates.Finished {
		return endStatus(reason)
	}
	timer := time.NewTimer(finishDrainTimeout)
	defer timer.Stop()
	select {
	case err := <-sent:
		return err
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	case <-timer.C:
		return status.Error(codes.ResourceExhausted, "could not drain positions to subscriber")
	}
}

func endStatus(reason updates.EndReason) error {
	switch reason {
	case updates.Overflow:
		return status.Error(codes.ResourceExhausted, "position subscriber too slow")
	case updates.Shutdown:
		return status.Error(codes.Unavailable, "service is shutting down")
	default:
		return nil
	}
}
