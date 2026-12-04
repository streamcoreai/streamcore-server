package signaling

import (
	"context"
	"time"
)

// TokenGrant is what a verified token says about the session it may open,
// apart from who is calling.
type TokenGrant struct {
	// MaxSession is the token's own time limit. Zero leaves the session on
	// server.max_session_ms.
	MaxSession time.Duration

	// ID is set for a single-use token: it may open one session and no more.
	// Resuming that session, restarting its ICE and deleting it still work.
	ID string

	// Expires is when the token stops verifying, which is how long a used ID
	// has to be remembered.
	Expires time.Time
}

type tokenGrantKey struct{}

// WithTokenGrant attaches a grant read from a token whose signature has
// already been checked.
func WithTokenGrant(ctx context.Context, grant TokenGrant) context.Context {
	if grant == (TokenGrant{}) {
		return ctx
	}
	return context.WithValue(ctx, tokenGrantKey{}, grant)
}

func TokenGrantFromContext(ctx context.Context) TokenGrant {
	grant, _ := ctx.Value(tokenGrantKey{}).(TokenGrant)
	return grant
}
