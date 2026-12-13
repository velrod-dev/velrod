// Package actor carries who a request acts for, so the runs it starts record who asked for them.
package actor

import (
	"context"

	"github.com/google/uuid"
)

// Actor is who asked for something: an account, and the name it had then. The zero Actor is no one, as for what the
// worker does on its own. Actors compare by value.
type Actor struct {
	// ID is null once the account is removed; the name stays
	ID   uuid.NullUUID
	Name string
}

type key struct{}

// With returns a copy of ctx that acts for a.
func With(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, key{}, a)
}

// From returns who ctx acts for, or the zero Actor.
func From(ctx context.Context) Actor {
	a, _ := ctx.Value(key{}).(Actor)
	return a
}
