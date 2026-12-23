package api

import (
	"context"
	"crypto/md5"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api/proto"
)

// ClientOption configures the Client via functional options pattern.
// Pass one or more ClientOption values to Dial to customize the connection.
type ClientOption func(*clientConfig)

// clientConfig holds the configuration for establishing a connection.
type clientConfig struct {
	useTLS        bool          // whether to use TLS encryption
	tlsConfig     *tls.Config   // custom TLS configuration (nil = use defaults)
	timeout       time.Duration // connection and login timeout
	reconnect     bool          // dial again when a command finds the connection gone
	onReconnect   func()        // called after each successful reconnect
	maxInFlight   int           // most commands waiting for a reply at once; 0 means no limit
	cancelTimeout time.Duration // how long the router may take to confirm a /cancel; 0 means forever
	listenLimit   int           // most replies queued per Listen stream; 0 or less means no limit
}

// Reconnect back-off: after a failed reconnect, calls fail at once with the
// dial error until the wait is over. The wait doubles up to the maximum and
// starts again after a reconnect succeeds.
const (
	reconnectMinWait = time.Second
	reconnectMaxWait = 30 * time.Second
)

// Client holds a connection to a RouterOS device.
//
// A Client is safe for concurrent use by multiple goroutines. Every command
// is sent with its own .tag, and one reader goroutine hands each reply to the
// command it belongs to, so commands and Listen streams from different
// goroutines can run on the same connection at the same time.
//
// When the connection is lost, the Client stays unusable unless it was
// created with WithReconnect, in which case the next command dials again.
type Client struct {
	// redial opens a new logged-in connection. It is nil unless reconnect
	// is enabled; tests replace it.
	redial      func(ctx context.Context) (*session, error)
	onReconnect func()
	now         func() time.Time // clock for the back-off; tests replace it

	// inflight holds one token per command waiting for a reply. It is nil
	// when WithMaxInFlight is not used. It belongs to the Client, not the
	// session, so the limit stays the same across reconnects.
	inflight chan struct{}

	listenLimit int // see WithListenBuffer; set once by Dial

	mu        sync.Mutex
	s         *session      // the current connection
	closed    bool          // Close was called; never reconnect
	redialing chan struct{} // closed when the reconnect in progress ends
	lastErr   error         // why the last reconnect failed
	retryAt   time.Time     // no reconnect before this time
	wait      time.Duration // current back-off; doubles on each failed reconnect
}

const (
	// writeGrace lets a sentence that is being written when its context ends
	// reach a router that is only slow, so the shared connection survives.
	writeGrace = time.Second

	// cancelWriteTimeout bounds the /cancel write of ListenReply.Cancel, which
	// does not stop when the caller's context does.
	cancelWriteTimeout = 5 * time.Second

	// defaultListenLimit is the WithListenBuffer value when the option is
	// not used.
	defaultListenLimit = 10000
)

// session is one logged-in connection and the commands running on it. A
// Client replaces its session when it reconnects; commands and Listen
// streams stay with the session they started on.
type session struct {
	conn   net.Conn      // underlying TCP or TLS connection
	reader *proto.Reader // reads API sentences; owned by readLoop once started
	writer *proto.Writer // writes API sentences; guarded by wsem

	wsem      chan struct{} // holds one token while a sentence is written; a channel so waiting can be canceled
	startOnce sync.Once     // starts readLoop on the first command

	// cancelTimeout is how long the router may take to answer a /cancel
	// before the connection is closed with ErrCancelTimeout. Zero waits
	// forever. Set once before the session is used.
	cancelTimeout time.Duration

	mu      sync.Mutex
	tagSeq  uint64              // last .tag value handed out
	pending map[string]*request // commands waiting for replies, by .tag
	err     error               // set once the connection is unusable

	writeGrace  time.Duration // time a running write gets after its ctx ends
	cancelWrite time.Duration // time ListenReply.Cancel gets to write /cancel
}

// request is a command waiting for its replies.
type request struct {
	listen *ListenReply // set for a Listen; nil for a plain command

	re    []*proto.Sentence
	trap  *DeviceError
	reply *Reply
	err   error
	done  chan struct{} // closed when reply or err is set (plain commands)

	// slot is the WithMaxInFlight slot the command holds, or nil. It is
	// given back by finish, once the router is done with the command, not
	// when the caller stops waiting.
	slot     chan struct{}
	freeSlot sync.Once
}

// finish gives back the command's WithMaxInFlight slot, if it holds one.
// It is safe to call more than once.
func (r *request) finish() {
	r.freeSlot.Do(func() {
		if r.slot != nil {
			<-r.slot
		}
	})
}

// WithTLS enables TLS-encrypted connection on port 8729 (by default).
// When enabled, the client connects using TLS with default configuration.
// For custom TLS settings (e.g., InsecureSkipVerify), use WithTLSConfig instead.
func WithTLS(useTLS bool) ClientOption {
	return func(c *clientConfig) {
		c.useTLS = useTLS
	}
}

// WithTLSConfig sets a custom TLS configuration for the connection.
// This implicitly enables TLS (no need to also call WithTLS).
// Use this for self-signed certificates:
//
//	api.WithTLSConfig(&tls.Config{InsecureSkipVerify: true})
func WithTLSConfig(config *tls.Config) ClientOption {
	return func(c *clientConfig) {
		c.tlsConfig = config
		c.useTLS = true // TLS is always enabled when a custom config is provided
	}
}

// WithReconnect makes the Client dial and log in again when a command finds
// the connection lost, for example after the router rebooted or the network
// dropped. Off by default.
//
// Reconnecting happens on the next command or Listen, using that call's
// context and the address, credentials and options given to Dial. Callers
// that arrive at the same time wait for the same attempt.
//
// Commands that were running when the connection was lost still return the
// error, and running Listen streams end; they are never sent again, because
// the router may already have carried them out. If a reconnect fails, calls
// fail at once with that error for a while (one second at first, doubling up
// to 30 seconds) before the next attempt, so a router that is down is not
// flooded with logins. Close stops reconnecting for good.
//
//	client, err := api.Dial("192.168.88.1", "admin", "password",
//	    api.WithReconnect(true),
//	)
func WithReconnect(enabled bool) ClientOption {
	return func(c *clientConfig) {
		c.reconnect = enabled
	}
}

// WithOnReconnect sets a function that is called in its own goroutine after
// each successful reconnect. Use it to log the event or to start Listen
// streams again. It has no effect without WithReconnect.
func WithOnReconnect(fn func()) ClientOption {
	return func(c *clientConfig) {
		c.onReconnect = fn
	}
}

// WithMaxInFlight limits how many commands can wait for a reply on the
// connection at the same time. Further callers wait for a free slot, or
// until their context ends. Zero or less means no limit, the default.
//
// RouterOS 6 can stop answering a connection that has a few hundred
// commands queued on it at once, without closing it or reporting an error;
// under heavy writes it happened with as few as 100. A limit of 50 kept it
// answering in every test and cost no throughput, because the router, not
// the number of queued commands, sets the pace. RouterOS 7 copes with more,
// but a limit still keeps bursts short.
//
// The limit covers Run, Print and the other request methods. Listen streams
// are not counted, because they stay open for a long time and would hold
// slots that commands need. A command holds its slot until the router is
// done with it: when the call's context ends first, the slot is given back
// once the router answers the /cancel, or when the connection closes. So a
// slow router never has more commands than the limit queued on it. Pair it
// with WithCancelTimeout, so slots held by a router that stopped answering
// are freed when the connection is closed. Keep the number of Listen streams
// modest on RouterOS 6 for the same reason.
//
//	client, err := api.Dial("192.168.88.1", "admin", "password",
//	    api.WithMaxInFlight(50),
//	)
func WithMaxInFlight(n int) ClientOption {
	return func(c *clientConfig) {
		c.maxInFlight = n
	}
}

// WithListenBuffer sets how many replies each Listen stream queues for a
// caller that has not received them yet. The default is 10000. Zero or less
// means no limit, so a caller that falls behind uses memory without bound.
//
// The queue is in addition to the 16 replies held by ListenReply.Chan. When it
// is full and another reply arrives, the stream is canceled on the router: that
// reply and later ones are discarded, the replies already queued are still
// delivered, then the channel is closed and ListenReply.Err returns an error
// matching ErrListenOverflow. Other commands on the connection are not
// affected.
//
//	client, err := api.Dial("192.168.88.1", "admin", "password",
//	    api.WithListenBuffer(50000),
//	)
func WithListenBuffer(n int) ClientOption {
	return func(c *clientConfig) {
		c.listenLimit = n
	}
}

// WithCancelTimeout sets how long the router may take to answer a /cancel.
// A /cancel is sent when a command's context ends before its reply arrives,
// and when a Listen stream is canceled. If the router sends nothing back in
// time, it has stopped answering the connection: the connection is closed,
// waiting commands return an error wrapping ErrCancelTimeout, and Listen
// streams end with it. With WithReconnect, the next call dials again.
// Zero, the default, waits forever.
//
// Without this option a router that stops answering leaves the connection
// open: every later command waits for its own context to end, and canceled
// Listen streams never finish. A few seconds is a sensible value; a healthy
// router answers a /cancel at once.
//
//	client, err := api.Dial("192.168.88.1", "admin", "password",
//	    api.WithCancelTimeout(10*time.Second),
//	    api.WithReconnect(true),
//	)
func WithCancelTimeout(d time.Duration) ClientOption {
	return func(c *clientConfig) {
		c.cancelTimeout = d
	}
}

// WithTimeout sets the connection and login timeout.
// This timeout applies to both the TCP dial and the login handshake.
// After successful login, the timeout is cleared.
func WithTimeout(d time.Duration) ClientOption {
	return func(c *clientConfig) {
		c.timeout = d
	}
}

// resolveAddress ensures the address includes a port number.
// If no port is specified, the default API port is appended:
//   - Plain TCP: 8728
//   - TLS: 8729
func resolveAddress(address string, useTLS bool) string {
	// net.SplitHostPort returns an error if no port is present
	if _, _, err := net.SplitHostPort(address); err == nil {
		return address
	}
	port := DefaultPort
	if useTLS {
		port = DefaultTLSPort
	}
	// JoinHostPort adds the brackets an IPv6 address needs, so remove any
	// the caller already wrote.
	if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
		address = address[1 : len(address)-1]
	}
	return net.JoinHostPort(address, port)
}

// newClientFromConn creates a Client from an existing connection.
// This is used internally for unit testing with mock connections.
func newClientFromConn(conn net.Conn) *Client {
	return &Client{s: newSession(conn), now: time.Now, listenLimit: defaultListenLimit}
}

// newSession wraps a connection that has not logged in yet.
func newSession(conn net.Conn) *session {
	return &session{
		conn:    conn,
		reader:  proto.NewReader(conn),
		writer:  proto.NewWriter(conn),
		wsem:    make(chan struct{}, 1),
		pending: make(map[string]*request),

		writeGrace:  writeGrace,
		cancelWrite: cancelWriteTimeout,
	}
}

// Dial connects to a RouterOS device and authenticates.
// It establishes a TCP (or TLS) connection, performs the login handshake,
// and returns a ready-to-use Client.
//
// The address can be "host", "host:port", or "ip:port".
// If no port is specified, the default port is used (8728 for TCP, 8729 for TLS).
//
// Example:
//
//	// Plain TCP connection
//	client, err := api.Dial("192.168.88.1", "admin", "password")
//
//	// TLS connection with self-signed certificate
//	client, err := api.Dial("192.168.88.1", "admin", "password",
//	    api.WithTLSConfig(&tls.Config{InsecureSkipVerify: true}),
//	)
func Dial(address, username, password string, opts ...ClientOption) (*Client, error) {
	return DialContext(context.Background(), address, username, password, opts...)
}

// DialContext is like Dial but takes a context. Canceling ctx aborts the
// connection attempt and the login handshake; it has no effect on the
// returned Client once DialContext has returned.
func DialContext(ctx context.Context, address, username, password string, opts ...ClientOption) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("routeros: dial: %w", err)
	}

	// Apply all functional options to the configuration.
	cfg := &clientConfig{listenLimit: defaultListenLimit}
	for _, opt := range opts {
		opt(cfg)
	}

	// Append default port if not specified in the address.
	addr := resolveAddress(address, cfg.useTLS)

	s, err := dialSession(ctx, cfg, addr, username, password)
	if err != nil {
		return nil, err
	}
	c := &Client{s: s, now: time.Now, listenLimit: cfg.listenLimit}
	if cfg.maxInFlight > 0 {
		c.inflight = make(chan struct{}, cfg.maxInFlight)
	}
	if cfg.reconnect {
		c.redial = func(ctx context.Context) (*session, error) {
			return dialSession(ctx, cfg, addr, username, password)
		}
		c.onReconnect = cfg.onReconnect
	}
	return c, nil
}

// dialSession connects to addr and logs in.
func dialSession(ctx context.Context, cfg *clientConfig, addr, username, password string) (*session, error) {
	var conn net.Conn
	var err error

	// Create a dialer with the configured timeout.
	dialer := net.Dialer{Timeout: cfg.timeout}

	// Establish the TCP or TLS connection.
	if cfg.useTLS {
		tlsCfg := cfg.tlsConfig
		if tlsCfg == nil {
			tlsCfg = &tls.Config{} // use default TLS config if none provided
		}
		tlsDialer := tls.Dialer{NetDialer: &dialer, Config: tlsCfg}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("routeros: dial %s: %w", addr, err)
	}

	// Initialize the client with protocol reader and writer.
	c := newSession(conn)
	c.cancelTimeout = cfg.cancelTimeout

	// Apply login timeout to prevent hanging if the router doesn't respond.
	if cfg.timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(cfg.timeout))
	}

	// Perform authentication. On failure, close the connection immediately.
	// Canceling ctx during login unblocks the handshake.
	stop := watchContext(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	err = c.login(username, password)
	if cerr := stop(); cerr != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("routeros: login: %w", cerr)
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	// Clear the deadline after successful login so future commands aren't affected.
	_ = conn.SetDeadline(time.Time{})

	// A reconnect starts only once the loss of the connection is noticed,
	// which takes a running reader.
	if cfg.reconnect {
		c.start()
	}

	return c, nil
}

// Close closes the underlying TCP connection to the RouterOS device.
// Commands still waiting for a reply return an error wrapping net.ErrClosed,
// and running Listen streams end. A Client created with WithReconnect does
// not reconnect after Close.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	s := c.s
	c.mu.Unlock()
	return s.close()
}

// close closes the connection and marks it unusable.
func (s *session) close() error {
	s.mu.Lock()
	// A session that already failed has closed its connection itself, so
	// closing it again is not an error for the caller.
	failed := s.err != nil && !errors.Is(s.err, net.ErrClosed)
	if s.err == nil {
		s.err = net.ErrClosed
	}
	s.mu.Unlock()
	err := s.conn.Close()
	if failed && errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// login handles authentication, auto-detecting the login method.
//
// RouterOS 6.43+ uses plaintext login: the client sends username and password
// directly, and the router replies with !done on success.
//
// RouterOS < 6.43 uses MD5 challenge-response: the router replies with a
// challenge token in the "ret" field of !done, and the client must compute
// an MD5 hash and send it back. This is handled by loginLegacy.
func (s *session) login(username, password string) error {
	// Send the login command with credentials.
	s.writer.BeginSentence()
	s.writer.WriteWord("/login")
	s.writer.WriteWord("=name=" + username)
	s.writer.WriteWord("=password=" + password)
	if err := s.writer.EndSentence(); err != nil {
		return fmt.Errorf("routeros: login write: %w", err)
	}

	// Read the router's response.
	sen, err := s.reader.ReadSentence()
	if err != nil {
		return fmt.Errorf("routeros: login read: %w", err)
	}

	// !trap means authentication failed (bad credentials or permission denied).
	// Read and discard the following !done sentence before returning the error.
	if sen.Word == replyTrap {
		_, _ = s.reader.ReadSentence()
		return parseTrapError(sen)
	}

	// !fatal means a critical error (e.g., too many sessions).
	// The connection is closed by the router after a fatal error.
	if sen.Word == replyFatal {
		return parseFatalError(sen)
	}

	if sen.Word != replyDone {
		return unexpectedLoginReply(sen)
	}

	// If !done contains a "ret" field, the router is using the legacy
	// challenge-response login method (pre-6.43).
	if challenge, ok := sen.Get("ret"); ok {
		return s.loginLegacy(username, password, challenge)
	}

	// !done without "ret" means successful modern login (post-6.43).
	return nil
}

// loginLegacy handles the pre-6.43 MD5 challenge-response login.
//
// The router sends a hex-encoded challenge. The client computes:
//
//	MD5(0x00 + password + challenge_bytes)
//
// and sends the result as a hex string prefixed with "00".
func (s *session) loginLegacy(username, password, challenge string) error {
	// Decode the hex challenge from the router.
	challengeBytes, err := hex.DecodeString(challenge)
	if err != nil {
		return fmt.Errorf("routeros: decode challenge: %w", err)
	}

	// Compute the MD5 response: MD5(0x00 + password + challenge).
	h := md5.New()
	h.Write([]byte{0})        // null byte prefix (required by the protocol)
	h.Write([]byte(password)) // user's password
	h.Write(challengeBytes)   // challenge from the router
	response := fmt.Sprintf("00%x", h.Sum(nil))

	// Send the second login command with the computed response.
	s.writer.BeginSentence()
	s.writer.WriteWord("/login")
	s.writer.WriteWord("=name=" + username)
	s.writer.WriteWord("=response=" + response)
	if err := s.writer.EndSentence(); err != nil {
		return fmt.Errorf("routeros: login write: %w", err)
	}

	// Read the router's final response.
	sen, err := s.reader.ReadSentence()
	if err != nil {
		return fmt.Errorf("routeros: login read: %w", err)
	}

	// !trap means the MD5 response was incorrect.
	if sen.Word == replyTrap {
		_, _ = s.reader.ReadSentence()
		return parseTrapError(sen)
	}

	// !fatal means a critical error occurred.
	if sen.Word == replyFatal {
		return parseFatalError(sen)
	}

	if sen.Word != replyDone {
		return unexpectedLoginReply(sen)
	}

	// !done means successful legacy login.
	return nil
}

// unexpectedLoginReply reports a reply that is neither success nor a known
// failure, for example when the port does not speak the API protocol.
func unexpectedLoginReply(sen *proto.Sentence) error {
	return fmt.Errorf("routeros: login: unexpected reply %.64q", sen.Word)
}

// start launches the reader goroutine, once. Login runs before it, reading
// the connection directly. Without WithReconnect the reader starts with the
// first command.
func (s *session) start() {
	s.startOnce.Do(func() { go s.readLoop() })
}

// register gives req a new .tag and records it, before anything is sent, so
// a reply that arrives quickly is not lost.
func (s *session) register(req *request) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return "", s.connErr()
	}
	s.tagSeq++
	tag := strconv.FormatUint(s.tagSeq, 10)
	s.pending[tag] = req
	return tag, nil
}

// unregister forgets the command waiting on tag. Replies that still arrive
// for it are dropped by readLoop.
func (s *session) unregister(tag string) {
	s.mu.Lock()
	delete(s.pending, tag)
	s.mu.Unlock()
}

// connErr reports why the connection is unusable. c.mu must be held.
func (s *session) connErr() error {
	var fe *FatalError
	if errors.As(s.err, &fe) {
		return s.err
	}
	return fmt.Errorf("routeros: connection closed: %w", s.err)
}

// fail marks the connection unusable with cause and closes it. The reader
// then ends every waiting command with cause.
func (s *session) fail(cause error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = cause
	}
	s.mu.Unlock()
	// tls.Conn.Close first writes close_notify, which blocks for seconds on a
	// stalled socket, so close the socket under it first.
	if t, ok := s.conn.(*tls.Conn); ok {
		_ = t.NetConn().Close()
	}
	_ = s.conn.Close()
}

// send writes one command sentence with the given .tag. Writes from
// different goroutines are serialized. If ctx is canceled before the write
// starts, nothing is sent. A write already running gets writeGrace to finish,
// because a partly written sentence corrupts the stream; if it does not, the
// connection is closed.
func (s *session) send(ctx context.Context, tag, command string, params map[string]string, opts *requestOptions) error {
	select {
	case s.wsem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.wsem }()

	// select picks at random when the lock and ctx.Done are both ready.
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.write(ctx, tag, command, params, opts)
}

// write writes one sentence and closes the connection if that fails. The
// caller holds wsem.
func (s *session) write(ctx context.Context, tag, command string, params map[string]string, opts *requestOptions) error {
	stop := watchContext(ctx, func() { _ = s.conn.SetWriteDeadline(time.Now().Add(s.writeGrace)) })

	s.writer.BeginSentence()
	s.writer.WriteWord(command)
	s.writer.WriteWord(".tag=" + tag)

	// Write each parameter as an API attribute word (=key=value).
	for k, v := range params {
		s.writer.WriteWord("=" + k + "=" + v)
	}

	// Write the proplist word to limit returned properties.
	if len(opts.proplist) > 0 {
		s.writer.WriteWord(proplistWord(opts.proplist))
	}

	// Write each query word for filtering.
	for _, q := range opts.query {
		s.writer.WriteWord(q)
	}

	err := s.writer.EndSentence()
	if cerr := stop(); cerr != nil {
		// Clear the deadline the watcher set. If the whole sentence went out
		// before the cancel took effect, the write still succeeded.
		_ = s.conn.SetWriteDeadline(time.Time{})
		if err != nil {
			err = cerr
		}
	}
	if err != nil {
		s.fail(err)
		return err
	}
	return nil
}

// readLoop reads every sentence from the router and hands it to the command
// with the same .tag. Sentences for a tag nobody waits on (the rest of a
// canceled command, or the reply to a /cancel) are dropped. It runs until the
// connection fails or is closed, then ends every waiting command.
func (s *session) readLoop() {
	for {
		sen, err := s.reader.ReadSentence()
		if err != nil {
			// A protocol error leaves the socket open, so close it here.
			s.fail(err)
			s.shutdown(err)
			return
		}
		if sen.Word == replyFatal {
			// The router closes the connection after !fatal.
			s.shutdown(parseFatalError(sen))
			_ = s.conn.Close()
			return
		}

		s.mu.Lock()
		req := s.pending[sen.Tag]
		s.mu.Unlock()
		if req == nil {
			continue
		}

		if req.listen != nil {
			// Unregister first: once handle sees !done, Chan can close, and
			// the command must not count as waiting after that.
			if sen.Word == replyDone {
				s.unregister(sen.Tag)
			}
			req.listen.handle(sen)
			continue
		}

		switch sen.Word {
		case replyRe:
			// !re: a data sentence containing record fields.
			req.re = append(req.re, sen)
		case replyTrap:
			// !trap: an error occurred; the command still ends with !done.
			req.trap = parseTrapError(sen)
		case replyDone:
			// !done: the end of the reply.
			s.unregister(sen.Tag)
			if req.trap != nil {
				req.err = req.trap
			} else {
				req.reply = &Reply{Re: req.re, Done: sen}
			}
			req.finish()
			close(req.done)
		case replyEmpty:
			// !empty: RouterOS 7.18+ sends this when no data matches.
			// Ignored; the command still ends with !done.
		}
	}
}

// shutdown ends every waiting command after the connection stopped. The
// first recorded cause (Close, a failed write, !fatal) wins over readErr.
func (s *session) shutdown(readErr error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = readErr
	}
	cause := s.err
	wrapped := s.connErr()
	reqs := s.pending
	s.pending = make(map[string]*request)
	s.mu.Unlock()

	for _, req := range reqs {
		if req.listen != nil {
			req.listen.fail(cause)
			continue
		}
		req.err = wrapped
		req.finish()
		close(req.done)
	}
}

// execute sends a command and waits for its reply. Canceling ctx while
// waiting sends /cancel for the command and returns at once; the connection
// stays usable and the rest of the command's replies are dropped.
func (c *Client) execute(ctx context.Context, command string, params map[string]string, opts ...RequestOption) (*Reply, error) {
	reqOpts := collectRequestOptions(opts...)
	if err := checkWords(command, reqOpts); err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("routeros: %w", err)
	}
	req := &request{done: make(chan struct{})}
	if c.inflight != nil {
		// Wait for a free slot (WithMaxInFlight) before touching the
		// connection, so a caller that gives up here sends nothing.
		select {
		case c.inflight <- struct{}{}:
			req.slot = c.inflight
		case <-ctx.Done():
			return nil, fmt.Errorf("routeros: %w", ctx.Err())
		}
	}
	s, err := c.currentSession(ctx)
	if err != nil {
		req.finish()
		return nil, err
	}
	s.start()

	tag, err := s.register(req)
	if err != nil {
		req.finish()
		return nil, err
	}

	if err := s.send(ctx, tag, command, params, reqOpts); err != nil {
		// Nothing reached the router, or send closed the connection;
		// either way no reply will finish the command.
		s.unregister(tag)
		req.finish()
		return nil, fmt.Errorf("routeros: send: %w", err)
	}

	select {
	case <-req.done:
		return req.reply, req.err
	case <-ctx.Done():
		// select picks at random, so the reply may be here as well.
		select {
		case <-req.done:
			return req.reply, req.err
		default:
		}
		s.cancelCommand(tag)
		return nil, fmt.Errorf("routeros: %w", ctx.Err())
	}
}

// currentSession returns the connection to use for a command. If the connection
// is lost and reconnect is enabled, it dials again first; callers that
// arrive during a reconnect wait for it. Otherwise it returns the current
// connection, whose register reports why it cannot be used.
func (c *Client) currentSession(ctx context.Context) (*session, error) {
	for {
		c.mu.Lock()
		cur := c.s
		if c.redial == nil || c.closed || !cur.lost() {
			c.mu.Unlock()
			return cur, nil
		}
		if wait := c.redialing; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, fmt.Errorf("routeros: reconnect: %w", ctx.Err())
			}
		}
		if c.now().Before(c.retryAt) {
			err := c.lastErr
			c.mu.Unlock()
			return nil, fmt.Errorf("routeros: reconnect: %w", err)
		}
		wait := make(chan struct{})
		c.redialing = wait
		c.mu.Unlock()

		next, err := c.redial(ctx)

		c.mu.Lock()
		c.redialing = nil
		close(wait)
		if err != nil {
			// A canceled caller says nothing about the router, so it does
			// not start a back-off.
			if ctx.Err() == nil {
				c.lastErr = err
				c.wait = min(max(c.wait*2, reconnectMinWait), reconnectMaxWait)
				c.retryAt = c.now().Add(c.wait)
			}
			c.mu.Unlock()
			return nil, fmt.Errorf("routeros: reconnect: %w", err)
		}
		if c.closed {
			// Close was called while dialing.
			c.mu.Unlock()
			_ = next.close()
			return cur, nil
		}
		c.s = next
		c.lastErr, c.wait, c.retryAt = nil, 0, time.Time{}
		hook := c.onReconnect
		c.mu.Unlock()
		if hook != nil {
			go hook()
		}
		return next, nil
	}
}

// lost reports whether the connection can no longer be used.
func (s *session) lost() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err != nil
}

// cancelCommand sends /cancel for tag in the background. The command stays
// registered so the reader consumes the rest of its replies.
func (s *session) cancelCommand(tag string) {
	go func() {
		_ = s.sendCancel(context.Background(), tag)
	}()
}

// sendCancel sends /cancel for the command with the given tag. The /cancel
// is registered under a tag of its own, so readLoop sees the router's answer
// to it. Any answer, even a !trap because the command already ended, shows
// that the router still reads the connection.
//
// With cancelTimeout set, a watcher closes the connection with
// ErrCancelTimeout if no answer arrives in time. The clock starts before
// the write, so a router that has stopped reading, and leaves the write
// blocked, is caught as well.
func (s *session) sendCancel(ctx context.Context, tag string) error {
	req := &request{done: make(chan struct{})}
	ct, err := s.register(req)
	if err != nil {
		return err
	}
	abort := make(chan struct{})
	if s.cancelTimeout > 0 {
		go s.watchCancel(ct, req, abort)
	}
	if err := s.send(ctx, ct, "/cancel", map[string]string{"tag": tag}, &requestOptions{}); err != nil {
		// Either nothing was written, or send already closed the
		// connection; in both cases there is no answer to wait for.
		s.unregister(ct)
		close(abort)
		return err
	}
	return nil
}

// sendCancelWhenFree is sendCancel for a caller that nobody waits on. Another
// command's slow write is no reason to close the connection, so it waits for
// wsem without a limit; closing the connection ends that write and the wait.
// The time limits start once it may write.
func (s *session) sendCancelWhenFree(tag string) {
	s.wsem <- struct{}{}
	defer func() { <-s.wsem }()

	req := &request{done: make(chan struct{})}
	ct, err := s.register(req)
	if err != nil {
		return // the connection is already lost
	}
	if s.cancelTimeout > 0 {
		go s.watchCancel(ct, req, nil)
	}
	ctx, stop := context.WithTimeout(context.Background(), s.cancelWrite)
	defer stop()
	// A failed write closes the connection, which ends every stream.
	_ = s.write(ctx, ct, "/cancel", map[string]string{"tag": tag}, &requestOptions{})
}

// watchCancel closes the connection with ErrCancelTimeout unless the router
// answers the /cancel registered under ct within cancelTimeout. abort is
// closed when the /cancel could not be sent.
func (s *session) watchCancel(ct string, req *request, abort <-chan struct{}) {
	t := time.NewTimer(s.cancelTimeout)
	defer t.Stop()
	select {
	case <-req.done:
	case <-abort:
	case <-t.C:
		s.unregister(ct)
		s.fail(ErrCancelTimeout)
	}
}

// watchContext calls interrupt when ctx is canceled, to unblock I/O. The
// returned stop function ends the watch and reports ctx.Err() if interrupt
// ran.
func watchContext(ctx context.Context, interrupt func()) (stop func() error) {
	if ctx.Done() == nil {
		return func() error { return nil }
	}
	done := make(chan struct{})
	result := make(chan bool, 1) // true if the watcher interrupted the I/O
	go func() {
		select {
		case <-ctx.Done():
			interrupt()
			result <- true
		case <-done:
			result <- false
		}
	}()
	return func() error {
		close(done)
		// Wait for the watcher so it can't interrupt after stop returns.
		if <-result {
			return ctx.Err()
		}
		return nil
	}
}

// Auth verifies the connection by querying system resource info.
// Returns system information including board-name, version, platform, and uptime.
func (c *Client) Auth(ctx context.Context) (*Reply, error) {
	return c.execute(ctx, "/system/resource/print", nil)
}

// Print retrieves data from RouterOS by sending a /command/print request.
// Use WithProplist to limit returned properties and WithQuery for filtering.
//
// Example:
//
//	reply, err := client.Print(ctx, "/ip/address",
//	    api.WithProplist("address", "interface"),
//	)
func (c *Client) Print(ctx context.Context, command string, opts ...RequestOption) (*Reply, error) {
	return c.execute(ctx, command+"/print", nil, opts...)
}

// Add creates a new record in RouterOS by sending a /command/add request.
// The params map contains the fields for the new record.
// Returns the created record's ID in reply.Done.Get("ret").
//
// Example:
//
//	reply, err := client.Add(ctx, "/ip/address", map[string]string{
//	    "address": "10.0.0.1/24", "interface": "ether1",
//	})
//	id, _ := reply.Done.Get("ret")
func (c *Client) Add(ctx context.Context, command string, params map[string]string, opts ...RequestOption) (*Reply, error) {
	return c.execute(ctx, command+"/add", params, opts...)
}

// Set updates an existing record in RouterOS by sending a /command/set request.
// The params map must include ".id" to identify the record to update.
//
// Example:
//
//	_, err := client.Set(ctx, "/ip/address", map[string]string{
//	    ".id": "*1", "comment": "Updated via API",
//	})
func (c *Client) Set(ctx context.Context, command string, params map[string]string, opts ...RequestOption) (*Reply, error) {
	return c.execute(ctx, command+"/set", params, opts...)
}

// Remove deletes a record from RouterOS by sending a /command/remove request.
// The id parameter is the record's internal ID (e.g., "*1").
//
// Example:
//
//	_, err := client.Remove(ctx, "/ip/address", "*1")
func (c *Client) Remove(ctx context.Context, command, id string, opts ...RequestOption) (*Reply, error) {
	return c.execute(ctx, command+"/remove", map[string]string{".id": id}, opts...)
}

// Run executes an arbitrary RouterOS command with optional parameters.
// Unlike Print/Add/Set/Remove, Run does not append a sub-command suffix.
//
// Example:
//
//	reply, err := client.Run(ctx, "/system/reboot", nil)
func (c *Client) Run(ctx context.Context, command string, params map[string]string, opts ...RequestOption) (*Reply, error) {
	return c.execute(ctx, command, params, opts...)
}

// parseTrapError creates a DeviceError from a !trap sentence.
// Extracts the "category" (0-7) and "message" fields from the sentence.
func parseTrapError(sen *proto.Sentence) *DeviceError {
	category := 0
	if catStr, ok := sen.Get("category"); ok {
		category, _ = strconv.Atoi(catStr)
	}
	msg, _ := sen.Get("message")
	return &DeviceError{
		Category: category,
		Message:  msg,
	}
}

// parseFatalError creates a FatalError from a !fatal sentence.
// Fatal errors indicate the connection has been closed by the router.
func parseFatalError(sen *proto.Sentence) *FatalError {
	msg, _ := sen.Get("message")
	return &FatalError{Message: msg}
}
