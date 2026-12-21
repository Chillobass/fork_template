package createcommand

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
)

type txManager interface {
	Do(context.Context, func(context.Context) error) error
}

type inbox interface {
	ClaimCommand(context.Context, uuid.UUID, uuid.UUID) (bool, error)
}

type tripCreator interface {
	CreateWithID(context.Context, uuid.UUID, trip.Data) (trip.Trip, error)
}

type Usecase struct {
	tx         txManager
	inbox      inbox
	creator    tripCreator
	invalidate func(context.Context, uuid.UUID)
}

func New(tx txManager, inbox inbox, creator tripCreator, invalidate func(context.Context, uuid.UUID)) *Usecase {
	return &Usecase{tx: tx, inbox: inbox, creator: creator, invalidate: invalidate}
}

func (u *Usecase) Create(ctx context.Context, commandID uuid.UUID, data trip.Data) (duplicate bool, err error) {
	tripID := uuid.New()
	err = u.tx.Do(ctx, func(ctx context.Context) error {
		claimed, err := u.inbox.ClaimCommand(ctx, commandID, tripID)
		if err != nil {
			return err
		}
		if !claimed {
			duplicate = true
			return nil
		}
		_, err = u.creator.CreateWithID(ctx, tripID, data)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("create trip from command: %w", err)
	}
	if !duplicate {
		u.invalidate(ctx, tripID)
	}
	return duplicate, nil
}
