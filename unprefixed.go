package redis

import (
	"errors"
	"fmt"
)

// Unprefixable is implemented by clients that can give a view of themselves without their
// key prefix. It is for keys shared between services, such as go-audit's fallback queue
// (audit:fallback:queue), which every service must reach under the same name whatever its
// own prefix. Everything else keeps using the prefixed client.
//
// The view reaches every key in the Redis database (Keys, Scan, Del and Eval included),
// across all services' prefixes: use it only with fixed, shared key names, never with key
// names or patterns taken from input. The prefix is a naming convention, not a security
// boundary; restrict what a service may touch with Redis ACLs.
//
// It is a separate interface, not part of RedisClient, so existing RedisClient
// implementations (test fakes, wrappers) keep compiling.
type Unprefixable interface {
	// Unprefixed returns a client on the same connection whose commands use keys exactly
	// as given. Closing it does not close the shared connection. A lazy client's view whose
	// resolved client has no view fails closed instead: every command returns
	// ErrNoUnprefixedView (see LazyFallbackClient.Unprefixed).
	Unprefixed() RedisClient
}

// AsUnprefixed returns c's unprefixed view and true when c offers one, or c itself and
// false when it does not (its keys keep c's prefix).
func AsUnprefixed(c RedisClient) (RedisClient, bool) {
	if u, ok := c.(Unprefixable); ok {
		return u.Unprefixed(), true
	}
	return c, false
}

// Unprefixed returns a view of p on the same connection (and the same read replica, when
// one is set) that adds no prefix. Its Close is a no-op: the connection belongs to p. The
// replica is taken when the view is: set it on p before taking the view.
func (p *PrefixedClient) Unprefixed() RedisClient {
	view := &PrefixedClient{client: p.client, prefix: "", view: true}
	if p.replica != nil {
		view.replica = &PrefixedClient{client: p.replica.client, prefix: "", view: true}
	}
	return view
}

// Unprefixed returns a lazy view: taking it does not connect; its first use resolves l
// (sharing l's connection) and uses the resolved client's unprefixed view. AsUnprefixed
// reports true for a lazy client before it connects, so it can't know in advance whether the
// resolved client has a view. When it has none, the view fails closed: every command through
// it, and through its replica, returns ErrNoUnprefixedView and reaches no key, rather than
// using the client with its prefix, where the other services would never see the shared keys.
// l's warning says so once per lazy client. Closing the view leaves l's connection open.
func (l *LazyFallbackClient) Unprefixed() RedisClient {
	return NewLazyFallbackClient(func() (RedisClient, error) {
		resolved := l.resolve()
		if view, ok := AsUnprefixed(resolved); ok {
			return view, nil
		}
		if l.logWarn != nil {
			l.warnOnce.Do(func() {
				l.logWarn(fmt.Sprintf("Redis client %T has no unprefixed view: commands on shared keys fail", resolved))
			})
		}
		return &noopClient{err: ErrNoUnprefixedView}, nil
	}, nil)
}

// ErrNoUnprefixedView is returned by every command of a lazy client's unprefixed view when
// the client the lazy client resolved to has no unprefixed view (LazyFallbackClient.Unprefixed).
// It is permanent for that view, and it is returned at once: blocking commands such as BRPop
// do not wait out their timeout, so a caller that retries backs off first, as it does for an
// unreachable Redis.
var ErrNoUnprefixedView = errors.New("redis: client has no unprefixed view, so shared keys are not reachable through it")

// Unprefixed returns the noop client itself: it has no keys (or, with an error, reaches none).
func (n *noopClient) Unprefixed() RedisClient { return n }

var (
	_ Unprefixable = (*PrefixedClient)(nil)
	_ Unprefixable = (*LazyFallbackClient)(nil)
	_ Unprefixable = (*noopClient)(nil)
)
