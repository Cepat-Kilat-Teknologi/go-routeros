// Package rest provides a client for the MikroTik RouterOS v7 REST API.
//
// The REST API communicates over HTTP/HTTPS (ports 80/443) and is available
// on RouterOS v7 and later. It uses standard HTTP methods for CRUD operations:
//   - GET for reading data (Print)
//   - PUT for creating records (Add)
//   - PATCH for updating records (Set)
//   - DELETE for removing records (Remove)
//   - POST for executing commands (Run)
//
// Usage:
//
//	client := rest.NewClient("https://192.168.88.1", "admin", "password")
//	result, err := client.Print(ctx, "ip/address")
//
// The router certificate is verified. [WithInsecureSkipVerify] turns that off
// and is meant for testing only.
//
// A command is the URL path below /rest, such as "ip/address/*1". Characters
// that a path cannot hold are escaped, and valid percent escapes are kept, so
// write a literal '%', '?' or '#' in a name as %25, %3F or %23.
package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ClientOption configures the Client via functional options pattern.
// Pass one or more ClientOption values to NewClient to customize behavior.
type ClientOption func(*Client)

// Client holds connection configuration and credentials for a RouterOS device.
// A Client is safe for concurrent use by multiple goroutines. Connections to the
// router are reused, also between clients.
type Client struct {
	host               string        // RouterOS device hostname or IP (with optional scheme)
	username           string        // authentication username
	password           string        // authentication password
	insecureSkipVerify bool          // skip TLS certificate verification (for self-signed certs)
	timeout            time.Duration // HTTP client timeout for each request
	httpClient         *http.Client  // built by NewClient unless set by WithHTTPClient
	httpFallback       bool          // retry over plain HTTP when the HTTPS handshake fails
	maxResponseSize    int64
	maxConnsPerHost    int // zero for no limit
}

// NewClient creates a new RouterOS REST API client.
// The host can be an IP address, hostname, or URL with scheme:
//   - "192.168.88.1" — uses HTTP by default
//   - "https://192.168.88.1" — uses HTTPS
//
// Plain HTTP requests are sent directly to the host: HTTP_PROXY is ignored and
// a wrapper set on http.DefaultTransport is not used, because a proxy would
// receive the password. To use a proxy, pass a client to [WithHTTPClient].
//
// At most 8 connections are open to one router, so further requests wait for a
// free one (see [WithMaxConnsPerHost]).
//
// Requests time out after 90 seconds (see [WithTimeout]) and response bodies
// are limited to 64 MiB (see [WithMaxResponseSize]).
//
// Example, verifying the router certificate:
//
//	client := rest.NewClient("https://192.168.88.1", "admin", "password",
//	    rest.WithTimeout(30 * time.Second),
//	)
//
// For testing only, rest.WithInsecureSkipVerify(true) accepts any certificate.
func NewClient(host, username, password string, opts ...ClientOption) *Client {
	c := &Client{
		host:     host,
		username: username,
		password: password,

		timeout:         defaultTimeout,
		maxResponseSize: defaultMaxResponseSize,
		maxConnsPerHost: defaultMaxConnsPerHost,
	}
	// Apply all functional options.
	for _, opt := range opts {
		opt(c)
	}
	if c.httpClient == nil {
		c.httpClient = c.newHTTPClient()
	}
	return c
}

func (c *Client) newHTTPClient() *http.Client {
	return createHTTPClient(c.insecureSkipVerify, c.maxConnsPerHost, c.timeout)
}

// WithInsecureSkipVerify skips TLS certificate verification.
// Use this when connecting to routers with self-signed certificates.
// WARNING: This disables certificate validation and should not be
// used in production without understanding the security implications.
func WithInsecureSkipVerify(skip bool) ClientOption {
	return func(c *Client) {
		c.insecureSkipVerify = skip
	}
}

// WithTimeout sets the HTTP client timeout for each request.
// This is the total time allowed for a single HTTP request/response cycle.
// The default is 90 seconds; zero disables the timeout.
func WithTimeout(d time.Duration) ClientOption {
	return func(c *Client) {
		c.timeout = d
	}
}

// WithMaxResponseSize limits the number of bytes read from a response body,
// for success and error responses. A larger body is an error that matches
// [ErrResponseTooLarge]; truncated data is never returned. The default is
// 64 MiB; zero or a negative value removes the limit.
func WithMaxResponseSize(n int64) ClientOption {
	return func(c *Client) {
		c.maxResponseSize = n
	}
}

// WithMaxConnsPerHost limits the connections open to one router. A request
// over the limit waits for a free connection, and the wait counts against its
// context and timeout. The default is 8; zero or a negative value removes the
// limit. Clients with the same limit and certificate verification share it.
//
// A long-running command, such as a ping, holds a connection until it ends.
// RouterOS accepts 20 sessions on a www service by default, counting every
// program that talks to the router.
func WithMaxConnsPerHost(n int) ClientOption {
	return func(c *Client) {
		c.maxConnsPerHost = max(n, 0)
	}
}

// WithHTTPFallback makes the client retry a request over plain HTTP when the
// HTTPS handshake fails, for example on a router whose www-ssl service has no
// certificate. The retry sends the credentials and the request unencrypted,
// so enable it only on trusted networks. It is off by default: a failed
// handshake is returned as an error.
func WithHTTPFallback(enabled bool) ClientOption {
	return func(c *Client) {
		c.httpFallback = enabled
	}
}

// WithHTTPClient sets a custom http.Client, overriding InsecureSkipVerify,
// Timeout and MaxConnsPerHost.
// Use this for advanced HTTP configuration (custom transport, proxy, etc.).
// It is the only way to send plain HTTP requests through a proxy.
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		c.httpClient = hc
	}
}

// cleanHost strips the protocol scheme (http:// or https://, in any case) and
// trailing slashes from a host string.
// The scheme is determined separately by resolveProtocol.
func cleanHost(host string) string {
	for _, scheme := range []string{httpsProtocol, httpProtocol} {
		if hasScheme(host, scheme) {
			host = host[len(scheme+schemeSeparator):]
			break
		}
	}
	return strings.TrimRight(host, "/")
}

// resolveProtocol determines the protocol (http or https) from the host string.
// If the host starts with "https://" (in any case), HTTPS is used; otherwise HTTP.
func (c *Client) resolveProtocol() string {
	return determineProtocolFromURL(c.host)
}

// buildURL constructs the full REST API URL for a command.
// The URL format is: {protocol}://{host}/rest/{command}[?query_params]
//
// For example, "ip/address" becomes "http://192.168.88.1/rest/ip/address".
func (c *Client) buildURL(command string, opts *requestOptions) string {
	protocol := c.resolveProtocol()
	host := cleanHost(c.host)
	baseURL := fmt.Sprintf("%s://%s/rest/%s", protocol, host, command)

	// If no options, return the base URL without query parameters.
	if opts == nil {
		return baseURL
	}

	// Append query parameters (.proplist, filters) if present.
	q := buildURLQuery(opts)
	// Encode writes a space as "+" and "*" as %2A. The router needs a literal
	// "*" in record IDs, and "+" is not a space to it. A literal "+" or "%" is
	// already escaped, so the replacements cannot touch one.
	if encoded := queryReplacer.Replace(q.Encode()); encoded != "" {
		return baseURL + "?" + encoded
	}
	return baseURL
}

// execute runs an HTTP request with the given method, command, payload, and options.
// This is the core method that all CRUD operations delegate to.
//
// The method determines how options are applied:
//   - GET: proplist and filter are sent as URL query parameters
//   - POST: proplist and query are merged into the JSON payload body
//   - PUT/PATCH/DELETE: no options
//
// An option the method cannot apply is an error.
func (c *Client) execute(ctx context.Context, method, command string, payload []byte, opts ...RequestOption) (interface{}, error) {
	command, err := escapeCommand(command)
	if err != nil {
		return nil, err
	}
	reqOpts := collectRequestOptions(opts...)
	if err := checkOptions(method, reqOpts); err != nil {
		return nil, err
	}

	var finalURL string
	var finalPayload []byte

	// Build the URL and payload based on the HTTP method.
	switch method {
	case MethodGet:
		// For GET, options go into URL query parameters.
		finalURL = c.buildURL(command, reqOpts)
		finalPayload = payload
	case MethodPost:
		// For POST, merge proplist and query into the JSON payload body.
		finalURL = c.buildURL(command, nil)
		merged, err := mergePayloadWithOptions(payload, reqOpts)
		if err != nil {
			return nil, fmt.Errorf("failed to build request payload: %w", err)
		}
		finalPayload = merged
	default:
		// PUT, PATCH and DELETE take no options.
		finalURL = c.buildURL(command, nil)
		finalPayload = payload
	}

	requestBody := createRequestBody(finalPayload)

	// Build the HTTP request with authentication and content type.
	request, err := createRequest(ctx, method, finalURL, requestBody, c.username, c.password)
	if err != nil {
		return nil, fmt.Errorf("request creation failed: %w", err)
	}

	// Store request config for potential TLS retry.
	config := requestConfig{
		URL:      finalURL,
		Method:   method,
		Payload:  finalPayload,
		Username: c.username,
		Password: c.password,
	}

	// Execute the HTTP request. With WithHTTPFallback, a failed HTTPS
	// handshake is retried over plain HTTP.
	httpClient := c.httpClient
	if httpClient == nil {
		// A zero-value Client, not built by NewClient.
		httpClient = c.newHTTPClient()
	}
	response, err := sendRequest(httpClient, request, config, c.httpFallback)
	if err != nil {
		return nil, err
	}
	if c.maxResponseSize > 0 {
		response.Body = limitBody(response.Body, c.maxResponseSize)
	}
	defer closeResponseBody(response.Body)

	// Check for HTTP error status codes (4xx, 5xx).
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, parseAPIError(response)
	}

	// Handle 204 No Content (returned by RouterOS on successful DELETE).
	if response.StatusCode == http.StatusNoContent {
		return nil, nil
	}

	// Decode the JSON response body.
	return decodeJSONBody(response.Body)
}

// Auth verifies the connection to the RouterOS device by querying system resources.
// Returns system information including board-name, version, platform, and uptime.
func (c *Client) Auth(ctx context.Context) (interface{}, error) {
	return c.execute(ctx, MethodGet, "system/resource", nil)
}

// Print retrieves data from RouterOS via GET request.
// Use WithProplist to limit returned properties and WithFilter for simple filtering.
//
// Example:
//
//	result, err := client.Print(ctx, "ip/address",
//	    rest.WithProplist("address", "interface"),
//	)
func (c *Client) Print(ctx context.Context, command string, opts ...RequestOption) (interface{}, error) {
	return c.execute(ctx, MethodGet, command, nil, opts...)
}

// Add creates a new record in RouterOS via PUT request.
// The payload is a JSON-encoded map of field values.
// Returns the created record including its ".id" field.
//
// Example:
//
//	payload, _ := json.Marshal(map[string]string{
//	    "address": "10.0.0.1/24", "interface": "ether1",
//	})
//	result, err := client.Add(ctx, "ip/address", payload)
func (c *Client) Add(ctx context.Context, command string, payload []byte, opts ...RequestOption) (interface{}, error) {
	return c.execute(ctx, MethodPut, command, payload, opts...)
}

// Set updates an existing record in RouterOS via PATCH request.
// The command should include the record ID (e.g., "ip/address/*1").
//
// Example:
//
//	payload, _ := json.Marshal(map[string]string{"comment": "Updated"})
//	_, err := client.Set(ctx, "ip/address/*1", payload)
func (c *Client) Set(ctx context.Context, command string, payload []byte, opts ...RequestOption) (interface{}, error) {
	return c.execute(ctx, MethodPatch, command, payload, opts...)
}

// Remove deletes a record from RouterOS via DELETE request.
// The command should include the record ID (e.g., "ip/address/*1").
// Returns (nil, nil) on success because RouterOS responds with 204 No Content.
//
// Example:
//
//	_, err := client.Remove(ctx, "ip/address/*1")
func (c *Client) Remove(ctx context.Context, command string, opts ...RequestOption) (interface{}, error) {
	return c.execute(ctx, MethodDelete, command, nil, opts...)
}

// Run executes an arbitrary RouterOS command via POST request.
// Use WithProplist and WithQuery for complex filtering (they are merged into the payload).
//
// Example:
//
//	result, err := client.Run(ctx, "interface/print", nil,
//	    rest.WithProplist("name", "type"),
//	    rest.WithQuery("type=ether", "type=vlan", "#|"),
//	)
func (c *Client) Run(ctx context.Context, command string, payload []byte, opts ...RequestOption) (interface{}, error) {
	return c.execute(ctx, MethodPost, command, payload, opts...)
}

// Decode converts a REST API response (interface{}) into a typed struct or slice.
// This avoids the manual JSON re-encode/decode pattern when working with responses.
//
// The function marshals the source to JSON, then unmarshals into the destination.
// The destination must be a pointer to the target type.
//
// Example:
//
//	type IPAddress struct {
//	    ID        string `json:".id"`
//	    Address   string `json:"address"`
//	    Interface string `json:"interface"`
//	}
//
//	result, err := client.Print(ctx, "ip/address")
//	var addresses []IPAddress
//	err = rest.Decode(result, &addresses)
func Decode(src, dst interface{}) error {
	// Marshal the untyped response to JSON bytes.
	b, err := json.Marshal(src)
	if err != nil {
		return fmt.Errorf("rest: encode response: %w", err)
	}
	// Unmarshal the JSON bytes into the caller's typed destination.
	if err := json.Unmarshal(b, dst); err != nil {
		return fmt.Errorf("rest: decode response: %w", err)
	}
	return nil
}
