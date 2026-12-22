package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawURIClient returns a client and the request targets the server received.
func rawURIClient(t *testing.T) (client *Client, uris *[]string) {
	t.Helper()
	uris = &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*uris = append(*uris, r.RequestURI)
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL, "admin", "password"), uris
}

func TestClient_PathEncoding(t *testing.T) {
	tests := map[string]string{
		"ip/address/*1":     "/rest/ip/address/*1",
		"interface/a b*1":   "/rest/interface/a%20b*1",
		"interface/a%2Fb":   "/rest/interface/a%2Fb",
		"interface/%2A1":    "/rest/interface/*1",
		"interface/%2a1":    "/rest/interface/*1",
		"interface/my%20if": "/rest/interface/my%20if",
		"a%3Fb%23c":         "/rest/a%3Fb%23c",
		"100%25":            "/rest/100%25",
		"kantor-é":          "/rest/kantor-%C3%A9",
		"a\\\"b\n":          "/rest/a%5C%22b%0A",
		"lan:1 [a]":         "/rest/lan:1%20[a]",
		"ether1..2":         "/rest/ether1..2",
		"(a)!$&'+,=;@~-_.":  "/rest/(a)!$&'+,=;@~-_.",
	}
	for command, want := range tests {
		t.Run(command, func(t *testing.T) {
			client, uris := rawURIClient(t)
			_, err := client.Print(context.Background(), command)
			require.NoError(t, err)
			assert.Equal(t, []string{want}, *uris)
		})
	}
}

func TestClient_RejectsInvalidPath(t *testing.T) {
	for _, command := range []string{
		"ip/address?dynamic=true", "ip/address#x",
		"interface/%zz", "interface/100%", "interface/%2",
		"..", "ip/../user", "ip/%2e%2e/user", "ip/%2E./user",
		"ip%2F..%2Fuser", "ip/a%2f%2e%2e", "ip/..%2Fuser",
	} {
		t.Run(command, func(t *testing.T) {
			client, uris := rawURIClient(t)
			_, err := client.Print(context.Background(), command)
			require.ErrorContains(t, err, "invalid command")
			assert.Empty(t, *uris)
		})
	}
}

func TestClient_QueryEncoding(t *testing.T) {
	client, uris := rawURIClient(t)

	_, err := client.Print(context.Background(), "ip/address", WithFilter(map[string]string{".id": "*1"}))
	require.NoError(t, err)
	_, err = client.Print(context.Background(), "interface", WithFilter(map[string]string{"comment": "a b+c %2A&d"}))
	require.NoError(t, err)

	assert.Equal(t, []string{
		"/rest/ip/address?.id=*1",
		"/rest/interface?comment=a%20b%2Bc%20%252A%26d",
	}, *uris)
}
