// rest/protocol_test.go
package rest

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

// no-op.
func TestShouldRetryTLSErrorRequest_HTTP(t *testing.T) {
	err := errors.New("tls: handshake failure")
	assert.False(t, shouldRetryTLSErrorRequest(err, httpProtocol))
}

func TestShouldRetryTLSErrorRequest_HTTPS(t *testing.T) {
	err := errors.New("tls: handshake failure")
	assert.True(t, shouldRetryTLSErrorRequest(err, httpsProtocol))
}

func TestShouldRetryTLSErrorRequest_NonTLSError(t *testing.T) {
	err := errors.New("connection refused")
	assert.False(t, shouldRetryTLSErrorRequest(err, httpsProtocol))
}

func TestDetermineProtocolFromURL_HTTP(t *testing.T) {
	assert.Equal(t, httpProtocol, determineProtocolFromURL("http://example.com"))
}

func TestDetermineProtocolFromURL_HTTPS(t *testing.T) {
	assert.Equal(t, httpsProtocol, determineProtocolFromURL("https://example.com"))
}

func TestReplaceProtocol(t *testing.T) {
	result := replaceProtocol("http://example.com", httpProtocol, httpsProtocol)
	assert.Equal(t, "https://example.com", result)
}
