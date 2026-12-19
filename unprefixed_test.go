package redis

import (
	"context"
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
