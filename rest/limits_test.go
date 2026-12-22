package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClient_DefaultLimits(t *testing.T) {
	client := NewClient("192.0.2.1", "admin", "password")
	assert.Equal(t, 90*time.Second, client.httpClient.Timeout)
	assert.Equal(t, int64(64<<20), client.maxResponseSize)

	assert.Zero(t, NewClient("192.0.2.1", "admin", "password", WithTimeout(0)).httpClient.Timeout)
}

func TestClient_ServerNeverAnswers(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) }) // runs before server.Close

	client := NewClient(server.URL, "admin", "password", WithTimeout(50*time.Millisecond))
	_, err := client.Print(context.Background(), "ip/address")
	require.ErrorContains(t, err, "Client.Timeout")
}

func rawClient(t *testing.T, status int, body string, opts ...ClientOption) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL, "admin", "password", opts...)
}

func TestClient_MaxResponseSize(t *testing.T) {
	const body = `{"a":"bcde"}` // 12 bytes
	tests := []struct {
		name   string
		body   string
		limit  int64
		tooBig bool
	}{
		{"at the limit", body, 12, false},
		{"over the limit", body, 11, true},
		{"value fits, padding does not", body + strings.Repeat(" ", 100), 50, true},
		{"no limit", body, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := rawClient(t, http.StatusOK, tt.body, WithMaxResponseSize(tt.limit))
			result, err := client.Print(context.Background(), "ip/address")
			if tt.tooBig {
				require.ErrorIs(t, err, ErrResponseTooLarge)
				assert.Nil(t, result)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"a": "bcde"}, result)
		})
	}
}

func TestClient_MaxResponseSizeErrorBody(t *testing.T) {
	client := rawClient(t, http.StatusInternalServerError, strings.Repeat("secret", 10), WithMaxResponseSize(10))
	_, err := client.Print(context.Background(), "ip/address")

	require.ErrorIs(t, err, ErrResponseTooLarge)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode)
	assert.NotContains(t, apiErr.Message, "secret")
}

func TestClient_EmptySuccessBody(t *testing.T) {
	client := rawClient(t, http.StatusOK, "")
	result, err := client.Run(context.Background(), "system/reboot", nil)
	require.NoError(t, err)
	assert.Nil(t, result)
}

type endlessBody struct{ read int }

func (b *endlessBody) Read(p []byte) (int, error) { b.read += len(p); return len(p), nil }
func (b *endlessBody) Close() error               { return nil }

func TestCloseResponseBody_BoundedDrain(t *testing.T) {
	body := &endlessBody{}
	closeResponseBody(body)
	assert.Equal(t, maxDrain, body.read)
}
