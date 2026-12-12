// Package storeurl opens authoritative content stores from the URL forms
// the c4 CLI and the c4 container images accept in C4_STORE, and composes
// several of them into one sharded store.
//
//	s3://bucket/prefix/?region=us-west-2&endpoint=http://minio:9000  (a prefix ends in "/")
//	c4d://host:7433, http://host:7433, https://host:7433   (c4d content API)
//	/path/to/store, file:///path/to/store                   (a c4 TreeStore)
//
// Reads honor offsets where the backend can (S3 and TreeStore), so an
// interrupted transfer resumes instead of restarting. Existence checks
// distinguish "absent" from "unreachable", which c4's S3Store.Has does
// not.
package storeurl

import (
	"bytes"
	"context"
	"crypto/sha512"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/store"

	"github.com/Avalanche-io/c4-operator/internal/rendezvous"
)

// ErrNotFound means the store answered that it does not hold the object.
var ErrNotFound = errors.New("not in store")

// Shard is one authoritative store.
type Shard interface {
	// Name identifies the shard (its URL without credentials).
	Name() string
	// Get reads id from offset. total is the object's size. start is where
	// the body begins: offset, or 0 when the backend cannot seek.
	Get(ctx context.Context, id c4.ID, offset int64) (body io.ReadCloser, total, start int64, err error)
	// Head returns the object's size, or ErrNotFound.
	Head(ctx context.Context, id c4.ID) (int64, error)
	// Put writes size bytes from r under id, and publishes them only if
	// they are id's (ErrNotItsID otherwise): every shard hashes what it
	// stores, so a caller's ID is checked, never trusted.
	Put(ctx context.Context, id c4.ID, r io.Reader, size int64) error
}

// Open returns the shard for one URL, with fixed keys (none for stores
// that need none).
func Open(raw string, creds Credentials) (Shard, error) {
	var src CredentialSource
	if keyed(creds) {
		src = store.Static(creds)
	}
	return OpenWith(raw, src)
}

// OpenWith returns the shard for one URL, signing S3 requests with keys
// from src (Static, or Ambient for a process running as itself). A nil
// src is a store with no credentials.
func OpenWith(raw string, src CredentialSource) (Shard, error) {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return nil, errors.New("empty store URL")
	case strings.HasPrefix(raw, "s3://"):
		return openS3(raw, src)
	case strings.HasPrefix(raw, "c4d://"):
		return newC4d("http://" + strings.TrimPrefix(raw, "c4d://")), nil
	case strings.HasPrefix(raw, "http://"), strings.HasPrefix(raw, "https://"):
		return newC4d(raw), nil
	case strings.HasPrefix(raw, "file://"):
		return openTree(strings.TrimPrefix(raw, "file://"))
	case strings.HasPrefix(raw, "/"):
		return openTree(raw)
	}
	return nil, fmt.Errorf("unsupported store URL %s (want s3://, c4d://, http(s)://, or an absolute path)", Redact(raw))
}

// Local reports whether a store URL is a path on this machine (file://, or
// an absolute path): a c4 TreeStore, which is safe for one process only.
// Two processes writing one, as two pods on a shared volume would, can
// miss objects that are there while the other splits a directory, and can
// publish one where no lookup finds it (c4 core's TreeStore, 2026-11-16).
//
// A component that refuses one says so with an error wrapping
// ErrLocalRefused, which is permanent: retrying cannot help.
func Local(raw string) bool {
	raw = strings.TrimSpace(raw)
	return strings.HasPrefix(raw, "file://") || strings.HasPrefix(raw, "/")
}

// ErrLocalRefused is a store on a local path, refused by a component that
// shares a project's store with others (project.Registry.RefuseLocal).
var ErrLocalRefused = errors.New("refused")

// Spec names one shard. Placement depends on Name, never on URL, so the
// same store reached through different endpoints (a NodePort from a
// laptop, a Service inside the cluster) places every object identically,
// and moving a shard to a new URL moves no objects.
type Spec struct {
	Name string
	URL  string
}

// ParseSpec reads "name=url", or a bare URL that is then its own name.
func ParseSpec(s string) Spec {
	if name, url, ok := strings.Cut(s, "="); ok && !strings.Contains(name, "/") && !strings.Contains(name, ":") {
		return Spec{Name: name, URL: url}
	}
	return Spec{Name: s, URL: s}
}

// Sharded spreads objects over several shards by rendezvous hashing on the
// ID. Adding a shard moves about 1/(n+1) of the objects.
type Sharded struct {
	names  []string
	byName map[string]Shard
}

// OpenSharded opens every shard, with fixed keys.
func OpenSharded(specs []Spec, creds Credentials) (*Sharded, error) {
	var src CredentialSource
	if keyed(creds) {
		src = store.Static(creds)
	}
	return OpenShardedWith(specs, src)
}

// OpenShardedWith opens every shard, with keys from src.
func OpenShardedWith(specs []Spec, src CredentialSource) (*Sharded, error) {
	if len(specs) == 0 {
		return nil, errors.New("no store shards")
	}
	s := &Sharded{byName: map[string]Shard{}}
	for _, sp := range specs {
		if sp.Name == "" {
			sp.Name = sp.URL
		}
		if _, dup := s.byName[sp.Name]; dup {
			return nil, fmt.Errorf("shard %s is listed twice", sp.Name)
		}
		sh, err := OpenWith(sp.URL, src)
		if err != nil {
			return nil, fmt.Errorf("shard %s: %w", sp.Name, err)
		}
		s.names = append(s.names, sp.Name)
		s.byName[sp.Name] = sh
	}
	// what a re-file a crash cut short left aside goes under its own ID
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	s.mend(ctx)
	cancel()
	return s, nil
}

// Names lists the shard names.
func (s *Sharded) Names() []string { return append([]string(nil), s.names...) }

// Named returns a shard by name.
func (s *Sharded) Named(name string) Shard { return s.byName[name] }

// NameFor returns the name of the shard that holds id.
func (s *Sharded) NameFor(id c4.ID) string { return rendezvous.Rank(s.names, id[:])[0] }

// For returns the shard that holds id.
func (s *Sharded) For(id c4.ID) Shard {
	return s.byName[rendezvous.Rank(s.names, id[:])[0]]
}

// Shards lists the shards in configuration order.
func (s *Sharded) Shards() []Shard {
	out := make([]Shard, len(s.names))
	for i, n := range s.names {
		out[i] = s.byName[n]
	}
	return out
}

// Open reads a whole object (view.Store). It does not rehash.
func (s *Sharded) Open(id c4.ID) (io.ReadCloser, error) {
	body, _, _, err := s.For(id).Get(context.Background(), id, 0)
	return body, err
}

// Head asks id's shard.
func (s *Sharded) Head(ctx context.Context, id c4.ID) (int64, error) {
	return s.For(id).Head(ctx, id)
}

// Put writes to id's shard.
func (s *Sharded) Put(ctx context.Context, id c4.ID, r io.Reader, size int64) error {
	return s.For(id).Put(ctx, id, r, size)
}

// PutBytes stores small content (records, changesets) under its computed
// ID, unless the shard already has it.
func (s *Sharded) PutBytes(ctx context.Context, data []byte) (c4.ID, error) {
	id := c4.Identify(bytes.NewReader(data))
	if _, err := s.Head(ctx, id); err == nil {
		return id, nil
	} else if !errors.Is(err, ErrNotFound) {
		return id, err
	}
	return id, s.Put(ctx, id, bytes.NewReader(data), int64(len(data)))
}

// Redact removes credentials and query secrets from a URL for logs: its
// user info, and an endpoint's.
func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<unparseable URL>"
	}
	u.User = nil
	if q := u.Query(); strings.Contains(q.Get("endpoint"), "@") {
		e := q.Get("endpoint")
		q.Set("endpoint", "<redacted>@"+e[strings.LastIndex(e, "@")+1:])
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// ---- S3 ----

type s3Shard struct {
	name     string
	bucket   string
	prefix   string
	region   string
	endpoint string
	creds    CredentialSource
	client   *http.Client
}

// openS3 mirrors store.openS3Configured in the c4 module so object keys
// match what `c4 id -s` wrote: the key is the URL path with its leading
// slash trimmed, concatenated with the ID. A prefix must therefore end in
// "/": s3://bucket/runs would write runs<id>, beside the folder rather
// than in it, so it is refused. Adding the "/" here instead would name
// other keys than the c4 CLI does for the same URL.
func openS3(raw string, creds CredentialSource) (Shard, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// url.Error repeats the whole URL, credentials and all.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("parse S3 URL: %w", err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("S3 URL %s has no bucket", Redact(raw))
	}
	// A URL that states credentials would open with others (the ones
	// given here, from a Secret), against the bucket after the "@":
	// refused, never ignored. Redact drops them from the message. This is
	// the one refusal, for every opener: a Materialization of such a
	// Project fails with it (StoreUnavailable).
	if u.User != nil {
		return nil, fmt.Errorf("S3 store %s: the URL has user info before its bucket; credentials come from a Secret, never from the store URL", Redact(raw))
	}
	region := u.Query().Get("region")
	if region == "" {
		region = "us-east-1"
	}
	if creds == nil {
		return nil, fmt.Errorf("S3 store %s needs credentials", Redact(raw))
	}
	// The c4 CLI's instance-role=true lends the machine's role to a store.
	// A farm component reads store URLs from Projects, so a URL must never
	// choose its identity: refused, not ignored.
	if u.Query().Has("instance-role") {
		return nil, fmt.Errorf("S3 store %s: instance-role is not allowed in a store URL here; credentials come from the Project's Secret, or the command's --aws-instance-role", Redact(raw))
	}
	endpoint := u.Query().Get("endpoint")
	if strings.Contains(endpoint, "@") {
		// The same rule as the URL's own user info: the endpoint would
		// send to the host after the "@", with other credentials.
		return nil, fmt.Errorf("S3 store %s: the endpoint has user info before its host; credentials come from a Secret, never from the store URL", Redact(raw))
	}
	prefix := strings.TrimPrefix(u.Path, "/")
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		return nil, fmt.Errorf("S3 store %s: the prefix %q must end in \"/\": objects would be stored as %s<id>, outside it", Redact(raw), prefix, prefix)
	}
	var rt http.RoundTripper = &http.Transport{
		MaxIdleConnsPerHost:   64,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	if endpoint == "" {
		rt = awsHost{next: rt, host: u.Host + ".s3." + region + ".amazonaws.com"}
	}
	return &s3Shard{
		name:     Redact(raw),
		bucket:   u.Host,
		prefix:   prefix,
		region:   region,
		endpoint: endpoint,
		creds:    creds,
		client:   noRedirects(&http.Client{Transport: rt}, 0),
	}, nil
}

func (s *s3Shard) Name() string { return s.name }

func (s *s3Shard) objectURL(id c4.ID) string { return s.keyURL(s.prefix + id.String()) }

func (s *s3Shard) keyURL(key string) string {
	if s.endpoint != "" {
		scheme, ep := "https", s.endpoint
		if strings.HasPrefix(ep, "http://") {
			scheme, ep = "http", strings.TrimPrefix(ep, "http://")
		} else {
			ep = strings.TrimPrefix(ep, "https://")
		}
		return scheme + "://" + strings.TrimSuffix(ep, "/") + "/" + s.bucket + "/" + uriEncodePath(key)
	}
	return "https://" + s.bucket + ".s3." + s.region + ".amazonaws.com/" + uriEncodePath(key)
}

func (s *s3Shard) do(ctx context.Context, method string, id c4.ID, hdr http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.objectURL(id), nil)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	creds, err := s.creds.Retrieve(ctx)
	if err != nil {
		return nil, err
	}
	signV4(req, creds, s.region, time.Now().UTC())
	return s.client.Do(req)
}

func (s *s3Shard) Get(ctx context.Context, id c4.ID, offset int64) (io.ReadCloser, int64, int64, error) {
	hdr := http.Header{}
	if offset > 0 {
		hdr.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := s.do(ctx, http.MethodGet, id, hdr)
	if err != nil {
		return nil, 0, 0, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Body, resp.ContentLength, 0, nil
	case http.StatusPartialContent:
		start, total, err := ParseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			resp.Body.Close()
			return nil, 0, 0, err
		}
		return resp.Body, total, start, nil
	case http.StatusRequestedRangeNotSatisfiable:
		resp.Body.Close()
		return nil, 0, 0, fmt.Errorf("s3 get %s: range %d not satisfiable", id, offset)
	}
	return nil, 0, 0, s3Error(resp, "get", id)
}

func (s *s3Shard) Head(ctx context.Context, id c4.ID) (int64, error) {
	resp, err := s.do(ctx, http.MethodHead, id, nil)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return resp.ContentLength, nil
	}
	return 0, s3Error(resp, "head", id)
}

func s3Error(resp *http.Response, op string, id c4.ID) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("s3 %s %s: %w", op, id, ErrNotFound)
	}
	// S3's code and message only: an error body can quote the signed
	// request, session token included.
	return fmt.Errorf("s3 %s %s: status %d%s", op, id, resp.StatusCode, s3Message(body))
}

// ParseContentRange reads a Content-Range header, "bytes START-END/TOTAL".
func ParseContentRange(v string) (start, total int64, err error) {
	var end int64
	if _, err := fmt.Sscanf(v, "bytes %d-%d/%d", &start, &end, &total); err != nil {
		return 0, 0, fmt.Errorf("bad Content-Range %q", v)
	}
	return start, total, nil
}

// ---- c4d ----

type c4dShard struct {
	base   string
	client *http.Client
}

func newC4d(base string) *c4dShard {
	return &c4dShard{base: strings.TrimSuffix(base, "/"), client: &http.Client{Transport: &http.Transport{
		MaxIdleConnsPerHost:   32,
		ResponseHeaderTimeout: 60 * time.Second,
	}}}
}

func (s *c4dShard) Name() string { return s.base }

// Get reads from c4d's content plane. c4d does not honor Range, so a
// resumed read starts over at zero and says so.
func (s *c4dShard) Get(ctx context.Context, id c4.ID, offset int64) (io.ReadCloser, int64, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/"+id.String(), nil)
	if err != nil {
		return nil, 0, 0, err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, 0, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Body, resp.ContentLength, 0, nil
	case http.StatusPartialContent:
		start, total, err := ParseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			resp.Body.Close()
			return nil, 0, 0, err
		}
		return resp.Body, total, start, nil
	case http.StatusNotFound:
		resp.Body.Close()
		return nil, 0, 0, fmt.Errorf("c4d %s: %w", id, ErrNotFound)
	}
	resp.Body.Close()
	return nil, 0, 0, fmt.Errorf("c4d get %s: status %d", id, resp.StatusCode)
}

func (s *c4dShard) Head(ctx context.Context, id c4.ID) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.base+"/"+id.String(), nil)
	if err != nil {
		return 0, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.ContentLength, nil
	case http.StatusNotFound:
		return 0, fmt.Errorf("c4d %s: %w", id, ErrNotFound)
	}
	return 0, fmt.Errorf("c4d head %s: status %d", id, resp.StatusCode)
}

// Put sends the content to c4d, which computes the ID itself; the reply
// must match the ID the caller computed.
func (s *c4dShard) Put(ctx context.Context, id c4.ID, r io.Reader, size int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, s.base+"/", r)
	if err != nil {
		return err
	}
	req.ContentLength = size
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("c4d put %s: status %d: %s", id, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if got := strings.TrimSpace(string(body)); got != id.String() {
		return fmt.Errorf("c4d put %s: %w (c4d stored them as %s)", id, ErrNotItsID, got)
	}
	return nil
}

// ---- TreeStore ----

type treeShard struct {
	root string
	ts   *store.TreeStore
}

func openTree(root string) (Shard, error) {
	ts, err := store.NewTreeStore(root)
	if err != nil {
		return nil, err
	}
	return &treeShard{root: root, ts: ts}, nil
}

func (s *treeShard) Name() string { return "file://" + s.root }

func (s *treeShard) Get(_ context.Context, id c4.ID, offset int64) (io.ReadCloser, int64, int64, error) {
	f, err := s.open(id)
	if err != nil {
		return nil, 0, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, 0, err
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		f.Close()
		return nil, 0, 0, err
	}
	return f, st.Size(), offset, nil
}

// open is the tree store's three-way answer, through its Open: the
// object; ErrNotFound when no level of the store holds a copy; or the
// error the open met (a permission error, EIO), when whether the object is
// there is unknown, which is never read as absent.
func (s *treeShard) open(id c4.ID) (*os.File, error) {
	rc, err := s.ts.Open(id)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", id, ErrNotFound)
		}
		return nil, err
	}
	f, ok := rc.(*os.File)
	if !ok {
		rc.Close()
		return nil, fmt.Errorf("%s: the tree store opened a %T, not a file", id, rc)
	}
	return f, nil
}

func (s *treeShard) Head(_ context.Context, id c4.ID) (int64, error) {
	f, err := s.open(id)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// Put stores r under id through the tree store's own Put, which hashes as
// it writes, publishes under the ID it computed, never over an object that
// is there, and leaves nothing on any error. So bytes that are not id's
// are never under id (they are under their own, harmless, for GC), and a
// Put that fails takes nothing away from a concurrent one that did not.
// When id is already held, what is read is hashed and not written: other
// bytes are ErrNotItsID here too, as on every shard.
func (s *treeShard) Put(_ context.Context, id c4.ID, r io.Reader, _ int64) error {
	if s.ts.Has(id) {
		h := sha512.New()
		if _, err := io.Copy(h, r); err != nil {
			return err
		}
		return sameID(id, h)
	}
	got, err := s.ts.Put(r)
	if err != nil {
		return err
	}
	if got != id {
		return fmt.Errorf("%s: %w (they are %s)", id, ErrNotItsID, got)
	}
	return nil
}
