package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// nulDetail is all a caller is told of a request that carries a NUL.
const nulDetail = "the request carries a NUL character, which no value of the API may hold"

// refuseUnkept answers 400 to a request whose path, query or JSON body holds a
// NUL character, before the request is routed, authenticated or audited, as
// the HTTP server itself refuses a malformed request. No value of the API
// holds one, PostgreSQL text cannot store one, and a stored one would cut
// text short where SQLite's functions read it.
//
// A JSON body can carry a NUL only escaped, as \u0000, so it is decoded only
// when that sequence appears in it. A body that is not JSON, or does not
// decode, is passed on unchanged for the validator to judge, unless the hub
// would then read another text than was sent (lossyBody).
func refuseUnkept(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.ContainsRune(r.URL.Path, 0) || queryHasNUL(r) {
			WriteProblem(w, http.StatusBadRequest, nulDetail)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			b, err := io.ReadAll(r.Body)
			if err == nil && bytes.Contains(b, []byte(`\u0000`)) && jsonHasNUL(b) {
				WriteProblem(w, http.StatusBadRequest, nulDetail)
				return
			}
			if err == nil && len(b) > 0 {
				if why := lossyBody(b); why != "" {
					WriteProblem(w, http.StatusBadRequest, why)
					return
				}
			}
			// The next reader sees the same bytes and, after them, the same
			// error (a body over the limit stays one).
			var rest io.Reader = bytes.NewReader(b)
			if err != nil {
				rest = io.MultiReader(rest, errReader{err})
			}
			r.Body = readCloser{Reader: rest, Closer: r.Body}
		}
		next.ServeHTTP(w, r)
	})
}

func queryHasNUL(r *http.Request) bool {
	if !strings.Contains(r.URL.RawQuery, "%00") && !strings.ContainsRune(r.URL.RawQuery, 0) {
		return false
	}
	for k, vs := range r.URL.Query() {
		if strings.ContainsRune(k, 0) {
			return true
		}
		for _, v := range vs {
			if strings.ContainsRune(v, 0) {
				return true
			}
		}
	}
	return false
}

// jsonHasNUL reports whether a key or a string of the JSON document holds a
// NUL. A document that does not decode is reported as without one.
func jsonHasNUL(b []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return false
	}
	return valueHasNUL(v)
}

func valueHasNUL(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.ContainsRune(v, 0)
	case []any:
		for _, e := range v {
			if valueHasNUL(e) {
				return true
			}
		}
	case map[string]any:
		for k, e := range v {
			if strings.ContainsRune(k, 0) || valueHasNUL(e) {
				return true
			}
		}
	}
	return false
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

type readCloser struct {
	io.Reader
	io.Closer
}
