package redis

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
	// as given. Closing it does not close the shared connection.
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
// (sharing l's connection) and uses the resolved client's unprefixed view. A resolved
// client without one is used as it is: its keys keep its prefix, l's warning says so once
// per lazy client (not when the prefix is empty, as the keys are then already as given),
// and closing the view or its replica still leaves the shared connections open. AsUnprefixed
// reports true for a lazy client before it connects, so it can't know this in advance.
func (l *LazyFallbackClient) Unprefixed() RedisClient {
	return NewLazyFallbackClient(func() (RedisClient, error) {
		resolved := l.resolve()
		if view, ok := AsUnprefixed(resolved); ok {
			return view, nil
		}
		if prefix := resolved.GetPrefix(); prefix != "" && l.logWarn != nil {
			l.warnOnce.Do(func() {
				l.logWarn("Redis client has no unprefixed view: shared keys keep the prefix " + prefix)
			})
		}
		return noCloseClient{resolved}, nil
	}, nil)
}

// noCloseClient is a client used through a view: its Close, and its replica's, leave the
// connections, which belong to the client the view was taken from, open.
type noCloseClient struct{ RedisClient }

func (noCloseClient) Close() error { return nil }

func (c noCloseClient) ReadReplica() RedisClient { return noCloseClient{c.RedisClient.ReadReplica()} }

// Unprefixed returns the noop client itself: it has no keys.
func (n *noopClient) Unprefixed() RedisClient { return n }

var (
	_ Unprefixable = (*PrefixedClient)(nil)
	_ Unprefixable = (*LazyFallbackClient)(nil)
	_ Unprefixable = (*noopClient)(nil)
)
