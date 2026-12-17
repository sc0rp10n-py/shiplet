package auth

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClearCookieDeletesIt(t *testing.T) {
	w := httptest.NewRecorder()
	(&Auth{secure: true}).clearCookie(w, "-setup")
	if got := w.Header().Get("Set-Cookie"); !strings.HasPrefix(got, "__Host-shiplet-setup=;") || !strings.Contains(got, "Max-Age=0") {
		t.Errorf("%q", got)
	}
}
