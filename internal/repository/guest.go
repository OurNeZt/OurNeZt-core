package repository

import (
	"context"
	"errors"
	"time"
)

type GuestPolicy struct {
	Idle, Maximum time.Duration
	Capacity      int
}

func (p GuestPolicy) Valid() bool {
	return p.Idle >= time.Second && p.Maximum >= p.Idle && p.Idle%time.Second == 0 && p.Maximum%time.Second == 0 && p.Capacity > 0
}

type GuestPlan struct {
	FamilyID, Version string
	Example           bool
	Expires, Absolute time.Time
	IdleSeconds       int64
}

type GuestAction int

const (
	GuestResolve GuestAction = iota
	GuestRead
	GuestWrite
	GuestClear
)

var ErrStaleGuest = errors.New("guest plan changed, reload before trying again")

type GuestOperation func(context.Context, GuestPlan) error

type Guests interface {
	CreateGuest(context.Context, string, bool, GuestPolicy, GuestOperation) (GuestPlan, error)
	WithGuest(context.Context, string, string, GuestAction, GuestOperation) (GuestPlan, error)
}
