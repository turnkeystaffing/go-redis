package redis

import (
	"bufio"
	"context"
	"net"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// clientsFor builds each kind of client from cfg: standalone, Sentinel and read-only replica.
func clientsFor(t *testing.T, cfg ClientConfig) map[string]*redis.Options {
	t.Helper()
	sentinel := cfg
	sentinel.SentinelEnabled, sentinel.SentinelMasterName, sentinel.SentinelAddresses = true, "mymaster", []string{"127.0.0.1:1"}
	options := map[string]*redis.Options{}
	add := func(name string, client redis.UniversalClient, err error) {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Cleanup(func() { _ = client.Close() })
		options[name] = client.(*redis.Client).Options()
	}
	client, err := NewUniversalClient(&cfg)
	add("standalone", client, err)
	client, err = NewUniversalClient(&sentinel)
	add("sentinel", client, err)
	client, err = NewReadOnlyFailoverClient(&sentinel)
	add("replica", client, err)
	return options
}

type timeouts struct {
	dial, read, write, pool time.Duration
	context                 bool
}

func timeoutsOf(o *redis.Options) timeouts {
	return timeouts{o.DialTimeout, o.ReadTimeout, o.WriteTimeout, o.PoolTimeout, o.ContextTimeoutEnabled}
}

func TestClientConfig_TimeoutsReachEveryClient(t *testing.T) {
	want := timeouts{time.Second, 2 * time.Second, 4 * time.Second, 6 * time.Second, true}
	for name, options := range clientsFor(t, ClientConfig{
		Host: "127.0.0.1", Port: 1,
		DialTimeout: want.dial, ReadTimeout: want.read, WriteTimeout: want.write, PoolTimeout: want.pool,
		ContextTimeoutEnabled: want.context,
	}) {
		if got := timeoutsOf(options); got != want {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
}

// Without the settings a client is the same as before they existed: go-redis's own defaults.
func TestClientConfig_WithoutTimeouts_DefaultsUnchanged(t *testing.T) {
	want := timeouts{5 * time.Second, 3 * time.Second, 3 * time.Second, 4 * time.Second, false}
	for name, options := range clientsFor(t, ClientConfig{Host: "127.0.0.1", Port: 1}) {
		if got := timeoutsOf(options); got != want {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
}

// silentRedis answers the connection's setup and nothing after it.
func silentRedis(t *testing.T) (port int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return // the test is over
			}
			go func() {
				defer conn.Close()
				for lines := bufio.NewScanner(conn); lines.Scan(); {
					if lines.Text() == "hello" || lines.Text() == "HELLO" {
						_, _ = conn.Write([]byte("-ERR unknown command\r\n"))
					}
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

// With ContextTimeoutEnabled a command ends with the caller's deadline, whatever the read timeout.
func TestClientConfig_ContextTimeoutEnabled_CommandEndsAtTheDeadline(t *testing.T) {
	client, err := NewUniversalClient(&ClientConfig{
		Host: "127.0.0.1", Port: silentRedis(t), ReadTimeout: 10 * time.Second, ContextTimeoutEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := NewPrefixedClient(client, "test:").Set(ctx, "key", "value", 0); err == nil {
		t.Fatal("no error from a Redis that doesn't answer")
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Errorf("waited %v, past the deadline of 200ms", waited)
	}
}
