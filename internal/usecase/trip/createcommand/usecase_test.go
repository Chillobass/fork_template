package createcommand

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
)

type store struct {
	duplicate bool
	commitErr error
	created   uuid.UUID
	committed bool
}

func (s *store) Do(ctx context.Context, fn func(context.Context) error) error {
	if err := fn(ctx); err != nil {
		return err
	}
	s.committed = s.commitErr == nil
	return s.commitErr
}

func (s *store) ClaimCommand(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	return !s.duplicate, nil
}

func (s *store) CreateWithID(_ context.Context, id uuid.UUID, _ trip.Data) (trip.Trip, error) {
	s.created = id
	return trip.Trip{ID: id}, nil
}

func TestCommandInvalidatesAfterCommit(t *testing.T) {
	for _, s := range []*store{{}, {duplicate: true}, {commitErr: errors.New("commit failed")}} {
		invalidated := 0
		uc := New(s, s, s, func(_ context.Context, id uuid.UUID) {
			if !s.committed || id == uuid.Nil || id != s.created {
				t.Fatalf("invalidated %s before commit or for wrong trip", id)
			}
			invalidated++
		})
		duplicate, err := uc.Create(t.Context(), uuid.New(), trip.Data{})
		want := 0
		if !s.duplicate && s.commitErr == nil {
			want = 1
		}
		if duplicate != s.duplicate || !errors.Is(err, s.commitErr) || invalidated != want {
			t.Fatalf("duplicate %v, error %v, invalidations %d, want %d", duplicate, err, invalidated, want)
		}
	}
}
