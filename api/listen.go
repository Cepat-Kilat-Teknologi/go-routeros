package api

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api/proto"
)

// ErrListenActive was returned while a Listen was running on the same
// Client.
//
// Deprecated: a Client now runs Listen streams and other commands at the
// same time, so this error is no longer returned. It is kept so code that
// refers to it still compiles.
var ErrListenActive = errors.New("routeros: a Listen is active on this client")

// trapCategoryInterrupted is the !trap category RouterOS uses when a
// command is stopped by /cancel.
const trapCategoryInterrupted = 2

// listenBuffer is the capacity of the channel returned by Chan.
const listenBuffer = 16

// ListenReply is a running streaming command started by Client.Listen.
//
// Receive from Chan until it is closed, then check Err. Stop the command
// early with Cancel or by canceling the context passed to Listen.
type ListenReply struct {
	s   *session // the connection the command runs on
	tag string

	ch       chan *proto.Sentence
	finished chan struct{} // closed after ch is closed and err/done are final
	canceled chan struct{} // closed when Cancel sends /cancel; lets queued sentences be dropped
	notify   chan struct{} // wakes forward when the queue grows or the command ends

	mu         sync.Mutex
	queue      []*proto.Sentence // !re sentences not yet delivered on ch
	cancelSent bool              // a /cancel for this command was written
	ended      bool              // the command is over; Cancel is a no-op

	trap *DeviceError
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
// Other commands, and other Listen streams, can run on the same Client at
// the same time. Replies that the caller has not received yet are queued in
// memory, so a slow receiver does not hold up other commands; after a cancel,
// queued replies nobody receives are dropped.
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
	s, err := c.currentSession(ctx)
	if err != nil {
		return nil, fmt.Errorf("routeros: listen: %w", err)
	}
	s.start()

	l := &ListenReply{
		s:        s,
		ch:       make(chan *proto.Sentence, listenBuffer),
		finished: make(chan struct{}),
		canceled: make(chan struct{}),
		notify:   make(chan struct{}, 1),
	}
	tag, err := s.register(&request{listen: l})
	if err != nil {
		return nil, fmt.Errorf("routeros: listen: %w", err)
	}
	l.tag = tag

	if err := s.send(ctx, tag, command, params, collectRequestOptions(opts...)); err != nil {
		s.unregister(tag)
		return nil, fmt.Errorf("routeros: listen send: %w", err)
	}
	go l.forward()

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
// If the /cancel cannot be written, the connection is closed so the stream
// does not wait for a reply that will never come. If it is written but the
// router never answers, the stream waits, unless the client was created with
// WithCancelTimeout: then the connection is closed after that time and Err
// wraps ErrCancelTimeout.
func (l *ListenReply) Cancel(ctx context.Context) error {
	l.mu.Lock()
	if l.ended || l.cancelSent {
		l.mu.Unlock()
		return nil
	}
	l.cancelSent = true
	close(l.canceled)
	l.mu.Unlock()

	if err := l.s.sendCancel(ctx, l.tag); err != nil {
		l.s.fail(err)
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

// handle takes one sentence for this command from the client's reader and
// reports whether the command is over.
func (l *ListenReply) handle(sen *proto.Sentence) bool {
	switch sen.Word {
	case replyRe:
		l.mu.Lock()
		l.queue = append(l.queue, sen)
		l.mu.Unlock()
		l.wake()
	case replyTrap:
		l.trap = parseTrapError(sen)
	case replyDone:
		l.mu.Lock()
		interrupted := l.cancelSent && l.trap != nil && l.trap.Category == trapCategoryInterrupted
		l.done = sen
		if l.trap != nil && !interrupted {
			l.err = l.trap
		}
		l.ended = true
		l.mu.Unlock()
		l.wake()
		return true
	case replyEmpty:
		// RouterOS 7.18+: no data. Keep reading until !done.
	}
	return false
}

// fail ends the command because the connection stopped.
func (l *ListenReply) fail(cause error) {
	l.mu.Lock()
	var fe *FatalError
	if errors.As(cause, &fe) {
		l.err = cause
	} else {
		l.err = fmt.Errorf("routeros: listen read: %w", cause)
	}
	l.ended = true
	l.mu.Unlock()
	l.wake()
}

// wake tells forward that the queue changed or the command ended. It never
// blocks: one pending signal is enough, because forward rereads the state.
func (l *ListenReply) wake() {
	select {
	case l.notify <- struct{}{}:
	default:
	}
}

// forward delivers queued sentences on ch, then closes ch once the command
// is over and the queue is empty.
func (l *ListenReply) forward() {
	defer func() {
		close(l.ch)
		close(l.finished)
	}()
	for {
		l.mu.Lock()
		if len(l.queue) == 0 {
			ended := l.ended
			l.mu.Unlock()
			if ended {
				return
			}
			<-l.notify
			continue
		}
		sen := l.queue[0]
		l.queue[0] = nil
		l.queue = l.queue[1:]
		l.mu.Unlock()

		// After a cancel, a caller that stopped receiving must not keep the
		// stream from ending.
		select {
		case l.ch <- sen:
		case <-l.canceled:
		}
	}
}
