package api

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionOf returns the client's current connection.
func sessionOf(c *Client) *session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.s
}

// Many more goroutines than slots: the router never sees more than the limit
// waiting at once, and every call still gets its answer.
func TestMaxInFlight_LimitsCommandsOnTheConnection(t *testing.T) {
	const limit, callers = 50, 500
	r := startRouter(t)
	c := dialRouter(t, r, WithMaxInFlight(limit))

	var wg sync.WaitGroup
	var failed atomic.Int32
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Print(context.Background(), "/slow"); err != nil {
				failed.Add(1)
			}
		}()
	}
	wg.Wait()

	assert.Zero(t, failed.Load())
	assert.LessOrEqual(t, r.maxOpen.Load(), int32(limit))
	assert.Positive(t, r.maxOpen.Load())
	assert.Empty(t, c.inflight, "every slot is given back")
}

// Zero, the default, sets no limit at all.
func TestMaxInFlight_ZeroMeansNoLimit(t *testing.T) {
	r := startRouter(t)
	for _, n := range []int{0, -1} {
		c := dialRouter(t, r, WithMaxInFlight(n))
		assert.Nil(t, c.inflight)
		_, err := c.Print(context.Background(), "/ip/address")
		require.NoError(t, err)
	}
}

// A caller whose context ends while it waits for a slot returns the context
// error and sends nothing. The slot held by a canceled command is given back,
// so the next caller gets through.
func TestMaxInFlight_WaitEndsWithContext(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithMaxInFlight(1))

	// /stream is never answered, so this command holds the only slot until
	// its context is canceled.
	holdCtx, release := context.WithCancel(context.Background())
	held := make(chan error, 1)
	go func() {
		_, err := c.Print(holdCtx, "/stream")
		held <- err
	}()
	require.Eventually(t, func() bool { return len(c.inflight) == 1 }, 2*time.Second, time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.Print(ctx, "/ip/address")
	require.ErrorIs(t, err, context.DeadlineExceeded)

	release()
	require.ErrorIs(t, <-held, context.Canceled)
	_, err = c.Print(context.Background(), "/ip/address")
	require.NoError(t, err)
	assert.Empty(t, c.inflight)
}

// A caller that stops waiting does not free its slot: the router may still
// be working on the command. The slot is freed when the router finishes it
// or, for a router that stopped answering, when the connection closes.
func TestMaxInFlight_SlotHeldUntilRouterFinishes(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithMaxInFlight(1))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := c.Print(ctx, "/stall")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Len(t, c.inflight, 1, "the router never finished /stall")

	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	_, err = c.Print(ctx2, "/ip/address")
	require.ErrorIs(t, err, context.DeadlineExceeded, "no slot while the router holds the first command")

	require.NoError(t, c.Close())
	require.Eventually(t, func() bool { return len(c.inflight) == 0 }, 2*time.Second, time.Millisecond)
}

// Slots are given back when a call fails, and the limit belongs to the
// Client, so it carries over to the connection made by a reconnect.
func TestMaxInFlight_SurvivesFailureAndReconnect(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithMaxInFlight(2), WithReconnect(true))
	slots := c.inflight

	_, err := c.Print(context.Background(), "/drop")
	require.Error(t, err)
	assert.Empty(t, c.inflight)
	waitLost(t, c)

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Print(context.Background(), "/slow")
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(2), r.logins.Load())
	assert.LessOrEqual(t, r.maxOpen.Load(), int32(2))
	assert.Equal(t, slots, c.inflight, "the same slots after the reconnect")
}

// Listen streams stay open for a long time, so they take no slot: with a
// limit of one, commands still run next to an open stream.
func TestMaxInFlight_ListenTakesNoSlot(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithMaxInFlight(1))

	l, err := c.Listen(context.Background(), "/stream", nil)
	require.NoError(t, err)
	for range 3 {
		_, err = c.Print(context.Background(), "/ip/address")
		require.NoError(t, err)
	}
	assert.Empty(t, c.inflight)
	require.NoError(t, l.Cancel(context.Background()))
	require.NoError(t, l.Err())
}

// A router that stops answering is found out through the first /cancel it
// does not answer: the connection is closed, and later calls fail at once
// with ErrCancelTimeout instead of each waiting for its own timeout.
func TestCancelTimeout_StalledRouterClosesConnection(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithCancelTimeout(100*time.Millisecond))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.Print(ctx, "/stall")
	require.ErrorIs(t, err, context.DeadlineExceeded)

	waitLost(t, c)
	start := time.Now()
	_, err = c.Print(context.Background(), "/ip/address")
	require.ErrorIs(t, err, ErrCancelTimeout)
	assert.Less(t, time.Since(start), time.Second)
}

// A canceled Listen on a router that has stopped answering ends once the
// cancel timeout passes, with an error wrapping ErrCancelTimeout. Without
// the option it would wait for the router forever.
func TestCancelTimeout_CanceledListenEnds(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithCancelTimeout(100*time.Millisecond))

	l, err := c.Listen(context.Background(), "/stream", nil)
	require.NoError(t, err)
	stalled := make(chan error, 1)
	go func() {
		_, err := c.Run(context.Background(), "/stall", nil)
		stalled <- err
	}()
	// Wait until the router has read /stall, then cancel the stream.
	require.Eventually(t, func() bool {
		s := sessionOf(c)
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.pending) == 2
	}, 2*time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, l.Cancel(context.Background()))

	select {
	case <-l.finished:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled Listen did not end on a stalled router")
	}
	require.ErrorIs(t, l.Err(), ErrCancelTimeout)
	require.ErrorIs(t, <-stalled, ErrCancelTimeout, "commands waiting on the stalled connection end too")
}

// With WithReconnect, the call after a stall dials again and works.
func TestCancelTimeout_ReconnectsAfterStall(t *testing.T) {
	r := startRouter(t)
	hook := make(chan struct{}, 1)
	c := dialRouter(t, r, WithCancelTimeout(100*time.Millisecond), WithReconnect(true),
		WithOnReconnect(func() { hook <- struct{}{} }))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.Print(ctx, "/stall")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	waitLost(t, c)

	_, err = c.Print(context.Background(), "/ip/address")
	require.NoError(t, err)
	assert.Equal(t, int32(2), r.logins.Load())
	select {
	case <-hook:
	case <-time.After(2 * time.Second):
		t.Fatal("WithOnReconnect function was not called")
	}
}

// A router that answers the /cancel keeps its connection, whether the answer
// is a plain !done or a !trap for a command that already ended.
func TestCancelTimeout_AnsweredCancelKeepsConnection(t *testing.T) {
	for _, trap := range []bool{false, true} {
		r := startRouter(t)
		r.trapCancel.Store(trap)
		c := dialRouter(t, r, WithCancelTimeout(100*time.Millisecond))
		s := sessionOf(c)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := c.Print(ctx, "/stream")
		cancel()
		require.ErrorIs(t, err, context.DeadlineExceeded)

		time.Sleep(250 * time.Millisecond) // well past the cancel timeout
		assert.False(t, s.lost(), "trap=%v", trap)
		_, err = c.Print(context.Background(), "/ip/address")
		require.NoError(t, err, "trap=%v", trap)
		assert.Same(t, s, sessionOf(c))
	}
}

// Without the option a stalled router leaves the connection open, as before.
func TestCancelTimeout_OffByDefault(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r)
	assert.Zero(t, sessionOf(c).cancelTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := c.Print(ctx, "/stall")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	time.Sleep(100 * time.Millisecond)
	assert.False(t, sessionOf(c).lost())
}

// If the /cancel itself cannot be sent because its context ends first,
// there is no answer to wait for, so the watcher stands down instead of
// closing the connection later.
func TestCancelTimeout_UnsentCancelStartsNoWatch(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithCancelTimeout(50*time.Millisecond))
	s := sessionOf(c)

	l, err := c.Listen(context.Background(), "/stream", nil)
	require.NoError(t, err)

	// Hold the write lock so the /cancel cannot be written.
	s.wsem <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err = s.sendCancel(ctx, l.tag)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	<-s.wsem

	time.Sleep(150 * time.Millisecond) // past the cancel timeout
	assert.False(t, s.lost())
	s.mu.Lock()
	assert.Len(t, s.pending, 1, "only the stream is left; the unsent /cancel is forgotten")
	s.mu.Unlock()
}

// A /cancel for a connection that is already gone fails without sending
// anything.
func TestCancelTimeout_CancelOnLostConnection(t *testing.T) {
	r := startRouter(t)
	c := dialRouter(t, r, WithCancelTimeout(50*time.Millisecond))
	s := sessionOf(c)
	require.NoError(t, c.Close())
	assert.ErrorIs(t, s.sendCancel(context.Background(), "1"), net.ErrClosed)
}

// 2000 goroutines on one client with every option on, while the router
// drops connections and stalls on them in turn. Every call returns, the
// router never sees more commands at once than the limit, no call waits
// much past its own timeout, and the client ends up healthy.
//
// A starved process wakes goroutines late with no library code involved, so
// the bound on each call allows for the lateness measured on plain deadlines
// during the same run.
func TestLimits_TwoThousandGoroutinesThroughDropsAndStalls(t *testing.T) {
	const (
		workers = 2000
		limit   = 100
		rounds  = 6
	)
	r := startRouter(t)
	var hooks atomic.Int32
	c := dialRouter(t, r, WithReconnect(true), WithMaxInFlight(limit),
		WithCancelTimeout(100*time.Millisecond), WithOnReconnect(func() { hooks.Add(1) }))
	// Each clock reading is an hour later than the last, so a back-off
	// after a dial that raced with a drop never delays the next attempt.
	var tick atomic.Int64
	base := time.Now()
	c.now = func() time.Time { return base.Add(time.Duration(tick.Add(1)) * time.Hour) }

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var ok, failed atomic.Int64
	// The longest a call ran past its timeout, the longest a Cancel and drain
	// took, and how late the process itself woke up from a plain deadline.
	var overrun, cancelTook, stall maxDuration
	const callTimeout = 300 * time.Millisecond
	for range limit {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
				start := time.Now()
				<-ctx.Done()
				stall.record(time.Since(start) - callTimeout)
				cancel()
			}
		}()
	}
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
				ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
				start := time.Now()
				var err error
				switch {
				case i%100 == 0:
					var l *ListenReply
					l, err = c.Listen(ctx, "/stream", nil)
					overrun.record(time.Since(start) - callTimeout)
					if err == nil {
						time.Sleep(10 * time.Millisecond)
						canceled := time.Now()
						_ = l.Cancel(context.Background())
						for range l.Chan() {
						}
						cancelTook.record(time.Since(canceled))
						err = l.Err()
					}
				case i%2 == 0:
					_, err = c.Print(ctx, "/slow")
					overrun.record(time.Since(start) - callTimeout)
				default:
					_, err = c.Print(ctx, "/ip/address")
					overrun.record(time.Since(start) - callTimeout)
				}
				cancel()
				if err != nil {
					failed.Add(1)
				} else {
					ok.Add(1)
				}
			}
		}()
	}

	for k := range rounds {
		// Long enough for a stall to be found out (a worker's call timeout
		// plus the cancel timeout) before the next round.
		time.Sleep(500 * time.Millisecond)
		if k%2 == 0 {
			r.dropAll()
			continue
		}
		// Write /stall straight onto the connection: through the client it
		// would queue behind 2000 workers for a slot.
		s := sessionOf(c)
		if tag, err := s.register(&request{done: make(chan struct{})}); err == nil {
			_ = s.send(context.Background(), tag, "/stall", nil, &requestOptions{})
		}
	}
	time.Sleep(300 * time.Millisecond) // let the workers settle on the last connection
	close(stop)

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("goroutines did not finish: a call is stuck")
	}

	t.Logf("%d calls ok, %d failed during drops and stalls, %d logins, %d reconnect hooks, max %d commands at once",
		ok.Load(), failed.Load(), r.logins.Load(), hooks.Load(), r.maxOpen.Load())
	assert.Positive(t, ok.Load())
	// A call may wait for a slot, a reconnect and its reply, but never much
	// longer than its timeout plus the cancel timeout.
	assert.LessOrEqual(t, overrun.load(), time.Second+stall.load(),
		"a call waited far past its timeout")
	// Cancel is bounded at 6s whatever the context says.
	assert.LessOrEqual(t, cancelTook.load(), 7*time.Second+stall.load(),
		"a Cancel took longer than its documented bound")
	assert.LessOrEqual(t, r.maxOpen.Load(), int32(limit))
	// Slots of canceled commands come back once the router answers the
	// /cancel, which may be just after their callers returned.
	require.Eventually(t, func() bool { return len(c.inflight) == 0 }, 2*time.Second, time.Millisecond)

	// Afterwards every goroutine gets through on one healthy connection.
	before := r.logins.Load()
	var after sync.WaitGroup
	var afterErr atomic.Int32
	for range workers {
		after.Add(1)
		go func() {
			defer after.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := c.Print(ctx, "/slow"); err != nil && !errors.Is(err, context.Canceled) {
				afterErr.Add(1)
			}
		}()
	}
	after.Wait()
	assert.Zero(t, afterErr.Load())
	assert.LessOrEqual(t, r.logins.Load()-before, int32(1))
}

// maxDuration keeps the largest duration recorded by concurrent goroutines.
type maxDuration struct{ v atomic.Int64 }

func (m *maxDuration) record(d time.Duration) {
	for {
		old := m.v.Load()
		if int64(d) <= old || m.v.CompareAndSwap(old, int64(d)) {
			return
		}
	}
}

func (m *maxDuration) load() time.Duration { return time.Duration(m.v.Load()) }
