// Package api implements the MikroTik RouterOS API Protocol (TCP, port 8728/8729).
// It works with all RouterOS versions (v6 and v7).
//
// A Client maintains a single TCP connection and is safe for concurrent use:
// commands and Listen streams from different goroutines share the connection,
// and each reply is matched to its command by .tag.
package api
