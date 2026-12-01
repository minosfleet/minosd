package auth

import (
	"mime"
	"net/http"

	"github.com/minosfleet/minosd/internal/api/httpapi"
)

// CrossSiteProtection refuses requests that a page of another site makes a
// browser send: a request with a method that changes something (anything but
// GET, HEAD and OPTIONS) whose Sec-Fetch-Site header says it is not from this
// origin, or, for a browser without that header, whose Origin is not this
// host. This is what protects a session cookie against cross-site request
// forgery; a program, which sends neither header, is not affected.
//
// It follows that no GET of the hub changes anything a person did not ask
// for: sign-in starts with a GET, and its callback is bound to the browser
// by the state in its cookie.
func CrossSiteProtection(next http.Handler) http.Handler {
	p := http.NewCrossOriginProtection()
	p.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpapi.WriteProblem(w, http.StatusForbidden, "cross-site requests are refused")
	}))
	return p.Handler(next)
}

// JSONBodiesOnly refuses, with 415, a request with a method that changes
// something (anything but GET, HEAD and OPTIONS) that has a body which is not
// declared application/json. Every body the hub takes is JSON. A page of
// another site can make a browser send a text/plain or form body without
// asking first (a "simple" request), but never an application/json one, so
// this holds even where a browser sends no Sec-Fetch-Site or Origin, or where
// a sibling site under the same domain sends the cookie. A request without a
// body, such as a DELETE or a sign-out, may carry any Content-Type.
func JSONBodiesOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if r.ContentLength != 0 {
			// A length that is not known (-1) may be a body.
			media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || media != "application/json" {
				httpapi.WriteProblem(w, http.StatusUnsupportedMediaType, "a request body must be application/json")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
