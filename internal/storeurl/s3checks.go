package storeurl

import (
	"fmt"
	"net/http"
	"time"
)

// storeurl's own two S3 checks. They go when storeurl is replaced by core's
// S3 store (the maintainer, 2026-11-03: move the S3 code into core and the operator
// drops its copy), which waits on core's credential chain on the release
// line.

// awsHost keeps a shard with no endpoint to its bucket's own AWS host:
// every request goes through it, and one to any other host is refused
// before anything is sent. A region or a bucket holding a delimiter would
// otherwise choose the host the signed request goes to. With an endpoint
// the host is the endpoint's and the region never reaches it, so there is
// nothing to check.
type awsHost struct {
	next http.RoundTripper
	host string
}

func (g awsHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != g.host {
		return nil, fmt.Errorf("S3 request to %q refused: a store with no endpoint sends only to %q", r.URL.Host, g.host)
	}
	return g.next.RoundTrip(r)
}

// noRedirects is cl (or a client with timeout) that never follows a
// redirect: a 3xx is the answer. Following one would resend a session
// token, a web identity token or a request body to wherever the Location
// points, and would turn a PUT into a body-less GET. The store's client
// and the credential chain's (STS, the instance metadata service) both
// use it.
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
