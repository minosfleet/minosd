package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A page of another site can make a browser send a text/plain or form body
// without asking first, and never an application/json one: a request that
// changes something and has a body of another type, or may have one because
// its length is not told, does not reach the hub's handlers.
func TestABodyThatIsNotJSONIsRefusedAlsoWhenItsLengthIsNotTold(t *testing.T) {
	for _, c := range []struct {
		name, method, media string
		length              int64
		want                int
	}{
		{"JSON", http.MethodPost, "application/json", 2, http.StatusOK},
		{"JSON with a charset", http.MethodPost, "application/json; charset=utf-8", 2, http.StatusOK},
		{"JSON of a length not told", http.MethodPost, "application/json", -1, http.StatusOK},
		{"text", http.MethodPost, "text/plain", 2, http.StatusUnsupportedMediaType},
		{"text of a length not told", http.MethodPost, "text/plain", -1, http.StatusUnsupportedMediaType},
		{"a form of a length not told", http.MethodPut, "application/x-www-form-urlencoded", -1, http.StatusUnsupportedMediaType},
		{"no type, a length not told", http.MethodDelete, "", -1, http.StatusUnsupportedMediaType},
		{"no body", http.MethodDelete, "", 0, http.StatusOK},
		{"a read", http.MethodGet, "text/plain", -1, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			reached := false
			h := JSONBodiesOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
			r := httptest.NewRequest(c.method, "/api/v1alpha1/clusters", strings.NewReader("{}"))
			r.ContentLength = c.length
			if c.media != "" {
				r.Header.Set("Content-Type", c.media)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.want || reached != (c.want == http.StatusOK) {
				t.Errorf("%d, the handler reached: %v; want %d", w.Code, reached, c.want)
			}
		})
	}
}
