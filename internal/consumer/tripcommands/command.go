package tripcommands

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
)

type point struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

type command struct {
	ID       uuid.UUID `json:"command_id"`
	UserID   uuid.UUID `json:"user_id"`
	DriverID uuid.UUID `json:"driver_id"`
	Start    point     `json:"start_point"`
	End      point     `json:"end_point"`
	Price    *int64    `json:"price"`
	IssuedAt time.Time `json:"issued_at"`
}

func decode(value []byte) (uuid.UUID, trip.Data, error) {
	var cmd command
	if err := json.Unmarshal(value, &cmd); err != nil {
		return uuid.Nil, trip.Data{}, fmt.Errorf("decode trip command: %w", err)
	}
	switch {
	case cmd.ID == uuid.Nil:
		return uuid.Nil, trip.Data{}, &trip.ValidationError{Field: "command_id", Detail: "must be a non-empty UUID"}
	case cmd.IssuedAt.IsZero():
		return uuid.Nil, trip.Data{}, &trip.ValidationError{Field: "issued_at", Detail: "is required"}
	case cmd.Price == nil:
		return uuid.Nil, trip.Data{}, &trip.ValidationError{Field: "price", Detail: "is required"}
	}
	start, err := cmd.Start.domain("start_point")
	if err != nil {
		return uuid.Nil, trip.Data{}, err
	}
	end, err := cmd.End.domain("end_point")
	if err != nil {
		return uuid.Nil, trip.Data{}, err
	}
	input := trip.Data{UserID: cmd.UserID, DriverID: cmd.DriverID, StartPoint: start, EndPoint: end, Price: *cmd.Price}
	if err := input.Validate(); err != nil {
		return uuid.Nil, trip.Data{}, err
	}
	return cmd.ID, input, nil
}

func (p point) domain(field string) (trip.Point, error) {
	if p.Latitude == nil || p.Longitude == nil {
		return trip.Point{}, &trip.ValidationError{Field: field, Detail: "requires latitude and longitude"}
	}
	return trip.Point{Latitude: *p.Latitude, Longitude: *p.Longitude}, nil
}
