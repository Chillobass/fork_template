package trip

import (
	api "github.com/Chillobass/fork_template/internal/generated/trip/v1"
	"github.com/Chillobass/fork_template/internal/grpc/trip/addposition"
	"github.com/Chillobass/fork_template/internal/grpc/trip/create"
	"github.com/Chillobass/fork_template/internal/grpc/trip/finish"
	"github.com/Chillobass/fork_template/internal/grpc/trip/get"
	"github.com/Chillobass/fork_template/internal/grpc/trip/listpositions"
	"github.com/Chillobass/fork_template/internal/grpc/trip/watch"
)

type defaults struct {
	api.UnimplementedTripServiceServer
}

type (
	CreateHandler        = create.Handler
	GetHandler           = get.Handler
	FinishHandler        = finish.Handler
	AddPositionHandler   = addposition.Handler
	ListPositionsHandler = listpositions.Handler
	WatchHandler         = watch.Handler
)

// Embed the default implementation one level below the concrete handlers.
type Server struct {
	defaults
	*CreateHandler
	*GetHandler
	*FinishHandler
	*AddPositionHandler
	*ListPositionsHandler
	*WatchHandler
}

var _ api.TripServiceServer = (*Server)(nil)
