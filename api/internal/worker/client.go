package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ol1n/avatar/api/internal/queue"
)

// ErrJobGone znamená, že API job workeru odebralo (vypršel, smazaná
// identita, jiný worker). Rozdělaná práce se zahodí.
var ErrJobGone = errors.New("job už workeru nepatří")

// Client mluví s /worker/v1 na API.
type Client struct {
	base  string
	token string
	name  string
	http  *http.Client
}

func NewClient(baseURL, token, name string) *Client {
	return &Client{
		base:  strings.TrimRight(baseURL, "/"),
		token: token,
		name:  name,
		http:  &http.Client{Timeout: 2 * time.Minute},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, ctype string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set(queue.WorkerHeader, c.name)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	return resp, nil
}

// call pošle JSON a dekóduje JSON odpověď (into může být nil).
// 204 vrací (false, nil).
func (c *Client) call(ctx context.Context, method, path string, in, into any) (bool, error) {
	var body io.Reader
	ctype := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return false, err
		}
		body, ctype = bytes.NewReader(b), "application/json"
	}
	resp, err := c.do(ctx, method, path, body, ctype)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if err := checkStatus(resp, path); err != nil {
		return false, err
	}
	if resp.StatusCode == http.StatusNoContent {
		return false, nil
	}
	if into != nil {
		if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
			return false, fmt.Errorf("odpověď %s: %w", path, err)
		}
	}
	return true, nil
}

func checkStatus(resp *http.Response, path string) error {
	if resp.StatusCode < 300 {
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s: %w (%d: %s)", path, ErrJobGone, resp.StatusCode, bytes.TrimSpace(msg))
	}
	return fmt.Errorf("%s: API vrátilo %d: %s", path, resp.StatusCode, bytes.TrimSpace(msg))
}

func (c *Client) Queue(ctx context.Context) (queue.Stats, error) {
	var st queue.Stats
	_, err := c.call(ctx, http.MethodGet, "/worker/v1/queue", nil, &st)
	return st, err
}

// Claim si vezme job jednoho z typů. nil = není co dělat.
func (c *Client) Claim(ctx context.Context, types ...string) (*queue.Claim, error) {
	var cl queue.Claim
	ok, err := c.call(ctx, http.MethodPost, "/worker/v1/claim", queue.ClaimRequest{Types: types}, &cl)
	if err != nil || !ok {
		return nil, err
	}
	return &cl, nil
}

// Download stáhne vstup jobu (cesta z queue.Input).
func (c *Client) Download(ctx context.Context, path string) ([]byte, error) {
	resp, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if err := checkStatus(resp, path); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

func jobPath(id, action string) string { return "/worker/v1/jobs/" + id + "/" + action }

func (c *Client) Heartbeat(ctx context.Context, id string) error {
	_, err := c.call(ctx, http.MethodPost, jobPath(id, "heartbeat"), struct{}{}, nil)
	return err
}

func (c *Client) Progress(ctx context.Context, id string, p queue.Progress) error {
	_, err := c.call(ctx, http.MethodPost, jobPath(id, "progress"), p, nil)
	return err
}

// ResultPNG nahraje výsledek renderu.
func (c *Client) ResultPNG(ctx context.Context, id string, png []byte) error {
	resp, err := c.do(ctx, http.MethodPost, jobPath(id, "result"), bytes.NewReader(png), "image/png")
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	return checkStatus(resp, jobPath(id, "result"))
}

// ResultJSON hlásí výsledek tréninku nebo úklidu.
func (c *Client) ResultJSON(ctx context.Context, id string, v any) error {
	_, err := c.call(ctx, http.MethodPost, jobPath(id, "result"), v, nil)
	return err
}

func (c *Client) Fail(ctx context.Context, id, msg string, retry bool) error {
	_, err := c.call(ctx, http.MethodPost, jobPath(id, "fail"), queue.FailRequest{Error: msg, Retry: retry}, nil)
	return err
}

func (c *Client) Release(ctx context.Context, id string) error {
	_, err := c.call(ctx, http.MethodPost, jobPath(id, "release"), struct{}{}, nil)
	return err
}
