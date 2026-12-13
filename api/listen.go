package api

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api/proto"
)

// ErrListenActive is returned by Print, Add, Set, Remove, Run, Auth and
// Listen while a Listen is still running on the same Client. The API
// Protocol connection carries one stream at a time in this client; use a
// second Client for other commands, or cancel the Listen first.
var ErrListenActive = errors.New("routeros: a Listen is active on this client")

// trapCategoryInterrupted is the !trap category RouterOS uses when a
// command is stopped by /cancel.
const trapCategoryInterrupted = 2

// listenBuffer is the number of !re sentences buffered before the reader
// waits for the caller to receive from Chan.
const listenBuffer = 16

// ListenReply is a running streaming command started by Client.Listen.
//
// Receive from Chan until it is closed, then check Err. Stop the command
// early with Cancel or by canceling the context passed to Listen.
type ListenReply struct {
	c         *Client
	tag       string
	cancelTag string

	ch       chan *proto.Sentence
	finished chan struct{}
	canceled chan struct{} // closed when Cancel sends /cancel; unblocks a pending send on ch

	mu         sync.Mutex
	cancelSent bool // a /cancel for this command was written
	ended      bool // the reader has stopped; Cancel is a no-op

	done *proto.Sentence
	err  error
}

// Listen sends a command that keeps streaming replies, such as
// "/interface/listen", "/log/listen" or "/interface/monitor-traffic" with
// "interface=ether1", and returns as soon as the command is written. Changes
// made before the router has started the command are not reported.
//
// Each !re reply is delivered on ListenReply.Chan. The channel is closed when
// the router ends the command (!done), when it is canceled, or when the
// connection fails; ListenReply.Err then reports the outcome. Canceling ctx
// sends /cancel for the command, the same as ListenReply.Cancel.
//
// While the Listen runs, other commands on this Client return
// ErrListenActive. Keep receiving from Chan until it is closed: while the
// buffer is full the reader stops reading from the connection. After a
// cancel, sentences nobody receives are dropped.
//
// Example:
//
//	l, err := client.Listen(ctx, "/log/listen", nil)
//	if err != nil {
//	    return err
//	}
//	for sen := range l.Chan() {
//	    fmt.Println(sen.Map["message"])
//	}
//	if err := l.Err(); err != nil {
//	    return err
//	}
func (c *Client) Listen(ctx context.Context, command string, params map[string]string, opts ...RequestOption) (*ListenReply, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("routeros: listen: %w", err)
	}

	c.mu.Lock()
	if c.listening {
		c.mu.Unlock()
		return nil, ErrListenActive
	}
	c.listening = true
	c.tagSeq++
	tag := strconv.FormatUint(c.tagSeq, 10)
	c.tagSeq++
	cancelTag := strconv.FormatUint(c.tagSeq, 10)
	c.mu.Unlock()

	if err := c.sendTagged(command, params, collectRequestOptions(opts...), tag); err != nil {
		c.setListening(false)
		return nil, fmt.Errorf("routeros: listen send: %w", err)
	}

	l := &ListenReply{
		c:         c,
		tag:       tag,
		cancelTag: cancelTag,
		ch:        make(chan *proto.Sentence, listenBuffer),
		finished:  make(chan struct{}),
		canceled:  make(chan struct{}),
	}
	go l.read()

	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = l.Cancel(context.Background())
			case <-l.finished:
			}
		}()
	}

	return l, nil
}

// Chan returns the channel of !re sentences. It is closed when the command
// ends for any reason.
func (l *ListenReply) Chan() <-chan *proto.Sentence {
	return l.ch
}

// Cancel asks the router to stop the command by sending /cancel with the
// command's tag. It returns once the request is written; Chan is closed when
// the router confirms. Calling Cancel more than once, or after the command
// has ended, does nothing.
//
// If the /cancel cannot be written, the connection is closed so the reader
// does not wait for a reply that will never come.
func (l *ListenReply) Cancel(ctx context.Context) error {
	l.mu.Lock()
	if l.ended || l.cancelSent {
		l.mu.Unlock()
		return nil
	}
	l.cancelSent = true
	close(l.canceled)
	l.mu.Unlock()

	stop := watchContext(ctx, l.c.conn)
	err := l.c.sendTagged("/cancel", map[string]string{"tag": l.tag}, &requestOptions{}, l.cancelTag)
	if cerr := stop(); cerr != nil {
		err = cerr
	}
	if err != nil {
		_ = l.c.conn.Close()
		return fmt.Errorf("routeros: listen cancel: %w", err)
	}
	return nil
}

// Done returns the final !done sentence, or nil if the command did not end
// with one. It blocks until Chan is closed.
func (l *ListenReply) Done() *proto.Sentence {
	<-l.finished
	return l.done
}

// Err returns why the command ended: nil when the router finished it or it
// was canceled, a *DeviceError for a !trap, a *FatalError for a !fatal, or the
// connection error. It blocks until Chan is closed.
func (l *ListenReply) Err() error {
	<-l.finished
	return l.err
}

// read is the reader goroutine. It owns the connection's reader until the
// command and, if one was sent, its /cancel have both answered !done, so the
// next command starts on a clean stream.
func (l *ListenReply) read() {
	defer func() {
		close(l.ch)
		l.c.setListening(false)
		close(l.finished)
	}()

	var trapErr *DeviceError
	commandDone, cancelDone := false, false

	for {
		sen, err := l.c.reader.ReadSentence()
		if err != nil {
			l.mu.Lock()
			l.ended = true
			l.mu.Unlock()
			if !commandDone {
				l.err = fmt.Errorf("routeros: listen read: %w", err)
			}
			return
		}

		if sen.Tag == l.cancelTag {
			// Reply to our /cancel. Its !trap (if any) is not the command's error.
			if sen.Word == replyDone {
				cancelDone = true
			}
		} else {
			switch sen.Word {
			case replyRe:
				// After a cancel, a caller that stopped receiving must not
				// keep the reader from draining the stream.
				select {
				case l.ch <- sen:
				case <-l.canceled:
				}
			case replyTrap:
				trapErr = parseTrapError(sen)
			case replyFatal:
				l.mu.Lock()
				l.ended = true
				l.mu.Unlock()
				l.err = parseFatalError(sen)
				return
			case replyDone:
				commandDone = true
				l.done = sen
				interrupted := l.wasCanceled() && trapErr != nil && trapErr.Category == trapCategoryInterrupted
				if trapErr != nil && !interrupted {
					l.err = trapErr
				}
			case replyEmpty:
				// RouterOS 7.18+: no data. Keep reading until !done.
			}
		}

		if commandDone {
			l.mu.Lock()
			if !l.cancelSent {
				// No /cancel in flight: nothing more to read for this command.
				l.ended = true
				l.mu.Unlock()
				return
			}
			l.mu.Unlock()
			if cancelDone {
				return
			}
		}
	}
}

func (l *ListenReply) wasCanceled() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cancelSent
}

func (c *Client) isListening() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listening
}

func (c *Client) setListening(v bool) {
	c.mu.Lock()
	c.listening = v
	c.mu.Unlock()
}
