package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// holdingServer keeps every request open until release is called, and counts
// the requests it holds.
func holdingServer(t *testing.T) (url string, held *atomic.Int64, release func()) {
	t.Helper()
	held = &atomic.Int64{}
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		held.Add(1)
		<-gate
		w.WriteHeader(http.StatusNoContent)
	}))
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(server.Close)
	t.Cleanup(release)
	return server.URL, held, release
}

func TestMaxConnsPerHost(t *testing.T) {
	const requests = 40
	tests := []struct {
		name    string
		options []ClientOption
		want    int64
	}{
		{"default", nil, 8},
		{"custom", []ClientOption{WithMaxConnsPerHost(3)}, 3},
		{"no limit", []ClientOption{WithMaxConnsPerHost(0)}, requests},
		{"negative is no limit", []ClientOption{WithMaxConnsPerHost(-1)}, requests},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url, held, release := holdingServer(t)

			var wg sync.WaitGroup
			for i := range requests {
				// Two clients, because the limit belongs to the router.
				client := NewClient(url, "admin", "password", tt.options...)
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := client.Print(context.Background(), "system/identity")
					assert.NoError(t, err, "request %d", i)
				}()
			}

			require.Eventually(t, func() bool { return held.Load() == tt.want }, 10*time.Second, time.Millisecond)
			assert.Never(t, func() bool { return held.Load() > tt.want }, 200*time.Millisecond, 10*time.Millisecond)
			release()
			wg.Wait()
			assert.EqualValues(t, requests, held.Load())
		})
	}
}

func TestMaxConnsPerHostWaitEndsWithContext(t *testing.T) {
	url, held, release := holdingServer(t)
	client := NewClient(url, "admin", "password", WithMaxConnsPerHost(1))

	first := make(chan error, 1)
	go func() {
		_, err := client.Print(context.Background(), "system/identity")
		first <- err
	}()
	require.Eventually(t, func() bool { return held.Load() == 1 }, 10*time.Second, time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := client.Add(ctx, "ip/address", []byte(`{}`))
	require.ErrorIs(t, err, context.DeadlineExceeded)

	release()
	require.NoError(t, <-first)
	assert.EqualValues(t, 1, held.Load(), "the waiting request reached the router")
}
