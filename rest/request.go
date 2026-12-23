package rest

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// requestConfig stores the configuration for a single HTTP request.
// Used internally for TLS retry logic when a request needs to be replayed.
type requestConfig struct {
	URL      string // full URL including protocol, host, and path
	Method   string // HTTP method (GET, POST, PUT, PATCH, DELETE)
	Payload  []byte // request body as JSON bytes
	Username string // basic auth username
	Password string // basic auth password
}

// isValidHTTPMethod checks whether the given string is a supported HTTP method.
// Only GET, POST, PUT, PATCH, and DELETE are supported by the RouterOS REST API.
func isValidHTTPMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodPost ||
		method == http.MethodPut || method == http.MethodPatch ||
		method == http.MethodDelete
}

// parseURL parses a raw URL string into a *url.URL.
// Returns an error if the URL is invalid or contains control characters.
func parseURL(rawURL string) (*url.URL, error) {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse URL: %w", err)
	}
	return parsedURL, nil
}

// createRequestBody returns an io.Reader for the given payload.
// Returns nil if the payload is empty (no request body needed).
func createRequestBody(payload []byte) io.Reader {
	if len(payload) > 0 {
		return bytes.NewBuffer(payload)
	}
	return nil
}

// closeResponseBody drains and closes the response body, discarding any error.
// Draining lets the transport reuse the connection; a body with more than
// maxDrain bytes left costs more to read than a new connection.
func closeResponseBody(body io.ReadCloser) {
	_, _ = io.CopyN(io.Discard, body, maxDrain)
	_ = body.Close()
}

// sharedTransports holds one transport per transportKey, built on first use.
// Sharing them lets short-lived clients reuse connections, and makes the
// connection limit apply to a router rather than to one Client.
var sharedTransports sync.Map // transportKey -> *http.Transport

type transportKey struct {
	insecureSkipVerify bool
	maxConnsPerHost    int
}

func sharedTransport(insecureSkipVerify bool, maxConnsPerHost int) *http.Transport {
	key := transportKey{insecureSkipVerify, maxConnsPerHost}
	transport, ok := sharedTransports.Load(key)
	if !ok {
		transport, _ = sharedTransports.LoadOrStore(key, newTransport(insecureSkipVerify, maxConnsPerHost))
	}
	return transport.(*http.Transport)
}

// newTransport returns a copy of http.DefaultTransport with the given
// InsecureSkipVerify setting (for self-signed certificates) and connection
// limit. If DefaultTransport was replaced by another type, it starts from the
// same dial and idle timeouts as the standard one.
func newTransport(insecureSkipVerify bool, maxConnsPerHost int) *http.Transport {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: dialTimeout, KeepAlive: dialTimeout}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          maxIdleConns,
			IdleConnTimeout:       idleConnTimeout,
			TLSHandshakeTimeout:   tlsHandshakeTimeout,
			ExpectContinueTimeout: time.Second,
		}
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.InsecureSkipVerify = insecureSkipVerify
	transport.Proxy = httpsOnly(transport.Proxy)
	transport.MaxConnsPerHost = maxConnsPerHost
	if maxConnsPerHost > 0 {
		// Keep the connections of one burst for the next.
		transport.MaxIdleConnsPerHost = maxConnsPerHost
	}
	return transport
}

// httpsOnly limits proxy to https requests. A plain HTTP request through a
// proxy would hand it the password; an https request is tunneled.
func httpsOnly(proxy func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	if proxy == nil {
		return nil
	}
	return func(request *http.Request) (*url.URL, error) {
		if request.URL.Scheme != httpsProtocol {
			return nil, nil
		}
		return proxy(request)
	}
}

// createHTTPClient creates the client's http.Client, which uses a shared
// transport and refuses redirects from https to http.
func createHTTPClient(insecureSkipVerify bool, maxConnsPerHost int, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport:     sharedTransport(insecureSkipVerify, maxConnsPerHost),
		Timeout:       timeout,
		CheckRedirect: checkRedirect,
	}
}

// checkRedirect stops a redirect from https to http, which would send the
// credentials and the request body unencrypted.
func checkRedirect(request *http.Request, via []*http.Request) error {
	if via[len(via)-1].URL.Scheme == httpsProtocol && request.URL.Scheme != httpsProtocol {
		return errors.New("rest: refusing redirect from https to http")
	}
	if len(via) >= maxRedirects {
		return fmt.Errorf("rest: stopped after %d redirects", maxRedirects)
	}
	return nil
}

// decodeJSONBody reads and decodes a JSON response body into an interface{}.
// The result can be a map (single object) or slice (array of objects), or nil
// for an empty body. The whole body is read first, so the size limit also
// covers bytes after the JSON value.
func decodeJSONBody(body io.ReadCloser) (interface{}, error) {
	data, err := io.ReadAll(body)
	if err != nil || len(data) == 0 {
		return nil, err
	}
	var responseData interface{}
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&responseData); err != nil {
		return nil, err
	}
	return responseData, nil
}

// setRequestAuth sets HTTP Basic Authentication on the request.
// Only sets auth if at least one of username or password is non-empty.
func setRequestAuth(request *http.Request, username, password string) {
	if username != "" || password != "" {
		request.SetBasicAuth(username, password)
	}
}

// setRequestContentType sets the Content-Type header to application/json.
// All RouterOS REST API requests use JSON encoding.
func setRequestContentType(request *http.Request) {
	request.Header.Set("Content-Type", "application/json")
}

// newHTTPRequest creates a fully configured HTTP request with context,
// authentication, and content type headers.
func newHTTPRequest(ctx context.Context, method, rawURL string, body io.Reader, username, password string) (
	*http.Request, error,
) {
	// Create the request with context for cancellation support.
	request, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	// Apply basic auth and JSON content type.
	setRequestAuth(request, username, password)
	setRequestContentType(request)
	return request, nil
}

// createRequest validates the URL and method, then builds an HTTP request.
// This is the main entry point for constructing requests with full validation.
func createRequest(
	ctx context.Context, method, rawURL string, body io.Reader, username, password string,
) (*http.Request, error) {
	// Parse and validate the URL.
	parsedURL, err := parseURL(rawURL)
	if err != nil {
		return nil, fmt.Errorf("createRequest: error parsing URL: %v", err)
	}
	// Validate the HTTP method.
	if !isValidHTTPMethod(method) {
		return nil, fmt.Errorf("createRequest: invalid HTTP method: %s", method)
	}
	return newHTTPRequest(ctx, method, parsedURL.String(), body, username, password)
}

// retryTLSErrorRequest retries a failed HTTPS request over plain HTTP.
// This handles routers where HTTPS is not properly configured — the client
// falls back to HTTP automatically instead of failing.
func retryTLSErrorRequest(httpClient *http.Client, request *http.Request, config requestConfig) (
	*http.Response, error,
) {
	// Replace https:// with http:// in the URL.
	config.URL = replaceProtocol(config.URL, httpsProtocol, httpProtocol)
	request.URL, _ = parseURL(config.URL)
	return httpClient.Do(request)
}

// sendRequest executes the HTTP request. If fallback is true and an HTTPS
// request fails with a TLS handshake error, the request is retried over plain
// HTTP; otherwise the error is returned.
func sendRequest(httpClient *http.Client, request *http.Request, config requestConfig, fallback bool) (*http.Response, error) {
	response, err := httpClient.Do(request)
	if err != nil && fallback && shouldRetryTLSErrorRequest(err, request.URL.Scheme) {
		return retryTLSErrorRequest(httpClient, request, config)
	}
	return response, err
}
