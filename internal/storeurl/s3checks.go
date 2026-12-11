package storeurl

import (
	"net/http"
	"time"
)

// storeurl's own two S3 checks. They go when storeurl is replaced by core's
// S3 store (Joshua, 2026-11-03: move the S3 code into core and the operator
// drops its copy), which waits on core's credential chain on the release
// line.

// validRegion keeps a region name to what can safely become part of a host
// name.
func validRegion(r string) bool {
	if r == "" {
		return false
	}
	for _, ch := range r {
		if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
			return false
		}
	}
	return true
}

// noRedirects is cl (or a client with timeout) that never follows a
// redirect: a 3xx is the answer. Following one would resend a session
// token or a request body to wherever the Location points, and would turn
// a PUT into a body-less GET.
func noRedirects(cl *http.Client, timeout time.Duration) *http.Client {
	var c http.Client
	if cl != nil {
		c = *cl
	} else {
		c.Timeout = timeout
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}
