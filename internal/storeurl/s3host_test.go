package storeurl

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Avalanche-io/c4"
)

var errNoNetwork = errors.New("the test allows no network")

// countDials makes sh's transport count its dials and refuse every one.
func countDials(t *testing.T, sh Shard) *atomic.Int32 {
	t.Helper()
	s, ok := sh.(*s3Shard)
	if !ok {
		t.Fatalf("not an S3 shard: %T", sh)
	}
	g, ok := s.client.Transport.(awsHost)
	if !ok {
		t.Fatalf("a shard with no endpoint has no host guard: %T", s.client.Transport)
	}
	var n atomic.Int32
	g.next.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		n.Add(1)
		return nil, errNoNetwork
	}
	return &n
}

// With no endpoint, a request goes only to the bucket's own AWS host. A
// region or a bucket holding a delimiter would otherwise choose the host
// the signed request goes to; each is refused before anything is dialled.
// The bucket comes only from the store URL's host: an escaped "/" in it is
// refused when the URL is read, and a port by the host check.
func TestAnS3StoreWithNoEndpointSendsOnlyToItsBucketsHost(t *testing.T) {
	creds := Credentials{AccessKeyID: "AK", SecretAccessKey: "SK"}
	id := c4.Identify(strings.NewReader("x"))
	for _, raw := range []string{
		"s3://bucket/?region=" + url.QueryEscape("evil.example/x"),
		"s3://bucket/?region=" + url.QueryEscape("us-east-1@evil"),
		"s3://bucket/?region=" + url.QueryEscape("evil.example:443/"),
		"s3://evil.example%2F/",
		"s3://evil.example%2Fx/?region=us-east-1",
		"s3://evil.example:443/",
	} {
		sh, err := Open(raw, creds)
		if err != nil {
			continue // refused when the URL is read: nothing can be sent
		}
		dials := countDials(t, sh)
		if _, err := sh.Head(context.Background(), id); err == nil || errors.Is(err, errNoNetwork) {
			t.Errorf("%s: a request was let through: %v", raw, err)
		}
		if n := dials.Load(); n != 0 {
			t.Errorf("%s: %d dials", raw, n)
		}
	}
	// An ordinary bucket and region pass the check (and reach the network).
	sh, err := Open("s3://render-frames/p/?region=eu-west-3", creds)
	if err != nil {
		t.Fatal(err)
	}
	dials := countDials(t, sh)
	if _, err := sh.Head(context.Background(), id); !errors.Is(err, errNoNetwork) {
		t.Fatalf("an ordinary bucket and region were refused: %v", err)
	}
	if n := dials.Load(); n == 0 {
		t.Fatal("no dial for an ordinary bucket and region")
	}
}

// With an endpoint the region never reaches a host, so a region that isn't
// an AWS region name works, as it does for S3-compatible stores today.
func TestAnS3StoreWithAnEndpointTakesAnyRegion(t *testing.T) {
	var mu sync.Mutex
	objects := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objects[r.URL.Path] = b
		case http.MethodHead, http.MethodGet:
			b, ok := objects[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			if r.Method == http.MethodGet {
				w.Write(b)
			}
		}
	}))
	defer srv.Close()
	sh, err := Open("s3://bucket/p/?region=RegionOne&endpoint="+url.QueryEscape(srv.URL), Credentials{AccessKeyID: "AK", SecretAccessKey: "SK"})
	if err != nil {
		t.Fatal(err)
	}
	body := "a frame"
	id := c4.Identify(strings.NewReader(body))
	ctx := context.Background()
	if err := sh.Put(ctx, id, strings.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
	rc, _, _, err := sh.Get(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != body {
		t.Fatalf("read back %q", got)
	}
}

// A store URL that states credentials, or anything else, before its bucket
// (s3://KEY:SECRET@bucket/, s3://evil@bkt/) is refused when it is read:
// credentials come from the Project's Secret, never from the URL. Before,
// the user info was dropped and the store opened with the Project's
// credentials, against the bucket after the "@", so a URL could name
// credentials that were never used and a bucket other than the one it
// seemed to.
func TestAStoreURLStatingCredentialsIsRefused(t *testing.T) {
	creds := Credentials{AccessKeyID: "AK", SecretAccessKey: "SK"}
	id := c4.Identify(strings.NewReader("x"))
	for _, raw := range []string{"s3://evil@bkt/", "s3://AKIAEXAMPLE:hunter2@bkt/p/?region=eu-west-3", "s3://:@bkt/"} {
		sh, err := Open(raw, creds)
		if err == nil {
			dials := countDials(t, sh)
			_, herr := sh.Head(context.Background(), id)
			t.Errorf("%s opened (bucket %q); a request then dialled %d times: %v", raw, sh.(*s3Shard).bucket, dials.Load(), herr)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "AKIAEXAMPLE") {
			t.Errorf("%s: the refusal repeats the credentials: %v", raw, err)
		}
		if !strings.Contains(err.Error(), "Secret") {
			t.Errorf("%s: the refusal doesn't say where credentials come from: %v", raw, err)
		}
	}
}

// The endpoint is a URL too: user info in it is refused the same way, and
// the store's name (Redact) never carries it. Nor does any refusal repeat
// credentials, whatever else is wrong with the URL.
func TestCredentialsInAnEndpointOrABadURLAreNeverRepeated(t *testing.T) {
	creds := Credentials{AccessKeyID: "AK", SecretAccessKey: "SK"}
	for _, raw := range []string{
		"s3://bkt/?endpoint=" + url.QueryEscape("AKIAEXAMPLE:hunter2@minio:9000"),
		"s3://bkt/?endpoint=" + url.QueryEscape("https://AKIAEXAMPLE:hunter2@minio:9000"),
		"s3://bkt/?endpoint=" + url.QueryEscape("https://s3.amazonaws.com@evil.example"),
	} {
		sh, err := Open(raw, creds)
		if err == nil {
			t.Errorf("%s opened, named %s", raw, sh.Name())
			continue
		}
		if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "AKIAEXAMPLE") {
			t.Errorf("%s: the refusal repeats the credentials: %v", raw, err)
		}
	}
	if r := Redact("s3://bkt/?endpoint=" + url.QueryEscape("https://AKIAEXAMPLE:hunter2@minio:9000")); strings.Contains(r, "hunter2") || strings.Contains(r, "AKIAEXAMPLE") {
		t.Errorf("Redact kept an endpoint's credentials: %s", r)
	}
	for _, raw := range []string{
		"s3://AKIAEXAMPLE:hunter2@/p/",
		"s3://AKIAEXAMPLE:hunter2@bkt:x/",
		"s3://AKIAEXAMPLE:hunter2@bkt%zz/",
		"S3://AKIAEXAMPLE:hunter2@bkt/",
	} {
		_, err := Open(raw, creds)
		if err == nil {
			t.Errorf("%s opened", raw)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "AKIAEXAMPLE") {
			t.Errorf("%s: the refusal repeats the credentials: %v", raw, err)
		}
	}
}
