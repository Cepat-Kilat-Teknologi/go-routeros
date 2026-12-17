package api

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClient_ConcurrentCommands runs many commands from different goroutines
// on one connection. The mock reads them all, then answers in reverse order,
// so every reply has to be matched by its .tag.
func TestClient_ConcurrentCommands(t *testing.T) {
	const n = 50
	srv, client := loggedInClient(t)

	go func() {
		sens := make([]*proto.Sentence, 0, n)
		for i := 0; i < n; i++ {
			sen, err := srv.readSentence()
			if err != nil {
				return
			}
			sens = append(sens, sen)
		}
		for i := n - 1; i >= 0; i-- {
			tag := ".tag=" + sens[i].Tag
			_ = srv.writeSentence("!re", "=name="+sens[i].Map["name"], tag)
			_ = srv.writeSentence("!done", tag)
		}
	}()

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("if%d", i)
			reply, err := client.Run(context.Background(), "/interface/print", map[string]string{"name": name})
			if err != nil {
				errs <- err
				return
			}
			if len(reply.Re) != 1 || reply.Re[0].Map["name"] != name {
				errs <- fmt.Errorf("command %s got %+v", name, reply.Re)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	assert.Zero(t, pendingCount(client))
}

// TestClient_TwoListens runs two streams and a command at the same time.
func TestClient_TwoListens(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		a, _ := srv.readSentence()
		b, _ := srv.readSentence()
		_ = srv.writeSentence("!re", "=.id=*b1", ".tag="+b.Tag)
		_ = srv.writeSentence("!re", "=.id=*a1", ".tag="+a.Tag)
		_ = srv.writeSentence("!re", "=.id=*b2", ".tag="+b.Tag)
		_ = srv.writeSentence("!done", ".tag="+a.Tag)
		cmd, _ := srv.readSentence()
		_ = srv.writeSentence("!done", "=ret=ok", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+b.Tag)
	}()

	la, err := client.Listen(context.Background(), "/interface/listen", nil)
	require.NoError(t, err)
	lb, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)

	assert.Equal(t, []string{"*a1"}, collect(t, la))
	require.NoError(t, la.Err())

	reply, err := client.Run(context.Background(), "/system/identity/print", nil)
	require.NoError(t, err)
	ret, _ := reply.Done.Get("ret")
	assert.Equal(t, "ok", ret)

	assert.Equal(t, []string{"*b1", "*b2"}, collect(t, lb))
	require.NoError(t, lb.Err())
}

// TestClient_CancelCommandKeepsConnection cancels a command that is waiting
// for its reply. /cancel is sent for its tag, and the connection keeps
// working.
func TestClient_CancelCommandKeepsConnection(t *testing.T) {
	srv, client := loggedInClient(t)
	gotCancel := make(chan string, 1)

	go func() {
		cmd, _ := srv.readSentence()
		cancel, _ := srv.readSentence()
		gotCancel <- cancel.Word + " " + cancel.Map["tag"] + " " + cmd.Tag
		_ = srv.writeSentence("!trap", "=category=2", "=message=interrupted", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cmd.Tag)
		_ = srv.writeSentence("!done", ".tag="+cancel.Tag)

		next, _ := srv.readSentence()
		_ = srv.writeSentence("!re", "=name=router", ".tag="+next.Tag)
		_ = srv.writeSentence("!done", ".tag="+next.Tag)
	}()

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := client.Run(ctx, "/interface/listen", nil)
	require.ErrorIs(t, err, context.Canceled)

	select {
	case got := <-gotCancel:
		var word, tag, cmdTag string
		_, _ = fmt.Sscan(got, &word, &tag, &cmdTag)
		assert.Equal(t, "/cancel", word)
		assert.Equal(t, cmdTag, tag)
	case <-time.After(3 * time.Second):
		t.Fatal("/cancel was not sent")
	}

	reply, err := client.Run(context.Background(), "/system/identity/print", nil)
	require.NoError(t, err)
	require.Len(t, reply.Re, 1)
	assert.Equal(t, "router", reply.Re[0].Map["name"])
	assert.Zero(t, pendingCount(client), "the canceled command's replies were consumed")
}

// TestClient_FastReply checks that a reply arriving right after the command
// is written is not lost (the tag is registered before sending).
func TestClient_FastReply(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		for i := 0; i < 20; i++ {
			sen, err := srv.readSentence()
			if err != nil {
				return
			}
			_ = srv.writeSentence("!done", ".tag="+sen.Tag)
		}
	}()

	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err := client.Run(ctx, "/system/identity/print", nil)
		cancel()
		require.NoError(t, err)
	}
}

// TestClient_FatalFailsAllWaiting checks that !fatal ends every waiting
// command and Listen, and later calls report it too.
func TestClient_FatalFailsAllWaiting(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		_, _ = srv.readSentence()
		_, _ = srv.readSentence()
		_ = srv.writeSentence("!fatal", "session terminated")
		srv.close()
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	_, err = client.Run(context.Background(), "/interface/listen", nil)

	var fe *FatalError
	require.ErrorAs(t, err, &fe)
	collect(t, l)
	require.ErrorAs(t, l.Err(), &fe)

	_, err = client.Print(context.Background(), "/ip/address")
	require.ErrorAs(t, err, &fe, "later commands report the fatal error")
}

// TestClient_CloseFailsWaiting checks that Close ends a waiting command, and
// that commands after Close fail at once.
func TestClient_CloseFailsWaiting(t *testing.T) {
	srv, client := loggedInClient(t)
	read := make(chan struct{})

	go func() {
		_, _ = srv.readSentence()
		close(read)
	}()

	errc := make(chan error, 1)
	go func() {
		_, err := client.Run(context.Background(), "/interface/listen", nil)
		errc <- err
	}()
	<-read
	require.NoError(t, client.Close())

	select {
	case err := <-errc:
		require.ErrorIs(t, err, net.ErrClosed)
	case <-time.After(3 * time.Second):
		t.Fatal("waiting command did not end after Close")
	}

	_, err := client.Print(context.Background(), "/ip/address")
	require.ErrorIs(t, err, net.ErrClosed)
	assert.Contains(t, err.Error(), "connection closed")

	_, err = client.Listen(context.Background(), "/log/listen", nil)
	require.ErrorIs(t, err, net.ErrClosed)
}

// TestClient_CancelWhileWaitingToWrite cancels a command that is still
// waiting for another goroutine's write to finish: nothing is sent.
func TestClient_CancelWhileWaitingToWrite(t *testing.T) {
	_, client := loggedInClient(t)
	client.s.wsem <- struct{}{} // another write is in progress
	defer func() { <-client.s.wsem }()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := client.Print(ctx, "/ip/address")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "routeros: send")
	assert.Zero(t, pendingCount(client))
}

// TestClient_UnknownTagDropped checks that a sentence for a tag nobody waits
// on is ignored.
func TestClient_UnknownTagDropped(t *testing.T) {
	srv, client := loggedInClient(t)

	go func() {
		sen, _ := srv.readSentence()
		_ = srv.writeSentence("!re", "=stale=1", ".tag=999")
		_ = srv.writeSentence("!done", ".tag="+sen.Tag)
	}()

	reply, err := client.Run(context.Background(), "/system/identity/print", nil)
	require.NoError(t, err)
	assert.Empty(t, reply.Re)
}

// TestListen_CancelAfterConnectionLost checks Cancel when the connection is
// already closed: the write fails and is reported.
func TestListen_CancelAfterConnectionLost(t *testing.T) {
	srv, client := loggedInClient(t)
	read := make(chan struct{})
	go func() {
		_, _ = srv.readSentence()
		close(read)
	}()

	l, err := client.Listen(context.Background(), "/log/listen", nil)
	require.NoError(t, err)
	<-read
	srv.close()

	err = l.Cancel(context.Background())
	if err != nil {
		assert.Contains(t, err.Error(), "listen cancel")
	}
	collect(t, l)
	require.Error(t, l.Err())
}
