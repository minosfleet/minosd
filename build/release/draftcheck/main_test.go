//go:build devtool

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	const body = `[
	 {"tag_name":"v1.0.0","draft":false,"assets":[{"name":"attach.sh","state":"uploaded"}]},
	 {"tag_name":"v1.1.0","draft":true,"assets":[{"name":"checksums.txt","state":"uploaded"},{"name":"attach.sh","state":"starter"}]},
	 {"tag_name":"v1.2.0","draft":true,"assets":[{"name":"attach.sh","state":"uploaded"}]}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/releases" || r.Header.Get("Authorization") != "Bearer tk" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	for _, c := range []struct {
		tag, token, said string
	}{
		{"v1.2.0", "tk", ""},
		{"v1.1.0", "tk", "carries no attach.sh"},
		{"v1.0.0", "tk", "no draft release of v1.0.0"},
		{"v9.0.0", "tk", "no draft release"},
		{"v1.2.0", "bad", "answered 401"},
	} {
		err := run(srv.Client(), srv.URL, "o/r", c.token, c.tag, []string{"attach.sh"})
		if c.said == "" && err != nil || c.said != "" && (err == nil || !strings.Contains(err.Error(), c.said)) {
			t.Errorf("%s %s: %v, want %q", c.tag, c.token, err, c.said)
		}
	}
}
