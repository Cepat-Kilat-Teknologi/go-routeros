package api

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// collect drains a ListenReply's channel, failing the test if it stays open too long.
func collect(t *testing.T, l *ListenReply) []string {
	t.Helper()
	var ids []string
	timeout := time.After(3 * time.Second)
	for {
		select {
		case sen, ok := <-l.Chan():
			if !ok {
				return ids
			}
			ids = append(ids, sen.Map[".id"])
		case <-timeout:
			t.Fatal("listen channel was not closed")
			return nil
		}
	}
}

// loggedInClient returns a Client that has logged in to a mock router. Both
// are closed when the test ends.
func loggedInClient(t *testing.T) (*mockServer, *Client) {
	t.Helper()
	srv, clientConn := newMockServer(t)
	client := newClientFromConn(clientConn)
	done := make(chan struct{})
	go func() {
		srv.handleLogin()
		close(done)
	}()
	require.NoError(t, client.s.login("admin", ""))
	<-done
	t.Cleanup(func() {
		client.Close()
		srv.close()
	})
	return srv, client
}

func TestListen_StreamsUntilDone(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		cmd, _ := srv.readSentence()
		assert.Equal(t, "/interface/listen", cmd.Word)
		assert.NotEmpty(t, cmd.Tag)
		tag := ".tag=" + cmd.Tag
		_ = srv.writeSentence("!re", "=.id=*1", tag)
		_ = srv.writeSentence("!re", "=.id=*2", tag)
		_ = srv.writeSentence("!done", tag)

		// The client must be usable again for a normal command.
		_, _ = srv.readSentence()
		_ = srv.writeSentence("!re", "=.id=*9")
		_ = srv.writeSentence("!done")
	}()

	l, err := client.Listen(context.Background(), "/interface/listen", nil)
	require.NoError(t, err)

	assert.Equal(t, []string{"*1", "*2"}, collect(t, l))
	require.NoError(t, l.Err())
	assert.NotNil(t, l.Done())

	reply, err := client.Print(context.Background(), "/ip/address")
	require.NoError(t, err)
	assert.Len(t, reply.Re, 1)
}

func TestListen_SendsParamsAndProplist(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		cmd, _ := srv.readSentence()
		assert.Equal(t, "/interface/monitor-traffic", cmd.Word)
		assert.Equal(t, "ether1", cmd.Map["interface"])
		assert.Equal(t, "rx-bits-per-second", cmd.Map[".proplist"])
		_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
	}()

	l, err := client.Listen(context.Background(), "/interface/monitor-traffic",
		map[string]string{"interface": "ether1"}, WithProplist("rx-bits-per-second"))
	require.NoError(t, err)
	collect(t, l)
	require.NoError(t, l.Err())
}

func TestListen_Cancel(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		cmd, _ := srv.readSentence()
		tag := ".tag=" + cmd.Tag
		_ = srv.writeSentence("!re", "=.id=*1", tag)

		cancel, _ := srv.readSentence()
		assert.Equal(t, "/cancel", cancel.Word)
		assert.Equal(t, cmd.Tag, cancel.Map["tag"])
		assert.NotEmpty(t, cancel.Tag)
		assert.NotEqual(t, cmd.Tag, cancel.Tag)

		_ = srv.writeSentence("!trap", "=category=2", "=message=interrupted", tag)
		_ = srv.writeSentence("!done", tag)
		_ = srv.writeSentence("!done", ".tag="+cancel.Tag)

		_, _ = srv.readSentence()
		_ = srv.writeSentence("!done")
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)

	sen := <-l.Chan()
	assert.Equal(t, "*1", sen.Map[".id"])
	require.NoError(t, l.Cancel(context.Background()))
	require.NoError(t, l.Cancel(context.Background()), "second Cancel is a no-op")

	collect(t, l)
	require.NoError(t, l.Err(), "an interrupted trap after Cancel is not an error")

	// Both !done sentences were consumed, so the stream is clean.
	_, err = client.Run(context.Background(), "/system/identity/print", nil)
	require.NoError(t, err)
}

func TestListen_CancelReplyArrivesFirst(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		cmd, _ := srv.readSentence()
		cancel, _ := srv.readSentence()
		_ = srv.writeSentence("!done", ".tag="+cancel.Tag)
		_ = srv.writeSentence("!trap", "=category=2", "=message=interrupted", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	require.NoError(t, l.Cancel(context.Background()))
	collect(t, l)
	require.NoError(t, l.Err())
	assert.Zero(t, pendingCount(client), "no command left waiting")
}

func TestListen_ContextCancelSendsCancel(t *testing.T) {
	srv, client := loggedInClient(t)
	gotCancel := make(chan string, 1)

	go func() {
		cmd, _ := srv.readSentence()
		cancel, _ := srv.readSentence()
		gotCancel <- cancel.Word
		_ = srv.writeSentence("!trap", "=category=2", "=message=interrupted", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cancel.Tag)
	}()

	ctx, cancel := context.WithCancel(context.Background())
	l, err := client.Listen(ctx, "/log/listen", nil)
	require.NoError(t, err)
	cancel()

	collect(t, l)
	require.NoError(t, l.Err())
	assert.Equal(t, "/cancel", <-gotCancel)
}

func TestListen_CancelWhenCallerStoppedReceiving(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		cmd, _ := srv.readSentence()
		tag := ".tag=" + cmd.Tag
		// More than the buffer holds, so the reader blocks on the channel.
		for i := 0; i < listenBuffer+4; i++ {
			_ = srv.writeSentence("!re", "=.id=*1", tag)
		}
		cancel, _ := srv.readSentence()
		_ = srv.writeSentence("!trap", "=category=2", "=message=interrupted", tag)
		_ = srv.writeSentence("!done", tag)
		_ = srv.writeSentence("!done", ".tag="+cancel.Tag)
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond) // let the buffer fill

	require.NoError(t, l.Cancel(context.Background()))
	select {
	case <-l.finished:
	case <-time.After(3 * time.Second):
		t.Fatal("reader stayed blocked after Cancel")
	}
	require.NoError(t, l.Err())
}

func TestListen_TrapIsError(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		cmd, _ := srv.readSentence()
		tag := ".tag=" + cmd.Tag
		_ = srv.writeSentence("!trap", "=category=0", "=message=no such command", tag)
		_ = srv.writeSentence("!done", tag)
	}()

	l, err := client.Listen(context.Background(), "/bogus/listen", nil)
	require.NoError(t, err)
	collect(t, l)

	var devErr *DeviceError
	require.ErrorAs(t, l.Err(), &devErr)
	assert.Equal(t, "no such command", devErr.Message)
}

func TestListen_FatalIsError(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		_, _ = srv.readSentence()
		_ = srv.writeSentence("!fatal", "=message=session terminated")
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	collect(t, l)

	var fatal *FatalError
	require.ErrorAs(t, l.Err(), &fatal)
	assert.Nil(t, l.Done())
}

func TestListen_ConnectionClosed(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		_, _ = srv.readSentence()
		srv.close()
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	collect(t, l)
	require.Error(t, l.Err())
	assert.Contains(t, l.Err().Error(), "listen read")
}

func TestListen_RunsWithOtherCommands(t *testing.T) {
	srv, client := loggedInClient(t)
	release := make(chan struct{})

	go func() {
		listen, _ := srv.readSentence()
		prn, _ := srv.readSentence()
		_ = srv.writeSentence("!re", "=.id=*7", "=name=ether1", ".tag="+listen.Tag)
		_ = srv.writeSentence("!re", "=address=10.0.0.1/24", ".tag="+prn.Tag)
		_ = srv.writeSentence("!done", ".tag="+prn.Tag)
		<-release
		_ = srv.writeSentence("!done", ".tag="+listen.Tag)
	}()

	l, err := client.Listen(context.Background(), "/interface/listen", nil)
	require.NoError(t, err)

	reply, err := client.Print(context.Background(), "/ip/address")
	require.NoError(t, err, "a command runs while a Listen is active")
	require.Len(t, reply.Re, 1)
	assert.Equal(t, "10.0.0.1/24", reply.Re[0].Map["address"])

	close(release)
	sens := collect(t, l)
	assert.Equal(t, []string{"*7"}, sens)
	require.NoError(t, l.Err())
}

func TestListen_AlreadyCanceledContext(t *testing.T) {
	_, client := loggedInClient(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := client.Listen(ctx, "/log/listen", nil)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, pendingCount(client), "no command left waiting")
}

func TestListen_SendError(t *testing.T) {
	srv, client := loggedInClient(t)
	defer srv.close()
	// Make the write fail while the connection is still open for reading.
	// Closing the server instead would let readLoop see EOF first, and Listen
	// would then fail in register, not in send.
	require.NoError(t, client.s.conn.SetWriteDeadline(time.Unix(1, 0)))

	_, err := client.Listen(context.Background(), "/log/listen", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "routeros: listen send")
	assert.Zero(t, pendingCount(client), "no command left waiting")
}

func TestListen_EmptyThenDone_ContextOutlivesCommand(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		cmd, _ := srv.readSentence()
		_ = srv.writeSentence("!empty", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
	}()

	// A cancelable context that is still live when the command ends.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	l, err := client.Listen(ctx, "/ip/dhcp-server/lease/listen", nil)
	require.NoError(t, err)
	assert.Empty(t, collect(t, l))
	require.NoError(t, l.Err())
	assert.Zero(t, pendingCount(client), "no command left waiting")
}

func TestListen_CancelWriteInterrupted(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		_, _ = srv.readSentence()
		// Stop reading, so writing /cancel blocks on net.Pipe.
	}()

	client.s.cancelWrite, client.s.writeGrace = 50*time.Millisecond, 50*time.Millisecond
	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)

	err = l.Cancel(context.Background())
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "listen cancel")

	// The connection was closed, so the reader ends with a read error.
	collect(t, l)
	require.Error(t, l.Err())
}

// overflowReplies is more than a stream with a queue of limit can hold: the
// channel, the sentence being delivered and the queue.
func overflowReplies(limit int) int { return listenBuffer + 1 + limit + 5 }

// writeReplies sends n !re sentences numbered from 1.
func writeReplies(srv *mockServer, tag string, n int) {
	for i := 1; i <= n; i++ {
		_ = srv.writeSentence("!re", "=.id="+strconv.Itoa(i), ".tag="+tag)
	}
}

func TestListen_OverflowCancelsStream(t *testing.T) {
	srv, client := loggedInClient(t)
	client.listenLimit = 4
	total := overflowReplies(4)
	canceled := make(chan struct{})

	go func() {
		cmd, _ := srv.readSentence()
		writeReplies(srv, cmd.Tag, total)
		cancel, _ := srv.readSentence()
		assert.Equal(t, "/cancel", cancel.Word)
		assert.Equal(t, cmd.Tag, cancel.Map["tag"])
		close(canceled)

		prn, _ := srv.readSentence()
		_ = srv.writeSentence("!done", ".tag="+prn.Tag)
		_ = srv.writeSentence("!trap", "=category=2", "=message=interrupted", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cancel.Tag)
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("/cancel was not sent")
	}

	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_, err = client.Run(ctx, "/system/identity/print", nil)
	require.NoError(t, err, "a stalled stream does not hold up other commands")

	ids := collect(t, l)
	require.GreaterOrEqual(t, len(ids), 4, "queued replies are delivered")
	require.Less(t, len(ids), total)
	for i, id := range ids {
		require.Equal(t, strconv.Itoa(i+1), id, "no gap before the overflow")
	}
	assert.ErrorIs(t, l.Err(), ErrListenOverflow)
}

// TestListen_OverflowKeepsLaterError checks that an error after the overflow
// does not hide it.
func TestListen_OverflowKeepsLaterError(t *testing.T) {
	srv, client := loggedInClient(t)
	client.listenLimit = 1

	go func() {
		cmd, _ := srv.readSentence()
		writeReplies(srv, cmd.Tag, overflowReplies(1))
		_, _ = srv.readSentence()
		_ = srv.writeSentence("!trap", "=category=4", "=message=failure", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return pendingListens(client) == 0 }, 2*time.Second, time.Millisecond)
	collect(t, l)

	var devErr *DeviceError
	assert.ErrorIs(t, l.Err(), ErrListenOverflow)
	assert.ErrorAs(t, l.Err(), &devErr)
}

func TestListen_OverflowCancelWriteFails(t *testing.T) {
	srv, client := loggedInClient(t)
	client.listenLimit = 1
	client.s.cancelWrite, client.s.writeGrace = 50*time.Millisecond, 50*time.Millisecond

	go func() {
		cmd, _ := srv.readSentence()
		// Stop reading after this, so writing /cancel blocks on net.Pipe.
		writeReplies(srv, cmd.Tag, overflowReplies(1))
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	require.Eventually(t, client.s.lost, 2*time.Second, time.Millisecond)
	collect(t, l)

	assert.ErrorIs(t, l.Err(), ErrListenOverflow)
	assert.ErrorIs(t, l.Err(), context.DeadlineExceeded)
}

// TestListen_OverflowWaitsForStalledWriter checks that waiting for another
// command's write, however long, does not cost the connection.
func TestListen_OverflowWaitsForStalledWriter(t *testing.T) {
	srv, client := loggedInClient(t)
	client.listenLimit = 1
	client.s.cancelWrite, client.s.writeGrace = 50*time.Millisecond, 50*time.Millisecond
	client.s.cancelTimeout = 50 * time.Millisecond
	stalled, resume := make(chan struct{}), make(chan struct{})

	go func() {
		cmd, _ := srv.readSentence()
		<-stalled // not reading, so the next command's write blocks
		writeReplies(srv, cmd.Tag, overflowReplies(1))
		<-resume
		for range 3 { // the stalled command, /cancel and the last command
			sen, _ := srv.readSentence()
			_ = srv.writeSentence("!done", ".tag="+sen.Tag)
			if sen.Word == "/cancel" {
				_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
			}
		}
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)

	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	other := make(chan error, 1)
	go func() {
		_, err := client.Run(ctx, "/system/identity/print", nil)
		other <- err
	}()
	require.Eventually(t, func() bool { return len(client.s.wsem) == 1 }, 2*time.Second, time.Millisecond)
	close(stalled)
	require.Never(t, client.s.lost, 300*time.Millisecond, 5*time.Millisecond)
	close(resume)

	require.NoError(t, <-other)
	collect(t, l)
	assert.ErrorIs(t, l.Err(), ErrListenOverflow)
	_, err = client.Run(ctx, "/system/resource/print", nil)
	require.NoError(t, err)
}

func TestListen_NoOverflowAfterCancel(t *testing.T) {
	srv, client := loggedInClient(t)
	client.listenLimit = 1

	go func() {
		cmd, _ := srv.readSentence()
		cancel, _ := srv.readSentence()
		writeReplies(srv, cmd.Tag, overflowReplies(1))
		_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cancel.Tag)
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	require.NoError(t, l.Cancel(context.Background()))
	collect(t, l)
	require.NoError(t, l.Err())
}

func TestListen_NoLimit(t *testing.T) {
	for _, n := range []int{0, -1} {
		srv, client := loggedInClient(t)
		cfg := &clientConfig{listenLimit: defaultListenLimit}
		WithListenBuffer(n)(cfg)
		client.listenLimit = cfg.listenLimit

		go func() {
			cmd, _ := srv.readSentence()
			writeReplies(srv, cmd.Tag, 100)
			_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
		}()

		l, err := client.Listen(context.Background(), "/log/listen", nil)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return pendingListens(client) == 0 }, 2*time.Second, time.Millisecond)
		assert.Len(t, collect(t, l), 100)
		require.NoError(t, l.Err())
	}
}

// pendingListens counts the Listen commands still waiting for !done.
func pendingListens(c *Client) int {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	n := 0
	for _, req := range c.s.pending {
		if req.listen != nil {
			n++
		}
	}
	return n
}

// TestListen_OverflowOnLostSession covers a connection that closes before the
// overflow /cancel is written.
func TestListen_OverflowOnLostSession(t *testing.T) {
	_, client := loggedInClient(t)
	require.NoError(t, client.Close())
	require.Eventually(t, client.s.lost, 2*time.Second, time.Millisecond)

	client.s.sendCancelWhenFree("1")
	assert.Equal(t, 0, pendingCount(client))
}
