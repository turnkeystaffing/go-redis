package redis

import (
	"context"
	"errors"
	"fmt"
	"time"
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
		return failingClient{err: ErrNoUnprefixedView}, nil
	}, nil)
}

// ErrNoUnprefixedView is returned by every command of a lazy client's unprefixed view when
// the client the lazy client resolved to has no unprefixed view (LazyFallbackClient.Unprefixed).
// It is permanent for that view, and it is returned at once: blocking commands such as BRPop
// do not wait out their timeout, so a caller that retries backs off first, as it does for an
// unreachable Redis.
var ErrNoUnprefixedView = errors.New("redis: client has no unprefixed view, so shared keys are not reachable through it")

// failingClient answers every command with err and touches no connection: its Close is a
// no-op, and it is its own replica and its own unprefixed view.
type failingClient struct{ err error }

func (failingClient) GetPrefix() string                                  { return "" }
func (f failingClient) Get(context.Context, string) (CacheResult, error) { return CacheResult{}, f.err }
func (f failingClient) GetDel(context.Context, string) (CacheResult, error) {
	return CacheResult{}, f.err
}
func (f failingClient) Set(context.Context, string, interface{}, time.Duration) error {
	return f.err
}
func (f failingClient) SetNX(context.Context, string, interface{}, time.Duration) (bool, error) {
	return false, f.err
}
func (f failingClient) Del(context.Context, ...string) (int64, error)    { return 0, f.err }
func (f failingClient) Exists(context.Context, ...string) (int64, error) { return 0, f.err }
func (f failingClient) Expire(context.Context, string, time.Duration) (bool, error) {
	return false, f.err
}
func (f failingClient) TTL(context.Context, string) (time.Duration, error) { return 0, f.err }
func (f failingClient) Keys(context.Context, string) ([]string, error)     { return nil, f.err }
func (f failingClient) Scan(context.Context, uint64, string, int64) ScanCommand {
	return failingScanCmd(f)
}
func (f failingClient) HGet(context.Context, string, string) (CacheResult, error) {
	return CacheResult{}, f.err
}
func (f failingClient) HSet(context.Context, string, string, interface{}) error { return f.err }
func (f failingClient) HDel(context.Context, string, ...string) (int64, error)  { return 0, f.err }
func (f failingClient) SAdd(context.Context, string, ...interface{}) (int64, error) {
	return 0, f.err
}
func (f failingClient) SRem(context.Context, string, ...interface{}) (int64, error) {
	return 0, f.err
}
func (f failingClient) SMembers(context.Context, string) ([]string, error) { return nil, f.err }
func (f failingClient) SCard(context.Context, string) (int64, error)       { return 0, f.err }
func (f failingClient) LPush(context.Context, string, ...interface{}) (int64, error) {
	return 0, f.err
}
func (f failingClient) LLen(context.Context, string) (int64, error) { return 0, f.err }
func (f failingClient) BRPop(context.Context, time.Duration, ...string) ([]string, error) {
	return nil, f.err
}
func (f failingClient) Eval(context.Context, string, []string, ...interface{}) (interface{}, error) {
	return nil, f.err
}
func (f failingClient) Pipeline() RedisPipeliner                        { return failingPipeliner(f) }
func (f failingClient) Ping(context.Context) error                      { return f.err }
func (f failingClient) Info(context.Context, ...string) (string, error) { return "", f.err }
func (failingClient) Close() error                                      { return nil }
func (f failingClient) ReadReplica() RedisClient                        { return f }
func (f failingClient) Unprefixed() RedisClient                         { return f }

// failingScanCmd, failingPipeliner and its commands carry the failing client's error into
// the deferred results.
type failingScanCmd struct{ err error }

func (failingScanCmd) Val() ([]string, uint64)             { return nil, 0 }
func (f failingScanCmd) Result() ([]string, uint64, error) { return nil, 0, f.err }

type failingPipeliner struct{ err error }

func (f failingPipeliner) Incr(context.Context, string) IntCommand { return failingIntCmd(f) }
func (f failingPipeliner) Expire(context.Context, string, time.Duration) BoolCommand {
	return failingBoolCmd(f)
}
func (f failingPipeliner) Exec(context.Context) error { return f.err }

type failingIntCmd struct{ err error }

func (failingIntCmd) Val() int64               { return 0 }
func (f failingIntCmd) Result() (int64, error) { return 0, f.err }

type failingBoolCmd struct{ err error }

func (failingBoolCmd) Val() bool               { return false }
func (f failingBoolCmd) Result() (bool, error) { return false, f.err }

// Unprefixed returns the noop client itself: it has no keys.
func (n *noopClient) Unprefixed() RedisClient { return n }

var (
	_ RedisClient  = failingClient{}
	_ Unprefixable = failingClient{}
	_ Unprefixable = (*PrefixedClient)(nil)
	_ Unprefixable = (*LazyFallbackClient)(nil)
	_ Unprefixable = (*noopClient)(nil)
)
