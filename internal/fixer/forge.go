package fixer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

type issue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

// forge calls Forgejo's API under /api/v1/repos/<repo>.
func (f *Fixer) forge(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.Cfg.ForgeURL+"/api/v1/repos/"+f.Cfg.Repo+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "token "+f.Cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := f.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("Forgejo: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("Forgejo %s %s: %s", method, path, res.Status)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (f *Fixer) openIssues(ctx context.Context) (out []issue, err error) {
	return out, f.forge(ctx, "GET", "/issues?state=open&type=issues&limit=50", nil, &out)
}

func (f *Fixer) issue(ctx context.Context, n int) (out issue, err error) {
	return out, f.forge(ctx, "GET", "/issues/"+strconv.Itoa(n), nil, &out)
}

func (f *Fixer) newIssue(ctx context.Context, title, body string) (int, error) {
	var out issue
	err := f.forge(ctx, "POST", "/issues", map[string]any{"title": title, "body": body}, &out)
	return out.Number, err
}

func (f *Fixer) comment(ctx context.Context, n int, body string) error {
	return f.forge(ctx, "POST", "/issues/"+strconv.Itoa(n)+"/comments", map[string]any{"body": body}, nil)
}

func (f *Fixer) pull(ctx context.Context, head, base, title, body string) (int, error) {
	var out issue
	err := f.forge(ctx, "POST", "/pulls", map[string]any{"head": head, "base": base, "title": title, "body": body}, &out)
	return out.Number, err
}
