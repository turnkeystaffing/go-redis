package redis

// Unprefixable is implemented by clients that can give a view of themselves without their
// key prefix. It is for keys shared between services, such as go-audit's fallback queue
// (audit:fallback:queue), which every service must reach under the same name whatever its
// own prefix. Everything else keeps using the prefixed client.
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
// one is set) that adds no prefix. Its Close is a no-op: the connection belongs to p.
func (p *PrefixedClient) Unprefixed() RedisClient {
	view := &PrefixedClient{client: p.client, prefix: "", view: true}
	if p.replica != nil {
		view.replica = &PrefixedClient{client: p.replica.client, prefix: "", view: true}
	}
	return view
}

// Unprefixed returns a lazy view: taking it does not connect; its first use resolves l
// (sharing l's connection) and uses the resolved client's unprefixed view.
func (l *LazyFallbackClient) Unprefixed() RedisClient {
	return NewLazyFallbackClient(func() (RedisClient, error) {
		view, _ := AsUnprefixed(l.resolve())
		return view, nil
	}, nil)
}

// Unprefixed returns the noop client itself: it has no keys.
func (n *noopClient) Unprefixed() RedisClient { return n }

var (
	_ Unprefixable = (*PrefixedClient)(nil)
	_ Unprefixable = (*LazyFallbackClient)(nil)
	_ Unprefixable = (*noopClient)(nil)
)
