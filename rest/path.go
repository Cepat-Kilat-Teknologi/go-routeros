package rest

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// pathSafe holds the bytes, besides letters and digits, that stay unescaped in
// a command.
const pathSafe = "-_.~!$&'()*+,;=:@[]/"

var queryReplacer = strings.NewReplacer("+", "%20", "%2A", "*")

// escapeCommand returns command as an escaped URL path. Valid percent escapes
// are kept, except %2A, which the router does not decode and is sent as "*".
// A query, a fragment, an invalid escape and a ".." segment (also an encoded
// one) are errors, because they would change the meaning of the URL.
func escapeCommand(command string) (string, error) {
	decoded, err := url.PathUnescape(command)
	if err != nil || strings.ContainsAny(command, "?#") || slices.Contains(strings.Split(decoded, "/"), "..") {
		return "", fmt.Errorf("rest: invalid command %q: must not contain '?', '#', "+
			"an invalid percent escape or a \"..\" segment", command)
	}

	var escaped strings.Builder
	for i := 0; i < len(command); i++ {
		switch b := command[i]; {
		case b == '%':
			// PathUnescape has checked that two hex digits follow.
			if sequence := command[i : i+3]; strings.EqualFold(sequence, "%2A") {
				escaped.WriteByte('*')
			} else {
				escaped.WriteString(sequence)
			}
			i += 2
		case isPathSafe(b):
			escaped.WriteByte(b)
		default:
			fmt.Fprintf(&escaped, "%%%02X", b)
		}
	}
	return escaped.String(), nil
}

func isPathSafe(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' ||
		strings.IndexByte(pathSafe, b) >= 0
}
