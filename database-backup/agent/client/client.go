// Package client is the agent's HTTP client for the central server.
package client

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

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

// ErrUnauthorized is returned (wrapped or bare) when the central answers 401.
var ErrUnauthorized = errors.New("token inválido (401)")

const maxErrBody = 512

type Client struct {
	base  string
	token string
	http  *http.Client
}

// New builds a client; the HTTP timeout (40s) exceeds the central's ~30s long-poll.
func New(baseURL, token string) *Client {
	return &Client{
		base:  strings.TrimRight(baseURL, "/"),
		token: token,
		http:  &http.Client{Timeout: 40 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.http.Do(req)
}

// check maps a response to an error; the body is left to the caller on success.
func check(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBody))
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	return fmt.Errorf("central respondeu %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
}

func (c *Client) send(ctx context.Context, method, path string, body any) error {
	resp, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	defer io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	return check(resp)
}

func (c *Client) Heartbeat(ctx context.Context, h protocol.Heartbeat) error {
	return c.send(ctx, http.MethodPost, "/api/agent/heartbeat", h)
}

// NextJob returns nil, nil when the central has no job (204).
func (c *Client) NextJob(ctx context.Context) (*protocol.Job, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/agent/jobs/next", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := check(resp); err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	var j protocol.Job
	if err := json.NewDecoder(resp.Body).Decode(&j); err != nil {
		return nil, fmt.Errorf("resposta de job inválida: %w", err)
	}
	return &j, nil
}

func jobPath(id int64, action string) string {
	return "/api/agent/jobs/" + url.PathEscape(strconv.FormatInt(id, 10)) + "/" + action
}

func (c *Client) Start(ctx context.Context, id int64) error {
	return c.send(ctx, http.MethodPost, jobPath(id, "start"), nil)
}

func (c *Client) Log(ctx context.Context, id int64, text string) error {
	return c.send(ctx, http.MethodPost, jobPath(id, "log"), protocol.LogChunk{Text: text})
}

func (c *Client) Finish(ctx context.Context, id int64, f protocol.JobFinish) error {
	return c.send(ctx, http.MethodPost, jobPath(id, "finish"), f)
}
