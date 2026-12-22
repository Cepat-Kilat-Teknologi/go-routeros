package rest

import "strings"

// determineProtocolFromURL extracts the protocol scheme from a URL string.
// Returns "https" if the URL starts with "https://" in any case, otherwise
// returns "http".
// This is used to determine whether TLS should be used for the connection.
func determineProtocolFromURL(url string) string {
	if hasScheme(url, httpsProtocol) {
		return httpsProtocol
	}
	return httpProtocol
}

// hasScheme reports whether url starts with scheme followed by "://",
// ignoring case.
func hasScheme(url, scheme string) bool {
	prefix := scheme + schemeSeparator
	return len(url) >= len(prefix) && strings.EqualFold(url[:len(prefix)], prefix)
}

// replaceProtocol replaces the protocol scheme in a URL.
// Used by the TLS retry logic to convert "https://..." to "http://...".
func replaceProtocol(url, oldProtocol, newProtocol string) string {
	return strings.Replace(url, oldProtocol, newProtocol, 1)
}

// shouldRetryTLSErrorRequest checks if a failed request should be retried
// over plain HTTP due to a TLS handshake failure.
// Only retries if the error is a TLS handshake failure AND the original
// request was made over HTTPS. This prevents infinite retry loops.
func shouldRetryTLSErrorRequest(err error, protocol string) bool {
	return strings.Contains(err.Error(), tlsHandshakeFailure) && protocol == httpsProtocol
}
