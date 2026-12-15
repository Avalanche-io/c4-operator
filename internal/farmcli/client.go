package farmcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client talks to one farm's HUD API as the user.
type Client struct {
	Base  string
	As    string
	Token string
	// Installer is a local farm's installer token, sent as X-C4-Installer:
	// its HUD takes a development viewer (As) only with it.
	Installer string
	HTTP      *http.Client
	// Acts signs the person's acts this client sends (DoAct); nil sends
	// them unsigned.
	Acts *Acts
}

// NewClient makes a client for a farm.
func NewClient(f Farm) (*Client, error) {
	tok, err := f.Token()
	if err != nil {
		return nil, err
	}
	inst, err := f.InstallerToken()
	if err != nil {
		return nil, fmt.Errorf("the local farm's installer token: %w (c4 farm up makes it again)", err)
	}
	return &Client{Base: strings.TrimSuffix(f.HUD, "/"), As: f.As, Token: tok, Installer: inst,
		HTTP: farmHTTP()}, nil
}

// farmWorkers is how many requests get and submit have in flight at once.
const farmWorkers = 8

// farmHTTP is the HTTP client a farm client uses: it keeps an idle
// connection for each of farmWorkers, so a get of many files reuses a few
// connections. Go's default keeps two a host, and a get of 2,000 files
// opened 828 (measured), which on a large view runs a machine out of
// ports ("can't assign requested address").
func farmHTTP() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = farmWorkers
	return &http.Client{Transport: tr}
}

// APIError is an error answer from the HUD.
type APIError struct {
	Status int
	Msg    string
	Body   []byte
	// RetryAfter is how long the farm asks a client to wait before it asks
	// again (Retry-After, on a 429 or 503); zero when it says nothing.
	RetryAfter time.Duration
}

func (e *APIError) Error() string { return e.Msg }

func (c *Client) url(path string) string { return c.urlAt(apiPrefix, path) }

// The HUD's two roots: its API, and the people's issuer, served at the
// HUD's own origin (internal/hud/API.md, The people's issuer).
const (
	apiPrefix    = "/api/v1"
	issuerPrefix = "/issuer"
)

func (c *Client) urlAt(prefix, path string) string {
	u := c.Base + prefix + path
	if c.As != "" {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + "as=" + url.QueryEscape(c.As)
	}
	return u
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader, size int64, ctype string) (*http.Response, error) {
	return c.requestAt(ctx, apiPrefix, method, path, body, size, ctype)
}

func (c *Client) requestAt(ctx context.Context, prefix, method, path string, body io.Reader, size int64, ctype string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.urlAt(prefix, path), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 && body != nil {
		req.ContentLength = size
	}
	c.headers(req, ctype)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, notAnswered("the farm at "+c.Base, err)
	}
	return resp, nil
}

// headers are every request's: who the client is and its credentials.
func (c *Client) headers(req *http.Request, ctype string) {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-C4-Client", "c4-farm")
	if c.Installer != "" {
		req.Header.Set("X-C4-Installer", c.Installer)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
}

func apiError(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e struct {
		Error string `json:"error"`
	}
	msg := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		msg = "not signed in: " + msg + " (run `c4 farm login`)"
	case http.StatusForbidden:
		msg = "not allowed: " + msg
	}
	return &APIError{Status: resp.StatusCode, Msg: msg, Body: data, RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
}

// retryAfter reads a Retry-After header: seconds, or an HTTP date.
func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

// Do sends a JSON request and decodes a JSON answer into out. Answers
// whose status is in also are decoded too, and returned with an APIError.
func (c *Client) Do(ctx context.Context, method, path string, in, out any, also ...int) error {
	return c.doAt(ctx, apiPrefix, method, path, in, out, also...)
}

// Issuer is Do at the people's issuer (/issuer/v1/people/...).
//
// A read the issuer answers 429 (a busy issuer, rate-limiting clients) is
// asked again after its Retry-After, a few times and briefly; a write is
// never repeated.
func (c *Client) Issuer(ctx context.Context, method, path string, in, out any, also ...int) error {
	for try := 0; ; try++ {
		err := c.doAt(ctx, issuerPrefix, method, path, in, out, also...)
		var ae *APIError
		if method != http.MethodGet || try == 3 || !errors.As(err, &ae) || ae.Status != http.StatusTooManyRequests || ae.RetryAfter > 5*time.Second {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(max(ae.RetryAfter, 200*time.Millisecond)):
		}
	}
}

func (c *Client) doAt(ctx context.Context, prefix, method, path string, in, out any, also ...int) error {
	var body io.Reader
	size := int64(-1)
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, size = bytes.NewReader(b), int64(len(b))
	}
	ctype := ""
	if in != nil {
		ctype = "application/json"
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	resp, err := c.requestAt(cctx, prefix, method, path, body, size, ctype)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return answer(resp, out, also)
}

// answer decodes a JSON answer into out. Answers whose status is in also
// are decoded too, and returned with an APIError.
func answer(resp *http.Response, out any, also []int) error {
	if resp.StatusCode >= 300 {
		for _, s := range also {
			if resp.StatusCode == s && out != nil {
				data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
				json.Unmarshal(data, out)
				return &APIError{Status: s, Msg: http.StatusText(s), Body: data}
			}
		}
		return apiError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Put streams size bytes to path.
func (c *Client) Put(ctx context.Context, path string, r io.Reader, size int64) error {
	resp, err := c.request(ctx, http.MethodPut, path, r, size, "application/octet-stream")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return apiError(resp)
	}
	io.Copy(io.Discard, resp.Body)
	return nil
}

// Get opens path's body.
func (c *Client) Get(ctx context.Context, path string) (io.ReadCloser, error) {
	resp, err := c.request(ctx, http.MethodGet, path, nil, -1, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, apiError(resp)
	}
	return resp.Body, nil
}

// Web is the HUD's address for a route, as the user would open it.
func (c *Client) Web(route string, query url.Values) string {
	if query == nil {
		query = url.Values{}
	}
	if c.As != "" {
		query.Set("as", c.As)
	}
	u := c.Base + "/"
	if q := query.Encode(); q != "" {
		u += "?" + q
	}
	if route != "" {
		u += "#/" + strings.TrimPrefix(route, "#/")
	}
	return u
}

// notAnswered says why a request to who failed: the caller's own deadline
// or cancellation ended it, or nothing could be reached. "Unreachable" is
// said only of the last, since a person reading it checks their network.
// The error keeps its cause.
func notAnswered(who string, err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s did not answer in the time the caller allowed: %w", who, err)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s was asked and the caller cancelled before it answered: %w", who, err)
	}
	return fmt.Errorf("%s is unreachable: %w", who, err)
}
