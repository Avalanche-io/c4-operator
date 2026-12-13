package storeurl

// The credential chain's own tests, moved from the core library with the
// chain: the environment first, then web identity with renewal (once, under
// load), then the instance role only when asked. They share clock, env and
// fakeSTS with s3creds_test.go.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The environment comes first, with its session token.
func TestAmbientFromTheEnvironment(t *testing.T) {
	c := &Chain{Getenv: env(map[string]string{"AWS_ACCESS_KEY_ID": "AK", "AWS_SECRET_ACCESS_KEY": "SK", "AWS_SESSION_TOKEN": "TOK"})}
	got, err := c.Retrieve(context.Background())
	if err != nil || got.AccessKeyID != "AK" || got.SessionToken != "TOK" || !got.Expires.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	c = &Chain{Getenv: env(map[string]string{"AWS_ACCESS_KEY_ID": "AK"})}
	if _, err := c.Retrieve(context.Background()); err == nil {
		t.Fatal("a key ID with no secret was accepted")
	}
	// nothing in the environment, no web identity: the instance role is
	// never reached unless asked for
	c = &Chain{Getenv: env(nil), IMDSEndpoint: "http://127.0.0.1:1"}
	if _, err := c.Retrieve(context.Background()); err == nil || !strings.Contains(err.Error(), "only when asked for") {
		t.Fatalf("reached for the instance role by default: %v", err)
	}
}

func webIdentityChain(t *testing.T, f *fakeSTS) (*Chain, string) {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	tokFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokFile, []byte("jwt-1\n"), 0o600)
	return &Chain{
		Getenv:      env(map[string]string{"AWS_WEB_IDENTITY_TOKEN_FILE": tokFile, "AWS_ROLE_ARN": "arn:aws:iam::123456789012:role/c4"}),
		STSEndpoint: srv.URL,
		Now:         f.clk.Now,
	}, tokFile
}

// A pod's web identity: exchanged with STS, kept until close to expiry,
// renewed with the token file as it is then (the kubelet rotates it), and
// kept through a failed renewal while it still holds.
func TestAmbientWebIdentityRenews(t *testing.T) {
	clk := &clock{t: time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)}
	f := &fakeSTS{clk: clk}
	c, tokFile := webIdentityChain(t, f)
	ctx := context.Background()

	got, err := c.Retrieve(ctx)
	if err != nil || got.AccessKeyID != "ASIA1" || got.SessionToken != "token1" {
		t.Fatalf("%+v %v", got, err)
	}
	clk.Add(50 * time.Minute) // 10 minutes left: still fresh
	if got, _ := c.Retrieve(ctx); got.AccessKeyID != "ASIA1" || f.calls.Load() != 1 {
		t.Fatalf("renewed early: %s, %d calls", got.AccessKeyID, f.calls.Load())
	}
	os.WriteFile(tokFile, []byte("jwt-2\n"), 0o600)
	clk.Add(6 * time.Minute) // 4 minutes left: renewal starts, the old keys serve meanwhile
	if got, _ := c.Retrieve(ctx); got.AccessKeyID != "ASIA1" {
		t.Fatalf("waited for the renewal: %s", got.AccessKeyID)
	}
	eventually(t, func() bool { got, _ := c.Retrieve(ctx); return got.AccessKeyID == "ASIA2" })
	if f.tokens[1] != "jwt-2" {
		t.Fatalf("renewed with the old token file: %q", f.tokens)
	}

	// STS goes down near expiry: the keys that still hold are used.
	f.fail.Store(true)
	clk.Add(57 * time.Minute) // 3 minutes left
	if got, err := c.Retrieve(ctx); err != nil || got.AccessKeyID != "ASIA2" {
		t.Fatalf("lost keys that still hold: %+v %v", got, err)
	}
	eventually(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.lastErr != nil })
	if got, err := c.Retrieve(ctx); err != nil || got.AccessKeyID != "ASIA2" {
		t.Fatalf("lost keys that still hold after a failed renewal: %+v %v", got, err)
	}
	clk.Add(4 * time.Minute) // expired, STS still down
	if _, err := c.Retrieve(ctx); err == nil || !strings.Contains(err.Error(), "ServiceUnavailable") {
		t.Fatalf("expired keys were used, or the error was lost: %v", err)
	}
	f.fail.Store(false)
	if _, err := c.Retrieve(ctx); err == nil {
		t.Fatal("asked STS again within 10 s of a failure")
	}
	clk.Add(11 * time.Second)
	if got, err := c.Retrieve(ctx); err != nil || got.AccessKeyID != "ASIA3" {
		t.Fatalf("no recovery: %+v %v", got, err)
	}
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("never happened")
}

// Many requests at once start one exchange: those holding no keys wait
// for it, and none start their own.
func TestAmbientRenewsOnceUnderLoad(t *testing.T) {
	clk := &clock{t: time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)}
	f := &fakeSTS{clk: clk, delay: 50 * time.Millisecond}
	c, _ := webIdentityChain(t, f)
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := c.Retrieve(context.Background())
			if err == nil && got.AccessKeyID != "ASIA1" {
				err = fmt.Errorf("got %s", got.AccessKeyID)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("%d exchanges for 64 requests", n)
	}
}

// An EC2 instance's role, through IMDSv2: a session token first, then the
// role's keys, each asked with it. Only when asked for.
func TestAmbientInstanceRole(t *testing.T) {
	exp := time.Now().Add(6 * time.Hour).UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/latest/api/token" && r.Header.Get("X-Aws-Ec2-Metadata-Token-Ttl-Seconds") != "":
			io.WriteString(w, "imds-token")
		case r.Header.Get("X-Aws-Ec2-Metadata-Token") != "imds-token":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/latest/meta-data/iam/security-credentials/":
			io.WriteString(w, "c4-cli\n")
		case r.URL.Path == "/latest/meta-data/iam/security-credentials/c4-cli":
			fmt.Fprintf(w, `{"Code":"Success","Type":"AWS-HMAC","AccessKeyId":"ASIAROLE","SecretAccessKey":"rs","Token":"rt","Expiration":%q}`, exp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &Chain{InstanceRole: true, Getenv: env(nil), IMDSEndpoint: srv.URL}
	got, err := c.Retrieve(context.Background())
	if err != nil || got.AccessKeyID != "ASIAROLE" || got.SessionToken != "rt" || got.Expires.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	c = &Chain{InstanceRole: true, Getenv: env(map[string]string{"AWS_EC2_METADATA_DISABLED": "true"}), IMDSEndpoint: srv.URL}
	if _, err := c.Retrieve(context.Background()); err == nil {
		t.Fatal("used the metadata service it was told not to")
	}
	c = &Chain{InstanceRole: false, Getenv: env(nil), IMDSEndpoint: srv.URL}
	if _, err := c.Retrieve(context.Background()); err == nil {
		t.Fatal("used the instance role without being asked")
	}
}
