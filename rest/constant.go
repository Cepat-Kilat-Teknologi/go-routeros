package rest

import "time"

const (
	// httpProtocol is the plain HTTP scheme used for unencrypted connections (port 80).
	httpProtocol = "http"
	// httpsProtocol is the TLS-secured HTTPS scheme used for encrypted connections (port 443).
	httpsProtocol = "https"
	// schemeSeparator follows the scheme in a URL.
	schemeSeparator = "://"
	// maxRedirects is net/http's default redirect limit.
	maxRedirects = 10

	// Settings of the standard http.DefaultTransport.
	dialTimeout         = 30 * time.Second
	idleConnTimeout     = 90 * time.Second
	tlsHandshakeTimeout = 10 * time.Second
	maxIdleConns        = 100

	// defaultMaxConnsPerHost is below the 20 sessions that the RouterOS www
	// service accepts by default. Bursts of 32 and more connections failed
	// with EOF on a 7.25.3 CHR.
	defaultMaxConnsPerHost = 8

	defaultTimeout         = 90 * time.Second
	defaultMaxResponseSize = 64 << 20  // 64 MiB
	maxDrain               = 256 << 10 // most bytes read before closing a body

	// MethodGet is the HTTP GET method, used for retrieving data (Print).
	MethodGet = "GET"
	// MethodPost is the HTTP POST method, used for executing commands (Run).
	MethodPost = "POST"
	// MethodPut is the HTTP PUT method, used for creating records (Add).
	MethodPut = "PUT"
	// MethodPatch is the HTTP PATCH method, used for updating records (Set).
	MethodPatch = "PATCH"
	// MethodDelete is the HTTP DELETE method, used for deleting records (Remove).
	MethodDelete = "DELETE"

	// tlsHandshakeFailure is the error substring that indicates a TLS handshake failure.
	// With WithHTTPFallback, such a request is retried over plain HTTP.
	tlsHandshakeFailure = "tls: handshake failure"
)
