package api

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRouter accepts API connections on a local port, logs every one in and
// answers each command with !done. A command named /drop closes the
// connection instead of answering, the way a lost link would.
type fakeRouter struct {
	ln     net.Listener
	logins atomic.Int32
	drops  atomic.Int32

	mu    sync.Mutex
	conns []net.Conn
}

func startRouter(t *testing.T) *fakeRouter {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	r := &fakeRouter{ln: ln}
	go r.accept()
	t.Cleanup(r.stop)
	return r
}

func (r *fakeRouter) addr() string { return r.ln.Addr().String() }

func (r *fakeRouter) accept() {
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		r.conns = append(r.conns, conn)
		r.mu.Unlock()
		go r.serve(conn)
	}
}

func (r *fakeRouter) serve(conn net.Conn) {
	defer conn.Close()
	rd := proto.NewReader(conn)
	w := proto.NewWriter(conn)
	reply := func(words ...string) error {
		w.BeginSentence()
		for _, word := range words {
			w.WriteWord(word)
		}
		return w.EndSentence()
	}
	if _, err := rd.ReadSentence(); err != nil {
		return
	}
	if reply("!done") != nil {
		return
	}
	r.logins.Add(1)
	for {
		sen, err := rd.ReadSentence()
		if err != nil {
			return
		}
		if sen.Word == "/drop" {
			r.drops.Add(1)
			return
		}
		if reply("!done", ".tag="+sen.Tag) != nil {
			return
		}
	}
}

// dropAll closes every open connection from the router's side.
func (r *fakeRouter) dropAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		_ = c.Close()
	}
	r.conns = nil
}

// stop closes the listener and every open connection.
func (r *fakeRouter) stop() {
	_ = r.ln.Close()
	r.dropAll()
}

// waitLost waits until the client has noticed that its connection is gone.
func waitLost(t *testing.T, c *Client) {
	t.Helper()
	require.Eventually(t, func() bool {
		c.mu.Lock()
		s := c.s
		c.mu.Unlock()
		return s.lost()
	}, 2*time.Second, 5*time.Millisecond)
}

// countDials wraps the client's redial so the test can count attempts.
func countDials(c *Client) *atomic.Int32 {
	var n atomic.Int32
	next := c.redial
	c.redial = func(ctx context.Context) (*session, error) {
		n.Add(1)
		return next(ctx)
	}
	return &n
}

func dialRouter(t *testing.T, r *fakeRouter, opts ...ClientOption) *Client {
	t.Helper()
	c, err := Dial(r.addr(), "admin", "", opts...)
	require.NoError(t, err)
	// The reader starts with the first command; start it now so a dropped
	// connection is noticed without one.
	c.s.start()
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestReconnect_NextCommandDialsAgain(t *testing.T) {
	r := startRouter(t)
	hook := make(chan struct{}, 1)
	c := dialRouter(t, r, WithReconnect(true), WithOnReconnect(func() { hook <- struct{}{} }))
	ctx := context.Background()

	_, err := c.Print(ctx, "/ip/address")
	require.NoError(t, err)

	r.dropAll()
	waitLost(t, c)

	_, err = c.Print(ctx, "/ip/address")
	require.NoError(t, err)
	assert.Equal(t, int32(2), r.logins.Load())

	select {
	case <-hook:
	case <-time.After(2 * time.Second):
		t.Fatal("WithOnReconnect function was not called")
	}

	// A command on the new connection keeps working.
	_, err = c.Print(ctx, "/ip/address")
	require.NoError(t, err)
}

func TestReconnect_OffByDefault(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r)

	r.dropAll()
	waitLost(t, c)

	_, err := c.Print(context.Background(), "/ip/address")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection closed")
	assert.Equal(t, int32(1), r.logins.Load())
}

func TestReconnect_RunningCommandIsNotSentAgain(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	ctx := context.Background()

	_, err := c.Run(ctx, "/drop", nil)
	require.Error(t, err, "the command running when the link dropped fails")
	assert.Equal(t, int32(1), r.drops.Load())

	_, err = c.Print(ctx, "/ip/address")
	require.NoError(t, err)
	assert.Equal(t, int32(1), r.drops.Load(), "/drop was not sent again")
	assert.Equal(t, int32(2), r.logins.Load())
}

func TestReconnect_BacksOffWhileTheRouterIsDown(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	dials := countDials(c)
	now := time.Now()
	c.now = func() time.Time { return now }
	ctx := context.Background()

	r.stop()
	waitLost(t, c)

	_, err := c.Print(ctx, "/ip/address")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "routeros: reconnect")
	assert.Equal(t, int32(1), dials.Load())

	// Within the back-off, calls fail with the same error without dialing.
	_, err = c.Print(ctx, "/ip/address")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "routeros: reconnect")
	_, err = c.Listen(ctx, "/log/listen", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "routeros: listen: routeros: reconnect")
	assert.Equal(t, int32(1), dials.Load())

	// After the wait, the next call tries again and the wait doubles.
	now = now.Add(reconnectMinWait)
	_, err = c.Print(ctx, "/ip/address")
	require.Error(t, err)
	assert.Equal(t, int32(2), dials.Load())
	assert.Equal(t, 2*reconnectMinWait, c.wait)

	// The wait stops growing at the maximum.
	for range 10 {
		now = now.Add(reconnectMaxWait)
		_, _ = c.Print(ctx, "/ip/address")
	}
	assert.Equal(t, reconnectMaxWait, c.wait)
}

func TestReconnect_CallersShareOneAttempt(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	release := make(chan struct{})
	var dials atomic.Int32
	next := c.redial
	c.redial = func(ctx context.Context) (*session, error) {
		dials.Add(1)
		<-release
		return next(ctx)
	}

	r.dropAll()
	waitLost(t, c)

	const callers = 5
	errs := make(chan error, callers)
	for range callers {
		go func() {
			_, err := c.Print(context.Background(), "/ip/address")
			errs <- err
		}()
	}
	require.Eventually(t, func() bool { return dials.Load() == 1 }, 2*time.Second, time.Millisecond)
	close(release)
	for range callers {
		require.NoError(t, <-errs)
	}
	assert.Equal(t, int32(1), dials.Load())
}

func TestReconnect_CanceledWhileWaitingForAnotherCaller(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	release := make(chan struct{})
	started := make(chan struct{})
	next := c.redial
	c.redial = func(ctx context.Context) (*session, error) {
		close(started)
		<-release
		return next(ctx)
	}

	r.dropAll()
	waitLost(t, c)

	first := make(chan error, 1)
	go func() {
		_, err := c.Print(context.Background(), "/ip/address")
		first <- err
	}()
	<-started

	// A second caller waits for the first one's attempt and gives up when
	// its own context ends.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := c.Print(ctx, "/ip/address")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "routeros: reconnect")

	close(release)
	require.NoError(t, <-first)
}

func TestReconnect_CanceledDialStartsNoBackOff(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	c.redial = func(ctx context.Context) (*session, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	r.dropAll()
	waitLost(t, c)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := c.Print(ctx, "/ip/address")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, c.retryAt.IsZero(), "a canceled caller must not delay the next attempt")
	assert.NoError(t, c.lastErr)
}

func TestReconnect_NotAfterClose(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	dials := countDials(c)

	require.NoError(t, c.Close())
	_, err := c.Print(context.Background(), "/ip/address")
	require.ErrorIs(t, err, net.ErrClosed)
	assert.Zero(t, dials.Load())
}

func TestReconnect_CloseWhileDialing(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	release := make(chan struct{})
	started := make(chan struct{})
	var dialed *session
	next := c.redial
	c.redial = func(ctx context.Context) (*session, error) {
		close(started)
		<-release
		s, err := next(ctx)
		dialed = s
		return s, err
	}

	r.dropAll()
	waitLost(t, c)

	done := make(chan error, 1)
	go func() {
		_, err := c.Print(context.Background(), "/ip/address")
		done <- err
	}()
	<-started
	require.NoError(t, c.Close())
	close(release)

	err := <-done
	require.Error(t, err)
	require.NotNil(t, dialed)
	assert.True(t, dialed.lost(), "the connection dialed during Close is closed")
	assert.NotSame(t, dialed, c.s, "the closed client keeps its old connection")
}

func TestReconnect_ListenRunsOnTheNewConnection(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))

	r.dropAll()
	waitLost(t, c)

	l, err := c.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	for range l.Chan() {
	}
	require.NoError(t, l.Err())
	assert.Equal(t, int32(2), r.logins.Load())
}

func TestReconnect_DialFailureKeepsTheCause(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	cause := errors.New("router unreachable")
	c.redial = func(context.Context) (*session, error) { return nil, cause }

	r.dropAll()
	waitLost(t, c)

	_, err := c.Print(context.Background(), "/ip/address")
	require.ErrorIs(t, err, cause)
}
