// rest/client_test.go
package rest

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClient_Defaults(t *testing.T) {
	c := NewClient("192.168.88.1", "admin", "")
	assert.Equal(t, "192.168.88.1", c.host)
	assert.Equal(t, "admin", c.username)
	assert.Equal(t, "", c.password)
	assert.False(t, c.insecureSkipVerify)
	assert.NotNil(t, c.httpClient)
}

func TestNewClient_WithInsecureSkipVerify(t *testing.T) {
	c := NewClient("192.168.88.1", "admin", "", WithInsecureSkipVerify(true))
	assert.True(t, c.insecureSkipVerify)
}

func TestNewClient_WithTimeout(t *testing.T) {
	c := NewClient("192.168.88.1", "admin", "", WithTimeout(30*time.Second))
	assert.Equal(t, 30*time.Second, c.timeout)
}

func TestNewClient_WithHTTPClient(t *testing.T) {
	custom := &http.Client{Timeout: 10 * time.Second}
	c := NewClient("192.168.88.1", "admin", "", WithHTTPClient(custom))
	assert.Equal(t, custom, c.httpClient)
}

func TestClient_buildURL(t *testing.T) {
	c := NewClient("192.168.88.1", "admin", "")
	url := c.buildURL("ip/address", nil)
	assert.Equal(t, "http://192.168.88.1/rest/ip/address", url)
}

func TestClient_buildURL_WithHTTPS(t *testing.T) {
	c := NewClient("https://192.168.88.1", "admin", "")
	url := c.buildURL("ip/address", nil)
	assert.Equal(t, "https://192.168.88.1/rest/ip/address", url)
}

func TestClient_buildURL_WithFilter(t *testing.T) {
	c := NewClient("192.168.88.1", "admin", "")
	opts := &requestOptions{
		proplist: []string{"address", "interface"},
		filter:   map[string]string{"dynamic": "true"},
	}
	url := c.buildURL("ip/address", opts)
	assert.Contains(t, url, ".proplist=address%2Cinterface")
	assert.Contains(t, url, "dynamic=true")
}

// newTestServer starts an HTTP server that stands in for the router's REST
// API.
func newTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(handler)
}

// jsonHandler replies to every request with statusCode and body as JSON.
func jsonHandler(statusCode int, body interface{}) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		json.NewEncoder(w).Encode(body)
	}
}

func TestClient_Auth(t *testing.T) {
	server := newTestServer(t, jsonHandler(200, map[string]string{
		"board-name": "hAP ac2",
		"platform":   "MikroTik",
		"version":    "7.14.3",
	}))
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	result, err := c.Auth(context.Background())

	require.NoError(t, err)
	data := result.(map[string]interface{})
	assert.Equal(t, "MikroTik", data["platform"])
}

func TestClient_Print(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Contains(t, r.URL.Path, "/rest/ip/address")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]map[string]string{
			{"address": "10.0.0.1/24", ".id": "*1"},
		})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	result, err := c.Print(context.Background(), "ip/address")
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestClient_Print_WithProplist(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "address,interface", r.URL.Query().Get(".proplist"))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]map[string]string{})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	_, err := c.Print(context.Background(), "ip/address",
		WithProplist("address", "interface"),
	)
	require.NoError(t, err)
}

func TestClient_Print_WithFilter(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "true", r.URL.Query().Get("dynamic"))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]map[string]string{})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	_, err := c.Print(context.Background(), "ip/address",
		WithFilter(map[string]string{"dynamic": "true"}),
	)
	require.NoError(t, err)
}

func TestClient_Add(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "PUT", r.Method)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{".id": "*1"})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	payload, _ := json.Marshal(map[string]string{
		"address":   "10.0.0.1/24",
		"interface": "ether1",
	})
	result, err := c.Add(context.Background(), "ip/address", payload)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestClient_Set(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "PATCH", r.Method)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{".id": "*1"})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	payload, _ := json.Marshal(map[string]string{"comment": "updated"})
	result, err := c.Set(context.Background(), "ip/address/*1", payload)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestClient_Remove(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "DELETE", r.Method)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.Write([]byte("{}"))
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	_, err := c.Remove(context.Background(), "ip/address/*1")
	require.NoError(t, err)
}

func TestClient_Remove_NoContent(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "DELETE", r.Method)
		w.WriteHeader(http.StatusNoContent)
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	result, err := c.Remove(context.Background(), "ip/address/*1")
	require.NoError(t, err)
	assert.Nil(t, result)
}

func TestClient_Run(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)

		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]map[string]string{{"name": "ether1"}})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	payload, _ := json.Marshal(map[string]string{".proplist": "name"})
	result, err := c.Run(context.Background(), "interface/print", payload)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestClient_Run_WithProplistAndQuery(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)

		assert.NotNil(t, body[".proplist"])
		assert.NotNil(t, body[".query"])

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]map[string]string{})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	_, err := c.Run(context.Background(), "interface/print", nil,
		WithProplist("name", "type"),
		WithQuery("type=ether", "type=vlan", "#|"),
	)
	require.NoError(t, err)
}

func TestClient_ErrorResponse(t *testing.T) {
	server := newTestServer(t, jsonHandler(404, map[string]interface{}{
		"error":   404,
		"message": "Not Found",
		"detail":  "no such command",
	}))
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	_, err := c.Print(context.Background(), "nonexistent/path")

	require.Error(t, err)
	apiErr, ok := err.(*APIError)
	require.True(t, ok)
	assert.Equal(t, 404, apiErr.StatusCode)
	assert.Equal(t, "no such command", apiErr.Detail)
}

func TestClient_BasicAuth(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		assert.True(t, ok)
		assert.Equal(t, "admin", user)
		assert.Equal(t, "secret", pass)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "secret")
	_, err := c.Auth(context.Background())
	require.NoError(t, err)
}

func TestClient_Execute_PostWithInvalidJSONPayload(t *testing.T) {
	server := newTestServer(t, jsonHandler(200, map[string]string{"ok": "true"}))
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	// Run uses POST; pass invalid JSON payload with a proplist option to trigger mergePayloadWithOptions error
	_, err := c.Run(context.Background(), "test/command", []byte("not-valid-json"),
		WithProplist("name"),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to build request payload")
}

func TestClient_Execute_PutMethod(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "PUT", r.Method)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	payload, _ := json.Marshal(map[string]string{"key": "value"})
	result, err := c.Add(context.Background(), "test/command", payload)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestClient_Execute_PatchMethod(t *testing.T) {
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "PATCH", r.Method)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	defer server.Close()

	c := NewClient(server.URL, "admin", "")
	payload, _ := json.Marshal(map[string]string{"key": "value"})
	result, err := c.Set(context.Background(), "test/command", payload)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestClient_Execute_CreateRequestError(t *testing.T) {
	// Use an invalid HTTP method to trigger createRequest error path
	c := NewClient("http://127.0.0.1", "admin", "")
	_, err := c.execute(context.Background(), "INVALID METHOD", "test", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "request creation failed")
}

func TestClient_Execute_SendRequestError(t *testing.T) {
	// Point to a server that is not running to trigger sendRequest error
	c := NewClient("http://127.0.0.1:1", "admin", "")
	_, err := c.execute(context.Background(), MethodGet, "test", nil)
	require.Error(t, err)
}

func TestDecode_Struct(t *testing.T) {
	src := map[string]interface{}{
		"address":   "10.0.0.1/24",
		"interface": "ether1",
	}
	var dst struct {
		Address   string `json:"address"`
		Interface string `json:"interface"`
	}
	err := Decode(src, &dst)
	require.NoError(t, err)
	assert.Equal(t, "10.0.0.1/24", dst.Address)
	assert.Equal(t, "ether1", dst.Interface)
}

func TestDecode_Slice(t *testing.T) {
	src := []interface{}{
		map[string]interface{}{"name": "ether1"},
		map[string]interface{}{"name": "ether2"},
	}
	var dst []struct {
		Name string `json:"name"`
	}
	err := Decode(src, &dst)
	require.NoError(t, err)
	assert.Len(t, dst, 2)
	assert.Equal(t, "ether1", dst[0].Name)
}

func TestDecode_Nil(t *testing.T) {
	var dst struct{}
	err := Decode(nil, &dst)
	require.NoError(t, err)
}

func TestDecode_InvalidDst(t *testing.T) {
	src := map[string]interface{}{"key": "value"}
	// Decode into a non-pointer to trigger unmarshal error
	var dst int
	err := Decode(src, &dst)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rest: decode response")
}

func TestDecode_MarshalError(t *testing.T) {
	// channels cannot be marshaled to JSON
	src := make(chan int)
	var dst struct{}
	err := Decode(src, &dst)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rest: encode response")
}

func TestClient_cleanHost(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"https://192.168.88.1", "192.168.88.1"},
		{"http://192.168.88.1", "192.168.88.1"},
		{"HTTPS://192.168.88.1/", "192.168.88.1"},
		{"192.168.88.1", "192.168.88.1"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.expected, cleanHost(tt.input))
		})
	}
}

func TestNewClient_HTTPFallback(t *testing.T) {
	assert.False(t, NewClient("https://192.168.88.1", "admin", "").httpFallback, "off by default")
	assert.True(t, NewClient("https://192.168.88.1", "admin", "", WithHTTPFallback(true)).httpFallback)
}

// handshakeFailServer answers a TLS ClientHello with a fatal
// handshake_failure alert, the way a router does when www-ssl has no usable
// certificate, and answers plain HTTP requests with a JSON body. It counts
// the plain HTTP requests it serves.
func handshakeFailServer(t *testing.T) (addr string, plainRequests *atomic.Int32, lastBody *atomic.Value) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	plainRequests = &atomic.Int32{}
	lastBody = &atomic.Value{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				first, err := br.Peek(1)
				if err != nil {
					return
				}
				if first[0] == 0x16 { // TLS handshake record
					// Alert record: fatal (2), handshake_failure (40).
					_, _ = conn.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
					return
				}
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				b, _ := io.ReadAll(req.Body)
				lastBody.Store(string(b))
				plainRequests.Add(1)
				body := `{"via":"http"}`
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n"+
					"Content-Length: 14\r\nConnection: close\r\n\r\n"+body)
			}(conn)
		}
	}()
	return ln.Addr().String(), plainRequests, lastBody
}

func TestClient_HandshakeFailure_NoFallbackByDefault(t *testing.T) {
	addr, plain, _ := handshakeFailServer(t)
	c := NewClient("https://"+addr, "admin", "secret")

	_, err := c.Print(context.Background(), "system/resource")
	require.Error(t, err)
	assert.Contains(t, err.Error(), tlsHandshakeFailure)
	assert.Zero(t, plain.Load(), "nothing may be sent over plain HTTP")
}

func TestClient_HandshakeFailure_WithHTTPFallback(t *testing.T) {
	addr, plain, body := handshakeFailServer(t)
	c := NewClient("https://"+addr, "admin", "secret", WithHTTPFallback(true))

	result, err := c.Print(context.Background(), "system/resource")
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"via": "http"}, result)
	assert.Equal(t, int32(1), plain.Load())

	// A request with a body arrives whole after the retry.
	_, err = c.Add(context.Background(), "ip/address", []byte(`{"address":"10.0.0.1/24"}`))
	require.NoError(t, err)
	assert.Equal(t, `{"address":"10.0.0.1/24"}`, body.Load())
}

// countingServer counts the connections opened and the requests received.
func countingServer(t *testing.T, useTLS bool, handler http.HandlerFunc) (server *httptest.Server, conns, requests *atomic.Int32) {
	t.Helper()
	conns, requests = &atomic.Int32{}, &atomic.Int32{}
	server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler(w, r)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	if useTLS {
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server, conns, requests
}

func TestClient_ReusesConnection(t *testing.T) {
	server, conns, requests := countingServer(t, true, jsonHandler(200, map[string]string{"ok": "true"}))
	c := NewClient(server.URL, "admin", "secret", WithInsecureSkipVerify(true))

	for range 20 {
		_, err := c.Print(context.Background(), "ip/address")
		require.NoError(t, err)
	}
	assert.Equal(t, int32(20), requests.Load())
	assert.Equal(t, int32(1), conns.Load())
}

func redirectTo(target string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+r.URL.Path, http.StatusTemporaryRedirect)
	}
}

func TestClient_RefusesHTTPSToHTTPRedirect(t *testing.T) {
	plain, _, plainRequests := countingServer(t, false, jsonHandler(200, "leaked"))
	secure, _, _ := countingServer(t, true, redirectTo(plain.URL))
	c := NewClient(secure.URL, "admin", "secret", WithInsecureSkipVerify(true))

	_, err := c.Run(context.Background(), "ping", []byte(`{"address":"10.0.0.1"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect from https to http")
	assert.Zero(t, plainRequests.Load())
}

func TestClient_FollowsSecureRedirect(t *testing.T) {
	target, _, _ := countingServer(t, true, jsonHandler(200, "ok"))
	// httptest TLS servers share one certificate and listen on 127.0.0.1.
	secure, _, _ := countingServer(t, true, redirectTo(target.URL))
	c := NewClient(secure.URL, "admin", "secret", WithInsecureSkipVerify(true))

	result, err := c.Print(context.Background(), "ip/address")
	require.NoError(t, err)
	assert.Equal(t, "ok", result)
}

func TestClient_StopsRedirectLoop(t *testing.T) {
	server, _, requests := countingServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path, http.StatusTemporaryRedirect)
	})
	_, err := NewClient(server.URL, "admin", "").Print(context.Background(), "ip/address")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stopped after 10 redirects")
	assert.Equal(t, int32(10), requests.Load())
}

func TestClient_RejectsUnsafeCommand(t *testing.T) {
	server, _, requests := countingServer(t, false, jsonHandler(200, "ok"))
	c := NewClient(server.URL, "admin", "")

	for _, command := range []string{
		"ip/address?dynamic=true", "ip/address#x", "ip/%2e%2e/user", "ip/../user", "..", "ip/address/..",
	} {
		_, err := c.Remove(context.Background(), command)
		require.Error(t, err, command)
		assert.Contains(t, err.Error(), "invalid command", command)
	}
	assert.Zero(t, requests.Load())

	for _, command := range []string{"ip/address/*1", "interface/ether1..2", "system/resource"} {
		_, err := c.Print(context.Background(), command)
		require.NoError(t, err, command)
	}
}

func TestClient_RejectsUnsupportedOption(t *testing.T) {
	server, _, requests := countingServer(t, false, jsonHandler(200, "ok"))
	c := NewClient(server.URL, "admin", "")
	ctx := context.Background()
	proplist := WithProplist("name")
	query := WithQuery("type=ether")
	filter := WithFilter(map[string]string{"dynamic": "true"})

	calls := map[string]func() (interface{}, error){
		"Print query":     func() (interface{}, error) { return c.Print(ctx, "a", query) },
		"Run filter":      func() (interface{}, error) { return c.Run(ctx, "a", nil, filter) },
		"Add proplist":    func() (interface{}, error) { return c.Add(ctx, "a", nil, proplist) },
		"Add query":       func() (interface{}, error) { return c.Add(ctx, "a", nil, query) },
		"Set filter":      func() (interface{}, error) { return c.Set(ctx, "a/*1", nil, filter) },
		"Remove filter":   func() (interface{}, error) { return c.Remove(ctx, "a/*1", filter) },
		"Remove query":    func() (interface{}, error) { return c.Remove(ctx, "a/*1", query) },
		"Remove proplist": func() (interface{}, error) { return c.Remove(ctx, "a/*1", proplist) },
	}
	for name, call := range calls {
		_, err := call()
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "not supported", name)
	}
	assert.Zero(t, requests.Load())

	// An option that carries nothing drops nothing.
	_, err := c.Remove(ctx, "a/*1", WithProplist(), WithQuery(), WithFilter(nil))
	require.NoError(t, err)
}

func TestClient_HostSchemeParsing(t *testing.T) {
	tests := map[string]string{
		"HTTPS://10.0.0.1":     "https://10.0.0.1/rest/ip",
		"Http://10.0.0.1":      "http://10.0.0.1/rest/ip",
		"httpsgw.local":        "http://httpsgw.local/rest/ip",
		"https://10.0.0.1/":    "https://10.0.0.1/rest/ip",
		"10.0.0.1/":            "http://10.0.0.1/rest/ip",
		"https://gw/router-1/": "https://gw/router-1/rest/ip",
	}
	for host, want := range tests {
		assert.Equal(t, want, NewClient(host, "", "").buildURL("ip", nil), host)
	}
}

func TestClient_ZeroValueReturnsError(t *testing.T) {
	var client Client

	_, err := client.Print(context.Background(), "ip/address")

	assert.ErrorContains(t, err, "no Host in request URL")
}

func TestClient_ReusesConnectionAcrossClients(t *testing.T) {
	for _, useTLS := range []bool{false, true} {
		server, conns, requests := countingServer(t, useTLS, jsonHandler(200, map[string]string{"ok": "true"}))

		for range 10 {
			c := NewClient(server.URL, "admin", "secret", WithInsecureSkipVerify(true))
			_, err := c.Print(context.Background(), "ip/address")
			require.NoError(t, err)
		}
		assert.Equal(t, int32(10), requests.Load())
		assert.Equal(t, int32(1), conns.Load(), "tls=%v", useTLS)
	}
}

func TestClient_PlainHTTPIgnoresReplacedDefaultTransport(t *testing.T) {
	server, _, _ := countingServer(t, false, jsonHandler(200, map[string]string{"ok": "true"}))
	c := NewClient(server.URL, "admin", "secret")

	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	var wrapped atomic.Int32
	http.DefaultTransport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		wrapped.Add(1)
		return original.RoundTrip(r)
	})

	_, err := c.Print(context.Background(), "ip/address")

	require.NoError(t, err)
	assert.Zero(t, wrapped.Load())
}

func TestClient_RawNames(t *testing.T) {
	var path string
	server, _, requests := countingServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		jsonHandler(200, map[string]string{"ok": "true"})(w, r)
	})
	c := NewClient(server.URL, "admin", "secret")

	for _, name := range []string{"my if", "lan:1 [a]", "kantor-é", "*1A"} {
		_, err := c.Print(context.Background(), "interface/"+name)

		require.NoError(t, err, name)
		assert.Equal(t, "/rest/interface/"+name, path)
	}

	assert.Equal(t, int32(4), requests.Load())
}
