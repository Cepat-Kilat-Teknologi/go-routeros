package api

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRouter accepts API connections on a local port, logs every one in and
// answers each command with !done. A few command names behave differently:
//
//   - /drop closes the connection, the way a lost link would.
//   - /stall makes the router stop answering anything on that connection
//     while it keeps reading, the way RouterOS 6 does when flooded.
//   - /slow is answered after slowFor; maxOpen records the most /slow
//     commands that waited for an answer at the same time on one
//     connection.
//   - /stream is never answered on its own, like a Listen command; a
//     /cancel for it ends it with an "interrupted" !trap and !done.
//   - /cancel is answered with !done, or with a !trap first when
//     trapCancel is set, as RouterOS does for a command that already ended.
type fakeRouter struct {
	ln         net.Listener
	logins     atomic.Int32
	drops      atomic.Int32
	maxOpen    atomic.Int32 // most /slow commands open at once on one connection
	trapCancel atomic.Bool

	mu    sync.Mutex
	conns []net.Conn
}

// startRouter starts a fakeRouter on a free local port. It is stopped when
// the test ends.
func startRouter(t *testing.T) *fakeRouter {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	r := &fakeRouter{ln: ln}
	go r.accept()
	t.Cleanup(r.stop)
	return r
}

// addr returns the host:port the router listens on.
func (r *fakeRouter) addr() string { return r.ln.Addr().String() }

// accept serves every incoming connection until the listener is closed.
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

// slowFor is how long the fake router takes to answer /slow.
const slowFor = 20 * time.Millisecond

// noteOpen records n as a candidate for maxOpen.
func (r *fakeRouter) noteOpen(n int32) {
	for {
		m := r.maxOpen.Load()
		if n <= m || r.maxOpen.CompareAndSwap(m, n) {
			return
		}
	}
}

// serve logs one connection in and answers its commands until it fails.
func (r *fakeRouter) serve(conn net.Conn) {
	defer conn.Close()
	rd := proto.NewReader(conn)
	w := proto.NewWriter(conn)
	var wmu sync.Mutex // /slow answers are written from other goroutines
	reply := func(words ...string) error {
		wmu.Lock()
		defer wmu.Unlock()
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
	stalled := false
	// slow holds the tags of /slow commands on this connection that are
	// neither answered nor canceled.
	var slowMu sync.Mutex
	slow := map[string]bool{}
	endSlow := func(tag string) bool {
		slowMu.Lock()
		defer slowMu.Unlock()
		if !slow[tag] {
			return false
		}
		delete(slow, tag)
		return true
	}
	for {
		sen, err := rd.ReadSentence()
		if err != nil {
			return
		}
		if stalled {
			continue
		}
		// Print sends name/print; treat it the same as the bare name.
		switch strings.TrimSuffix(sen.Word, "/print") {
		case "/drop":
			r.drops.Add(1)
			return
		case "/stall":
			stalled = true
			continue
		case "/stream":
			continue
		case "/slow":
			slowMu.Lock()
			slow[sen.Tag] = true
			r.noteOpen(int32(len(slow)))
			slowMu.Unlock()
			go func(tag string) {
				time.Sleep(slowFor)
				if endSlow(tag) {
					_ = reply("!done", ".tag="+tag)
				}
			}(sen.Tag)
			continue
		case "/cancel":
			if r.trapCancel.Load() {
				err = reply("!trap", ".tag="+sen.Tag, "=message=no such command")
			} else if target, ok := sen.Get("tag"); ok {
				endSlow(target) // a canceled command stops, as on RouterOS
				err = reply("!trap", ".tag="+target, "=category=2", "=message=interrupted")
				if err == nil {
					err = reply("!done", ".tag="+target)
				}
			}
			if err != nil {
				return
			}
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

// dialRouter connects a Client to r with opts and closes it when the test
// ends.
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

// A connection dropped before any command is noticed too, so the first
// command already runs on a new connection. The same holds for a connection
// opened by a reconnect that drops before a command uses it.
func TestReconnect_DropBeforeFirstCommand(t *testing.T) {
	r := startRouter(t)
	c, err := Dial(r.addr(), "admin", "", WithReconnect(true))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	ctx := context.Background()

	r.dropAll()
	waitLost(t, c)

	_, err = c.currentSession(ctx)
	require.NoError(t, err)

	r.dropAll()
	waitLost(t, c)

	_, err = c.Print(ctx, "/ip/address")
	require.NoError(t, err)
	assert.Equal(t, int32(3), r.logins.Load())
}

// After the router drops the connection, the next command logs in again,
// the WithOnReconnect function runs, and later commands use the new connection.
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

// Without WithReconnect a lost connection stays lost, as before the option
// existed.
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

// A command that is running when the connection drops returns the error and
// is never written to the new connection.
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

// While the router is unreachable, calls inside the back-off fail at once
// without dialing, and the wait doubles up to reconnectMaxWait.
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

// Callers that find the connection lost at the same time wait for a single
// dial instead of each starting their own.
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

// A caller waiting for another caller's reconnect stops waiting when its own
// context ends, and the first caller still succeeds.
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

// A reconnect that fails only because the caller gave up says nothing about
// the router, so it must not delay the next attempt.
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

// A closed client never reconnects.
func TestReconnect_NotAfterClose(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithReconnect(true))
	dials := countDials(c)

	require.NoError(t, c.Close())
	_, err := c.Print(context.Background(), "/ip/address")
	require.ErrorIs(t, err, net.ErrClosed)
	assert.Zero(t, dials.Load())
}

// If Close is called while a reconnect is dialing, the new connection is
// closed and never installed.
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

// Listen after a drop reconnects first and streams on the new connection.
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

// The error returned for a failed reconnect wraps the dial error.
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

// TestReconnect_HundredGoroutinesThroughRepeatedDrops runs 100 goroutines
// that send commands and open Listen streams without pause while the router
// drops every connection again and again. Every call must return, nothing
// may race or deadlock, and once the drops stop every goroutine must get
// through on the same, last connection.
func TestReconnect_HundredGoroutinesThroughRepeatedDrops(t *testing.T) {
	const (
		workers = 100
		drops   = 20
	)
	r := startRouter(t)
	var hooks atomic.Int32
	c := dialRouter(t, r, WithReconnect(true), WithOnReconnect(func() { hooks.Add(1) }))
	// The router never goes down here; a dial fails only when it races
	// with a drop. Each clock reading is an hour later than the last, so
	// the back-off after such a failure never delays the next attempt.
	var tick atomic.Int64
	base := time.Now()
	c.now = func() time.Time { return base.Add(time.Duration(tick.Add(1)) * time.Hour) }

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var ok, failed atomic.Int64
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				var err error
				if i%10 == 0 {
					var l *ListenReply
					if l, err = c.Listen(ctx, "/log/listen", nil); err == nil {
						for range l.Chan() {
						}
						err = l.Err()
					}
				} else {
					_, err = c.Print(ctx, "/ip/address")
				}
				cancel()
				if err != nil {
					// A timeout here would mean a call that never got an
					// answer or an error: a lost reply or a deadlock.
					assert.NotErrorIs(t, err, context.DeadlineExceeded)
					failed.Add(1)
				} else {
					ok.Add(1)
				}
			}
		}()
	}

	for range drops {
		time.Sleep(10 * time.Millisecond)
		r.dropAll()
	}
	time.Sleep(50 * time.Millisecond) // let the workers settle on the last connection
	close(stop)

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("goroutines did not finish: a call is stuck")
	}

	t.Logf("%d calls ok, %d failed during drops, %d logins, %d reconnect hooks",
		ok.Load(), failed.Load(), r.logins.Load(), hooks.Load())
	assert.Positive(t, ok.Load())
	// One login per connection: the first dial plus at most one per drop.
	// More would mean callers raced each other into separate dials.
	assert.LessOrEqual(t, int(r.logins.Load()), 1+drops)

	// After the drops, all 100 goroutines share one healthy connection.
	before := r.logins.Load()
	var after sync.WaitGroup
	for range workers {
		after.Add(1)
		go func() {
			defer after.Done()
			_, err := c.Print(context.Background(), "/ip/address")
			assert.NoError(t, err)
		}()
	}
	after.Wait()
	assert.LessOrEqual(t, r.logins.Load()-before, int32(1), "at most one reconnect for 100 callers")
}
