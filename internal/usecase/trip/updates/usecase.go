package updates

import (
	"context"
	"sync"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
)

type positionAdder interface {
	Add(context.Context, uuid.UUID, trip.PositionData) (trip.Position, error)
}

type tripFinisher interface {
	Finish(context.Context, uuid.UUID) (trip.Trip, error)
}

type tripGetter interface {
	Get(context.Context, uuid.UUID) (trip.Trip, error)
}

type Usecase struct {
	add              positionAdder
	finish           tripFinisher
	get              tripGetter
	hub              *Hub
	invalidate       func(context.Context, uuid.UUID)
	cancelPoll       func(context.Context, uuid.UUID) bool
	publishCompleted func(context.Context, trip.Trip)
	locks            [64]sync.Mutex
}

func New(add positionAdder, finish tripFinisher, get tripGetter, hub *Hub, invalidate func(context.Context, uuid.UUID),
	cancelPoll func(context.Context, uuid.UUID) bool, publishCompleted func(context.Context, trip.Trip),
) *Usecase {
	return &Usecase{
		add: add, finish: finish, get: get, hub: hub,
		invalidate: invalidate, cancelPoll: cancelPoll, publishCompleted: publishCompleted,
	}
}

func (u *Usecase) Add(ctx context.Context, id uuid.UUID, data trip.PositionData) (trip.Position, error) {
	lock := u.lock(id)
	lock.Lock()
	defer lock.Unlock()
	point, err := u.add.Add(ctx, id, data)
	if err != nil {
		return trip.Position{}, err
	}
	u.invalidate(ctx, id)
	u.cancelPoll(ctx, id)
	u.hub.deliver(point)
	return point, nil
}

func (u *Usecase) Finish(ctx context.Context, id uuid.UUID) (trip.Trip, error) {
	value, err := u.finishTrip(ctx, id)
	if err != nil {
		return trip.Trip{}, err
	}
	u.publishCompleted(ctx, value)
	return value, nil
}

func (u *Usecase) finishTrip(ctx context.Context, id uuid.UUID) (trip.Trip, error) {
	lock := u.lock(id)
	lock.Lock()
	defer lock.Unlock()
	value, err := u.finish.Finish(ctx, id)
	if err != nil {
		return trip.Trip{}, err
	}
	u.invalidate(ctx, id)
	u.cancelPoll(ctx, id)
	u.hub.finish(id)
	return value, nil
}

func (u *Usecase) Watch(ctx context.Context, id uuid.UUID) (*Subscription, func(), error) {
	lock := u.lock(id)
	lock.Lock()
	defer lock.Unlock()
	value, err := u.get.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if err := value.CanAddPosition(); err != nil {
		return nil, nil, err
	}
	subscription, cancel := u.hub.subscribe(id)
	return subscription, cancel, nil
}

// Order local notifications with database commits for the same trip.
func (u *Usecase) lock(id uuid.UUID) *sync.Mutex {
	return &u.locks[int(id[0])%len(u.locks)]
}
