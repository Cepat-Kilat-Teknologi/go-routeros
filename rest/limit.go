package rest

import (
	"errors"
	"fmt"
	"io"
	"net/http"
)

// ErrResponseTooLarge reports a response body over the limit set by
// [WithMaxResponseSize].
var ErrResponseTooLarge = errors.New("rest: response body exceeds the size limit")

// limitedBody reports a body over the limit as [ErrResponseTooLarge].
type limitedBody struct{ io.ReadCloser }

func limitBody(body io.ReadCloser, limit int64) io.ReadCloser {
	return limitedBody{http.MaxBytesReader(nil, body, limit)}
}

func (b limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		err = fmt.Errorf("%w of %d bytes", ErrResponseTooLarge, tooLarge.Limit)
	}
	return n, err
}
