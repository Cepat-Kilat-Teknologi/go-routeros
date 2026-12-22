package api

import (
	"errors"
	"fmt"
)

// ErrCancelTimeout means the router did not answer a /cancel within the time
// set by WithCancelTimeout. The router has stopped answering the
// connection, so the client closed it. Commands that were waiting and
// Listen streams that were running end with an error wrapping it; use
// errors.Is to check.
var ErrCancelTimeout = errors.New("routeros: router did not answer /cancel in time")

// ErrListenOverflow means a Listen stream had more unreceived replies than
// WithListenBuffer allows. The client canceled the stream and discarded the
// replies that did not fit, so the caller has missed changes; use errors.Is to
// check, then read the current state again and call Listen.
var ErrListenOverflow = errors.New("routeros: listen queue is full")

// DeviceError represents a !trap response from RouterOS.
// Trap errors occur when a command fails (e.g., bad parameters,
// missing record, invalid command). The connection remains open.
//
// Category codes:
//   - 0: Missing item or command
//   - 1: Argument value failure
//   - 2: Command interrupted
//   - 3: Scripting failure
//   - 4: General failure
//   - 5: API-related failure
//   - 6: TTY-related failure
//   - 7: Value from :return
type DeviceError struct {
	Category int    // trap category code (0-7)
	Message  string // human-readable error message from the router
}

// Error implements the error interface.
// Returns a formatted string with the message and category code.
func (e *DeviceError) Error() string {
	return fmt.Sprintf("routeros: trap: %s (category %d)", e.Message, e.Category)
}

// FatalError represents a !fatal response from RouterOS.
// Fatal errors are unrecoverable; the router closes the connection
// immediately after sending a !fatal reply. Call Dial again, or create the
// client with WithReconnect to dial again on the next command.
type FatalError struct {
	Message string // human-readable error message from the router
}

// Error implements the error interface.
func (e *FatalError) Error() string {
	return fmt.Sprintf("routeros: fatal: %s", e.Message)
}
