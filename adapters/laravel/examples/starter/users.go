package main

import (
	"context"
	"github.com/nicolasvlachos/nvl-media/media"
)

// Replace this one-user example with the application's own Laravel provider.
type user struct{ digest string }

func (user) AuthIdentifier() string    { return editor.ID }
func (u user) AuthPassword() string    { return u.digest }
func (user) AuthRememberToken() string { return "" }

type directory struct{ u user }

func (d directory) Find(_ context.Context, id string) (*user, error) {
	if id == editor.ID {
		return &d.u, nil
	}
	return nil, nil
}
func (d directory) FindForLogin(ctx context.Context, id string) (*user, error) {
	return d.Find(ctx, id)
}
func (d directory) FindByEmail(ctx context.Context, id string) (*user, error) { return d.Find(ctx, id) }
func (directory) UpdatePassword(context.Context, *user, string) error         { return media.ErrForbidden }
func (directory) UpdateRememberToken(context.Context, *user, string) error    { return media.ErrForbidden }
