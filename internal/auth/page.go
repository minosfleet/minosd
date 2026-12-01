package auth

import (
	"html/template"
	"mime"
	"net/http"
	"strings"

	"github.com/minosfleet/minosd/internal/api/httpapi"
)

// SignedOutPath is the console's page that says the session on this hub has
// ended and the identity provider may still have the person signed in.
// Sign-out sends the browser there when it does not send it to the provider.
const SignedOutPath = "/signed-out"

// SignOutQuery is the query parameter of SignedOutPath that names how a
// browser's sign-out failed, with one of the fixed words below. Nothing else
// goes into that address: no detail of the failure, no identifier.
const SignOutQuery = "sign-out"

const (
	// SignOutNotEnded: the store could not end the session; it still works
	// and the cookie is kept.
	SignOutNotEnded = "not-ended"
	// SignOutNotRecorded: the session has ended and the cookie is removed;
	// the audit entry of the sign-out could not be written.
	SignOutNotRecorded = "not-recorded"
)

// pagePolicy is the content security policy of the pages below: nothing is
// loaded, nothing runs, and they are not framed.
const pagePolicy = "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var problemPage = template.Must(template.New("problem").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>{{.Title}} · minosd</title>
</head>
<body>
<main>
<h1>{{.Title}}</h1>
<p>{{.Detail}}</p>
<p><a href="/">Back to minosd</a></p>
</main>
</body>
</html>
`))

// wantsPage reports whether the request is a browser's navigation, which
// shows the answer as a page: its Accept names text/html. A program that
// asks for JSON or for anything gets problem details.
func wantsPage(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept"), ",") {
		if media, _, err := mime.ParseMediaType(strings.TrimSpace(part)); err == nil && media == "text/html" {
			return true
		}
	}
	return false
}

// writeProblem answers a failure of sign-in or its callback, and of a
// program's sign-out (a browser's goes to logoutFailed). These
// are reached by a top-level navigation of the browser, which would show
// problem details as raw text: a browser gets a short page with the same
// status and detail instead, and a program gets problem details as from the
// API. The detail is always one of this package's fixed sentences.
func writeProblem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	// The answer depends on Accept: a cache must not give one to the other.
	w.Header().Add("Vary", "Accept")
	if !wantsPage(r) {
		httpapi.WriteProblem(w, status, detail)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", pagePolicy)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	title := "Sign-in failed"
	if status == http.StatusServiceUnavailable {
		title = "Sign-in is not available"
	}
	_ = problemPage.Execute(w, struct{ Title, Detail string }{title, upperFirst(detail)})
}

// logoutFailed answers a sign-out that failed. A program gets problem
// details with the status, as from writeProblem. A browser came from the
// console's sign-out form, and is sent back to the console with 303 See
// Other, to SignedOutPath with the fixed word that names the failure: the
// console shows that state in its own card, with "Sign out" again when the
// session still works. The cookie has already been kept or removed by the
// caller, as the failure requires.
func logoutFailed(w http.ResponseWriter, r *http.Request, status int, detail, word string) {
	if !wantsPage(r) {
		writeProblem(w, r, status, detail)
		return
	}
	w.Header().Add("Vary", "Accept")
	http.Redirect(w, r, SignedOutPath+"?"+SignOutQuery+"="+word, http.StatusSeeOther)
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
