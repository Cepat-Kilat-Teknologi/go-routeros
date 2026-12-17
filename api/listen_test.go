package api

import (
	"context"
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

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	err = l.Cancel(ctx)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "listen cancel")

	// The connection was closed, so the reader ends with a read error.
	collect(t, l)
	require.Error(t, l.Err())
}
