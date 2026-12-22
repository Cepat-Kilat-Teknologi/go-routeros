package api

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// answerAll replies !done to every command until the connection ends.
func (m *mockServer) answerAll() {
	for {
		if _, err := m.readSentence(); err != nil {
			return
		}
		if err := m.writeSentence("!done"); err != nil {
			return
		}
	}
}

func TestClient_ReadErrorClosesConn(t *testing.T) {
	srv, client := loggedInClient(t)
	peer := make(chan error, 1)
	go func() {
		_, _ = srv.readSentence()
		_, _ = srv.conn.Write([]byte{0xF8}) // not a length byte
		_ = srv.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err := srv.conn.Read(make([]byte, 1))
		peer <- err
	}()

	_, err := client.Run(context.Background(), "/x", nil)
	require.Error(t, err)
	assert.NotErrorIs(t, <-peer, os.ErrDeadlineExceeded, "client left the connection open")
}

// TestListen_CancelAfterEndUndrained checks that Cancel releases a stream the
// router has ended but the caller stopped receiving.
func TestListen_CancelAfterEndUndrained(t *testing.T) {
	srv, client := loggedInClient(t)
	go func() {
		_, _ = srv.readSentence()
		for range listenBuffer + 4 {
			_ = srv.writeSentence("!re", "=.id=*1")
		}
		_ = srv.writeSentence("!done")
	}()

	l, err := client.Listen(context.Background(), "/x/listen", nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return pendingCount(client) == 0 }, 2*time.Second, time.Millisecond)

	require.NoError(t, l.Cancel(context.Background()))
	require.NoError(t, l.Cancel(context.Background()))
	ended := make(chan error, 1)
	go func() { ended <- l.Err() }()
	select {
	case err := <-ended:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Err still blocked after Cancel")
	}
}

func TestListen_CancelWithCanceledContext(t *testing.T) {
	srv, client := loggedInClient(t)
	go srv.answerAll()

	l, err := client.Listen(context.Background(), "/x/listen", nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	require.NoError(t, l.Cancel(ctx))
	collect(t, l)
	_, err = client.Run(context.Background(), "/y", nil)
	require.NoError(t, err, "connection must survive")
}

func TestSession_SendCanceledContextWritesNothing(t *testing.T) {
	_, client := loggedInClient(t) // the router reads nothing from here on
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, client.s.conn.SetWriteDeadline(time.Now().Add(100*time.Millisecond)))

	// Both the write lock and ctx.Done are ready, so repeat to cover the
	// case where the lock wins.
	for range 50 {
		err := client.s.send(ctx, "9", "/x", nil, &requestOptions{})
		require.ErrorIs(t, err, context.Canceled)
		require.False(t, client.s.lost())
	}
}

// deadlineSpy closes set once a write deadline has been armed.
type deadlineSpy struct {
	net.Conn
	set  chan struct{}
	once sync.Once
}

func (c *deadlineSpy) SetWriteDeadline(t time.Time) error {
	err := c.Conn.SetWriteDeadline(t)
	if !t.IsZero() {
		c.once.Do(func() { close(c.set) })
	}
	return err
}

// TestClient_DeadlineDuringWrite lets a caller's deadline pass while the
// router is slow to read: the write finishes and the connection survives.
func TestClient_DeadlineDuringWrite(t *testing.T) {
	srv, client := loggedInClient(t)
	spy := &deadlineSpy{Conn: client.s.conn, set: make(chan struct{})}
	client.s.conn = spy
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	returned := make(chan struct{})
	go func() {
		<-spy.set
		// Take the stalled command, but answer nothing until Run is back:
		// a reply that is already there would win over the deadline.
		_, _ = srv.readSentence()
		<-returned
		srv.answerAll()
	}()

	_, err := client.Run(ctx, "/slow", nil)
	close(returned)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = client.Run(context.Background(), "/y", nil)
	require.NoError(t, err)
}

func TestSession_LoginRequiresDone(t *testing.T) {
	tests := map[string][][]string{
		"modern": {{"HTTP/1.1 400"}},
		"legacy": {{"!done", "=ret=abcdef01"}, {"!re"}},
	}
	for name, replies := range tests {
		t.Run(name, func(t *testing.T) {
			srv, conn := newMockServer(t)
			defer srv.close()
			go func() {
				for _, words := range replies {
					_, _ = srv.readSentence()
					_ = srv.writeSentence(words...)
				}
			}()
			err := newSession(conn).login("admin", "secret")
			require.ErrorContains(t, err, "unexpected reply")
		})
	}
}

func TestResolveAddress_IPv6(t *testing.T) {
	for in, want := range map[string]string{
		"::1":          "[::1]:8728",
		"[::1]":        "[::1]:8728",
		"[::1]:9000":   "[::1]:9000",
		"2001:db8::1":  "[2001:db8::1]:8728",
		"router:9000":  "router:9000",
		"192.168.88.1": "192.168.88.1:8728",
		"fe80::1%en0":  "[fe80::1%en0]:8728",
	} {
		assert.Equal(t, want, resolveAddress(in, false), in)
	}
	assert.Equal(t, "[::1]:8729", resolveAddress("::1", true))
}

func TestClient_EmptyWordRejected(t *testing.T) {
	_, client := loggedInClient(t) // the router reads nothing from here on
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	bad := WithQuery("", "/system/reboot")

	_, err := client.Run(ctx, "", nil)
	assert.ErrorContains(t, err, "empty command word")
	_, err = client.Print(ctx, "/x", bad)
	assert.ErrorContains(t, err, "empty query word")
	_, err = client.Listen(ctx, "", nil)
	assert.ErrorContains(t, err, "empty command word")
	_, err = client.Listen(ctx, "/x", nil, bad)
	assert.ErrorContains(t, err, "empty query word")
}

// lateDone is a context that ends just as the reply arrives: its Done channel
// is first handed to the caller only after the command has been answered.
type lateDone struct {
	context.Context
	client   *Client
	answered <-chan struct{}
	calls    int
}

func (c *lateDone) Done() <-chan struct{} {
	c.calls++
	if c.calls == 1 { // the command is registered but not yet written
		c.client.s.mu.Lock()
		for _, req := range c.client.s.pending {
			c.answered = req.done
		}
		c.client.s.mu.Unlock()
	}
	if c.calls < 3 { // the two looks send takes before writing
		return nil
	}
	<-c.answered
	closed := make(chan struct{})
	close(closed)
	return closed
}

func TestClient_ReplyWinsOverContext(t *testing.T) {
	srv, client := loggedInClient(t)
	go srv.answerAll()

	for range 30 {
		reply, err := client.Run(&lateDone{Context: context.Background(), client: client}, "/x", nil)
		require.NoError(t, err)
		require.NotNil(t, reply)
	}
}

func TestClient_ConnectionErrorWrapped(t *testing.T) {
	srv, client := loggedInClient(t)
	go func() {
		_, _ = srv.readSentence()
		srv.close()
	}()

	_, err := client.Run(context.Background(), "/x", nil)
	require.ErrorContains(t, err, "routeros: connection closed: ")
	assert.NotNil(t, errors.Unwrap(err))
}

// Over TLS, closing the connection first writes close_notify, which would
// block on the same stalled socket and outlast the write bound.
func TestClient_StalledTLSWriteIsBounded(t *testing.T) {
	serverPipe, clientPipe := net.Pipe()
	// A session ticket would block the unbuffered pipe after the handshake.
	server := tls.Server(serverPipe, &tls.Config{
		Certificates:           []tls.Certificate{generateSelfSignedCert(t)},
		SessionTicketsDisabled: true,
	})
	defer func() { _ = serverPipe.Close() }()
	srv := &mockServer{conn: server, reader: proto.NewReader(server), writer: proto.NewWriter(server)}
	go srv.handleLogin() // the router reads nothing after this

	s := newSession(tls.Client(clientPipe, &tls.Config{InsecureSkipVerify: true}))
	require.NoError(t, s.login("admin", "secret"))
	s.writeGrace = 10 * time.Millisecond
	client := &Client{s: s, now: time.Now}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := client.Run(ctx, "/x", nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	// crypto/tls gives close_notify 5s.
	assert.Less(t, time.Since(start), 3*time.Second)
	require.NoError(t, client.Close())
}

// TestListen_NothingDeliveredAfterCancel checks that a cancel cannot leave a
// gap: once it is seen, no queued reply reaches Chan, even with room there.
func TestListen_NothingDeliveredAfterCancel(t *testing.T) {
	l := &ListenReply{
		ch:       make(chan *proto.Sentence, listenBuffer),
		finished: make(chan struct{}),
		canceled: make(chan struct{}),
		queue:    make([]*proto.Sentence, listenBuffer),
		ended:    true,
	}
	close(l.canceled)

	l.forward()
	assert.Empty(t, l.ch)
}
