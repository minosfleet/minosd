package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

// nulDetail is all a caller is told of a request that carries a NUL.
const nulDetail = "the request carries a NUL character, which no value of the API may hold"

// notTextDetail is the same of a path, a query or an Idempotency-Key that is
// not UTF-8.
const notTextDetail = "the request's path, query or Idempotency-Key is not UTF-8 text"

// refuseUnkept answers 400 to a request whose path, query or JSON body holds a
// NUL character, before the request is routed, authenticated or audited, as
// the HTTP server itself refuses a malformed request. No value of the API
// holds one, PostgreSQL text cannot store one, and a stored one would cut
// text short where SQLite's functions read it. A path, a query and an
// Idempotency-Key that are not UTF-8 are refused with it: PostgreSQL takes no
// such text either, and the hub would answer 500.
//
// A JSON body can carry a NUL only escaped, as \u0000, so it is decoded only
// when that sequence appears in it. A body that is not JSON, or does not
// decode, is passed on unchanged for the validator to judge, unless the hub
// would then read another text than was sent (lossyBody).
func refuseUnkept(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if why := unkeptText(r); why != "" {
			WriteProblem(w, http.StatusBadRequest, why)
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

// unkeptText says why the text of a request outside its body cannot be kept,
// or is empty. The HTTP server lets no NUL into a header.
func unkeptText(r *http.Request) string {
	texts := append([]string{r.URL.Path}, r.Header.Values("Idempotency-Key")...)
	if strings.Contains(r.URL.RawQuery, "%") || !utf8.ValidString(r.URL.RawQuery) || strings.ContainsRune(r.URL.RawQuery, 0) {
		for k, vs := range r.URL.Query() {
			texts = append(append(texts, k), vs...)
		}
	}
	for _, s := range texts {
		switch {
		case strings.ContainsRune(s, 0):
			return nulDetail
		case !utf8.ValidString(s):
			return notTextDetail
		}
	}
	return ""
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
