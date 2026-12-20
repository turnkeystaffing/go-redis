package redis

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingHook answers every command without a server and records its arguments,
// so a test can see the keys a client sends.
type recordingHook struct {
	mu   sync.Mutex
	cmds [][]interface{}
}

func (h *recordingHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}

func (h *recordingHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.cmds = append(h.cmds, cmd.Args())
		return nil
	}
}

func (h *recordingHook) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(_ context.Context, cmds []redis.Cmder) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, cmd := range cmds {
			h.cmds = append(h.cmds, cmd.Args())
		}
		return nil
	}
}

// keys returns the second argument (the key) of every recorded command.
func (h *recordingHook) keys() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.cmds))
	for _, args := range h.cmds {
		if len(args) > 1 {
			keys = append(keys, args[1].(string))
		}
	}
	return keys
}

func newRecordingClient(t *testing.T) (*redis.Client, *recordingHook) {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	hook := &recordingHook{}
	rdb.AddHook(hook)
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb, hook
}

// AIN-347 AC-20: Unprefixed returns a view on the same connection that uses keys exactly
// as given, for keys shared between services (go-audit's fallback queue); the
// PrefixedClient itself still adds its prefix.
func TestPrefixedClient_Unprefixed_UsesKeysAsGiven(t *testing.T) {
	ctx := context.Background()
	rdb, hook := newRecordingClient(t)
	p := NewPrefixedClient(rdb, "auth:")

	u := p.Unprefixed()
	require.NotNil(t, u)
	assert.Equal(t, "", u.GetPrefix())
	assert.Equal(t, "auth:", p.GetPrefix(), "the PrefixedClient keeps its prefix")

	_, _ = u.LPush(ctx, "audit:fallback:queue", "event")
	_, _ = u.LLen(ctx, "audit:fallback:queue")
	_, _ = u.Expire(ctx, "audit:fallback:deadletter", time.Hour)
	_, _ = u.BRPop(ctx, time.Second, "audit:fallback:queue")
	_, _ = p.LPush(ctx, "x", "v")

	assert.Equal(t, []string{
		"audit:fallback:queue",
		"audit:fallback:queue",
		"audit:fallback:deadletter",
		"audit:fallback:queue",
		"auth:x",
	}, hook.keys())
}

// closeRecorder is the shared connection, recording whether it was closed.
type closeRecorder struct {
	*redis.Client
	closed atomic.Bool
}

func (c *closeRecorder) Close() error {
	c.closed.Store(true)
	return nil
}

// Closing the view must not close the connection the PrefixedClient still uses; closing
// the PrefixedClient still does.
func TestPrefixedClient_Unprefixed_CloseLeavesConnectionOpen(t *testing.T) {
	rdb, _ := newRecordingClient(t)
	conn := &closeRecorder{Client: rdb}
	p := NewPrefixedClient(conn, "auth:")

	require.NoError(t, p.Unprefixed().Close())
	assert.False(t, conn.closed.Load(), "closing the view leaves the shared connection open")

	require.NoError(t, p.Close())
	assert.True(t, conn.closed.Load(), "closing the PrefixedClient closes it")
}

// The view's read replica is the replica connection, also without the prefix.
func TestPrefixedClient_Unprefixed_ReadReplicaUnprefixed(t *testing.T) {
	ctx := context.Background()
	rdb, _ := newRecordingClient(t)
	replica, replicaHook := newRecordingClient(t)
	p := NewPrefixedClient(rdb, "auth:")
	p.SetReplicaClient(replica)

	_, _ = p.Unprefixed().ReadReplica().LLen(ctx, "audit:fallback:queue")
	_, _ = p.ReadReplica().LLen(ctx, "x")

	assert.Equal(t, []string{"audit:fallback:queue", "auth:x"}, replicaHook.keys())
}

func TestNoopClient_Unprefixed(t *testing.T) {
	u, ok := AsUnprefixed(NewNoopClient())
	require.True(t, ok)
	assert.Equal(t, "", u.GetPrefix())
	_, err := u.LPush(context.Background(), "audit:fallback:queue", "event")
	assert.NoError(t, err)
}

// The lazy client's view stays lazy: it connects only when first used, and then uses the
// resolved client's unprefixed view.
func TestLazyFallbackClient_Unprefixed_StaysLazy(t *testing.T) {
	ctx := context.Background()
	rdb, hook := newRecordingClient(t)
	var calls atomic.Int32
	lazy := NewLazyFallbackClient(func() (RedisClient, error) {
		calls.Add(1)
		return NewPrefixedClient(rdb, "auth:"), nil
	}, nil)

	u, ok := AsUnprefixed(lazy)
	require.True(t, ok)
	assert.Zero(t, calls.Load(), "taking the view does not connect")

	_, _ = u.LPush(ctx, "audit:fallback:queue", "event")
	_, _ = lazy.LPush(ctx, "x", "v")

	assert.Equal(t, int32(1), calls.Load(), "the view and the client share one connection")
	assert.Equal(t, []string{"audit:fallback:queue", "auth:x"}, hook.keys())
	assert.Equal(t, "", u.GetPrefix())
}

// A client that offers no unprefixed view is returned as it is, and the caller is told.
func TestAsUnprefixed_ClientWithoutView(t *testing.T) {
	var c RedisClient = &prefixOnlyClient{}
	u, ok := AsUnprefixed(c)
	assert.False(t, ok)
	assert.Same(t, c, u)
}

// prefixOnlyClient implements RedisClient but not Unprefixable, like a service's own fake.
type prefixOnlyClient struct{ RedisClient }

// A lazy client whose factory returns a client without an unprefixed view: the view fails
// closed. Every command through it returns ErrNoUnprefixedView and reaches no key, so a caller
// such as go-audit sees an error and tries its next tier instead of writing shared keys under
// the client's prefix. The lazy client's warning says so once, and closing the view or its
// replica leaves the shared connection open.
func TestLazyFallbackClient_Unprefixed_ResolvedClientWithoutViewFails(t *testing.T) {
	ctx := context.Background()
	rdb, hook := newRecordingClient(t)
	conn := &closeRecorder{Client: rdb}
	var warnings []string
	lazy := NewLazyFallbackClient(func() (RedisClient, error) {
		return &prefixOnlyClient{RedisClient: NewPrefixedClient(conn, "auth:")}, nil
	}, func(msg string) { warnings = append(warnings, msg) })

	u, ok := AsUnprefixed(lazy)
	require.True(t, ok, "a lazy client can't know before it connects")
	_, err := u.LPush(ctx, "audit:fallback:queue", "event")
	require.ErrorIs(t, err, ErrNoUnprefixedView)
	_, err = u.BRPop(ctx, time.Millisecond, "audit:fallback:queue")
	require.ErrorIs(t, err, ErrNoUnprefixedView)
	assert.ErrorIs(t, u.Ping(ctx), ErrNoUnprefixedView, "health checks through the view see it too")

	assert.Empty(t, hook.keys(), "no command reaches Redis")
	require.Len(t, warnings, 1, "warned once")
	assert.Contains(t, warnings[0], "no unprefixed view")
	assert.Contains(t, warnings[0], "prefixOnlyClient", "the warning names the client's type")

	require.NoError(t, u.Close())
	assert.False(t, conn.closed.Load(), "closing the view leaves the shared connection open")
	r := u.ReadReplica()
	_, err = r.LPush(ctx, "audit:fallback:queue", "event")
	assert.ErrorIs(t, err, ErrNoUnprefixedView, "the view's replica fails too")
	require.NoError(t, r.Close())
	assert.False(t, conn.closed.Load(), "closing the view's replica leaves it open too")

	// A view of the failing view, or of its replica, fails closed too.
	for name, c := range map[string]RedisClient{"view": u, "replica": r} {
		v, ok := AsUnprefixed(c)
		require.True(t, ok, name)
		_, err = v.LPush(ctx, "audit:fallback:queue", "event")
		assert.ErrorIs(t, err, ErrNoUnprefixedView, name)
	}

	// A second view of the same lazy client fails too and does not warn again.
	_, err = lazy.Unprefixed().LPush(ctx, "audit:fallback:queue", "event")
	assert.ErrorIs(t, err, ErrNoUnprefixedView)
	assert.Len(t, warnings, 1, "warned once per lazy client")

	// The lazy client itself keeps working with its prefix.
	_, err = lazy.LPush(ctx, "x", "v")
	require.NoError(t, err)
	assert.Equal(t, []string{"auth:x"}, hook.keys())
}

// The view fails closed whatever the resolved client's prefix, an empty one included (a client
// without a view can't promise its keys are used as given), and a nil warning callback does
// not panic.
func TestLazyFallbackClient_Unprefixed_NoViewFailsWhateverThePrefix(t *testing.T) {
	ctx := context.Background()
	rdb, hook := newRecordingClient(t)
	quiet := NewLazyFallbackClient(func() (RedisClient, error) {
		return &prefixOnlyClient{RedisClient: NewPrefixedClient(rdb, "auth:")}, nil
	}, nil)
	_, err := quiet.Unprefixed().LPush(ctx, "audit:fallback:queue", "event")
	require.ErrorIs(t, err, ErrNoUnprefixedView)

	var warnings []string
	// NewPrefixedClient replaces an empty prefix with a default one; a view has none.
	empty := &prefixOnlyClient{RedisClient: NewPrefixedClient(rdb, "auth:").Unprefixed()}
	require.Equal(t, "", empty.GetPrefix())
	noPrefix := NewLazyFallbackClient(func() (RedisClient, error) {
		return empty, nil
	}, func(msg string) { warnings = append(warnings, msg) })
	_, err = noPrefix.Unprefixed().LPush(ctx, "audit:fallback:queue", "event")
	require.ErrorIs(t, err, ErrNoUnprefixedView)
	assert.Len(t, warnings, 1, "an empty prefix is warned about too")
	assert.Empty(t, hook.keys())
}

// Every method of the failing view returns ErrNoUnprefixedView, the deferred ones (Scan, a
// pipeline) included, and none reaches Redis.
func TestLazyFallbackClient_Unprefixed_FailingViewEveryMethod(t *testing.T) {
	ctx := context.Background()
	rdb, hook := newRecordingClient(t)
	lazy := NewLazyFallbackClient(func() (RedisClient, error) {
		return &prefixOnlyClient{RedisClient: NewPrefixedClient(rdb, "auth:")}, nil
	}, nil)
	u := lazy.Unprefixed()

	errs := map[string]error{}
	var r CacheResult
	r, errs["Get"] = u.Get(ctx, "k")
	assert.Equal(t, CacheResult{}, r)
	r, errs["GetDel"] = u.GetDel(ctx, "k")
	assert.Equal(t, CacheResult{}, r)
	errs["Set"] = u.Set(ctx, "k", "v", time.Minute)
	acquired, err := u.SetNX(ctx, "k", "v", time.Minute)
	errs["SetNX"] = err
	assert.False(t, acquired, "a failing SetNX acquires nothing")
	_, errs["Del"] = u.Del(ctx, "k")
	_, errs["Exists"] = u.Exists(ctx, "k")
	_, errs["Expire"] = u.Expire(ctx, "k", time.Minute)
	_, errs["TTL"] = u.TTL(ctx, "k")
	keys, err := u.Keys(ctx, "k*")
	errs["Keys"] = err
	assert.Nil(t, keys)
	scanKeys, scanCursor, err := u.Scan(ctx, 0, "k*", 10).Result()
	errs["Scan"] = err
	assert.Nil(t, scanKeys)
	assert.Zero(t, scanCursor)
	r, errs["HGet"] = u.HGet(ctx, "k", "f")
	assert.Equal(t, CacheResult{}, r)
	errs["HSet"] = u.HSet(ctx, "k", "f", "v")
	_, errs["HDel"] = u.HDel(ctx, "k", "f")
	_, errs["SAdd"] = u.SAdd(ctx, "k", "m")
	_, errs["SRem"] = u.SRem(ctx, "k", "m")
	_, errs["SMembers"] = u.SMembers(ctx, "k")
	_, errs["SCard"] = u.SCard(ctx, "k")
	_, errs["LPush"] = u.LPush(ctx, "k", "v")
	_, errs["LLen"] = u.LLen(ctx, "k")
	_, errs["BRPop"] = u.BRPop(ctx, time.Millisecond, "k")
	_, errs["Eval"] = u.Eval(ctx, "return 1", []string{"k"})
	errs["Ping"] = u.Ping(ctx)
	info, err := u.Info(ctx)
	errs["Info"] = err
	assert.Empty(t, info)

	pipe := u.Pipeline()
	incr := pipe.Incr(ctx, "k")
	expire := pipe.Expire(ctx, "k", time.Minute)
	errs["Pipeline.Exec"] = pipe.Exec(ctx)
	incrN, err := incr.Result()
	errs["Pipeline.Incr"] = err
	assert.Zero(t, incrN)
	expireSet, err := expire.Result()
	errs["Pipeline.Expire"] = err
	assert.False(t, expireSet)

	for name, err := range errs {
		assert.ErrorIs(t, err, ErrNoUnprefixedView, name)
	}
	keys, cursor := u.Scan(ctx, 0, "k*", 10).Val()
	assert.Empty(t, keys)
	assert.Zero(t, cursor)
	assert.Zero(t, incr.Val())
	assert.False(t, expire.Val())
	assert.Equal(t, "", u.GetPrefix(), "the view adds no prefix")
	assert.Empty(t, hook.keys(), "no command reaches Redis")
}

// Closing a resolved lazy view leaves the lazy client's connection open; closing the lazy
// client closes it.
func TestLazyFallbackClient_Unprefixed_CloseLeavesConnectionOpen(t *testing.T) {
	ctx := context.Background()
	rdb, _ := newRecordingClient(t)
	conn := &closeRecorder{Client: rdb}
	lazy := NewLazyFallbackClient(func() (RedisClient, error) {
		return NewPrefixedClient(conn, "auth:"), nil
	}, nil)

	u, _ := AsUnprefixed(lazy)
	_, _ = u.LPush(ctx, "audit:fallback:queue", "event")
	require.NoError(t, u.Close())
	assert.False(t, conn.closed.Load())

	require.NoError(t, lazy.Close())
	assert.True(t, conn.closed.Load())
}

// When the lazy client's factory fails, its view is a noop too.
func TestLazyFallbackClient_Unprefixed_FactoryFails(t *testing.T) {
	lazy := NewLazyFallbackClient(func() (RedisClient, error) {
		return nil, errors.New("redis down")
	}, nil)

	u, ok := AsUnprefixed(lazy)
	require.True(t, ok)
	_, err := u.BRPop(context.Background(), time.Millisecond, "audit:fallback:queue")
	assert.ErrorIs(t, err, redis.Nil, "noop behaviour")
	assert.Equal(t, "", u.GetPrefix())
}

// A pipeline taken from the view adds no prefix either.
func TestPrefixedClient_Unprefixed_Pipeline(t *testing.T) {
	ctx := context.Background()
	rdb, hook := newRecordingClient(t)
	u := NewPrefixedClient(rdb, "auth:").Unprefixed()

	pipe := u.Pipeline()
	pipe.Expire(ctx, "audit:fallback:deadletter", time.Hour)
	require.NoError(t, pipe.Exec(ctx))

	assert.Equal(t, []string{"audit:fallback:deadletter"}, hook.keys())
}

// Closing the view's read replica leaves the replica connection open.
func TestPrefixedClient_Unprefixed_ReplicaCloseLeavesConnectionOpen(t *testing.T) {
	rdb, _ := newRecordingClient(t)
	replicaRdb, _ := newRecordingClient(t)
	replica := &closeRecorder{Client: replicaRdb}
	p := NewPrefixedClient(rdb, "auth:")
	p.SetReplicaClient(replica)

	r := p.Unprefixed().ReadReplica()
	assert.Equal(t, "", r.GetPrefix())
	require.NoError(t, r.Close())
	assert.False(t, replica.closed.Load())
}

// The mock's view stores keys as given, like the mock itself, and reports no prefix,
// like the real views.
func TestMockRedisClient_Unprefixed(t *testing.T) {
	ctx := context.Background()
	m := NewMockRedisClient()

	u, ok := AsUnprefixed(m)
	require.True(t, ok)
	assert.Equal(t, "", u.GetPrefix())
	assert.Equal(t, "get-native-auth:", m.GetPrefix())

	_, err := u.LPush(ctx, "audit:fallback:queue", "event")
	require.NoError(t, err)
	n, err := m.LLen(ctx, "audit:fallback:queue")
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "the view shares the mock's storage")
	assert.Equal(t, "", u.ReadReplica().GetPrefix())
	v, ok := AsUnprefixed(u)
	require.True(t, ok)
	assert.Equal(t, "", v.GetPrefix())
}
