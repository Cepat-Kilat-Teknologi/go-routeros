package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const proxyChildEnv = "REST_PROXY_TEST_CHILD"

// http.ProxyFromEnvironment reads the environment once per process, so the
// requests run in a child test process that starts with HTTP_PROXY set.
func TestClient_PlainHTTPIgnoresProxyEnvironment(t *testing.T) {
	if host := os.Getenv(proxyChildEnv); host != "" {
		for _, fallback := range []bool{false, true} {
			client := NewClient(host, "admin", "password", WithHTTPFallback(fallback))
			_, _ = client.Print(context.Background(), "ip/address")
		}
		return
	}

	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		proxied.Add(1)
	}))
	defer proxy.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestClient_PlainHTTPIgnoresProxyEnvironment$")
	cmd.Env = append(os.Environ(),
		proxyChildEnv+"=http://router.invalid",
		"HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=")
	out, err := cmd.CombinedOutput()

	require.NoError(t, err, string(out))
	assert.Zero(t, proxied.Load(), "the proxy received a request with Basic auth")
}

func TestNewTransport_ProxiesHTTPSOnly(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })

	base := original.(*http.Transport).Clone()
	base.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.invalid:3128"})
	http.DefaultTransport = base
	transport := newTransport(false, 0)

	proxyFor := func(rawURL string) *url.URL {
		req, err := http.NewRequest(http.MethodGet, rawURL, http.NoBody)
		require.NoError(t, err)
		proxy, err := transport.Proxy(req)
		require.NoError(t, err)
		return proxy
	}
	assert.Nil(t, proxyFor("http://router.invalid/rest/ip/address"))
	assert.Equal(t, "proxy.invalid:3128", proxyFor("https://router.invalid/rest/ip/address").Host)

	base.Proxy = nil
	assert.Nil(t, newTransport(false, 0).Proxy)
}
