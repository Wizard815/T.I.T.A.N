package fixer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func (f *Fixer) workshop(ctx context.Context, method, path, kind string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, f.Cfg.WorkshopURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+f.Cfg.WorkshopKey)
	req.Header.Set("Content-Type", kind)
	res, err := f.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("Workshop: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("Workshop %s: %s %s", method, res.Status, clip(string(raw), 300))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// test runs the tests itself, in a fresh room, so the result does not rest on
// what the model says. The code never runs on this machine.
func (f *Fixer) test(ctx context.Context, src string, n int) (passed bool, output string, err error) {
	pack := filepath.Join(filepath.Dir(src), "src.tgz")
	if out, err := exec.CommandContext(ctx, "tar", "czf", pack, "--exclude=.git", "-C", src, ".").CombinedOutput(); err != nil {
		return false, "", fmt.Errorf("packing: %s", out)
	}
	raw, err := os.ReadFile(pack)
	if err != nil {
		return false, "", err
	}
	type run struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Error string `json:"error"`
	}
	var started struct {
		run
		Run *run `json:"run"`
	}
	pick := func() run {
		if started.Run != nil {
			return *started.Run
		}
		return started.run
	}
	spec, _ := json.Marshal(map[string]any{"keep": true, "network": f.Cfg.Network, "gpu": "none", "image": f.Cfg.Image,
		"session": fmt.Sprintf("titan-fixer-%d", n), "title": "titan-fixer tests", "wait": 120})
	if err := f.workshop(ctx, "POST", "/api/runs", "application/json", spec, &started); err != nil {
		return false, "", err
	}
	r := pick()
	if r.ID == "" {
		return false, "", errors.New("Workshop gave no run id")
	}
	path := "/api/runs/" + url.PathEscape(r.ID)
	defer func() {
		cctx, c := context.WithTimeout(context.Background(), 30*time.Second)
		defer c()
		_ = f.workshop(cctx, "POST", path+"/cancel", "application/json", nil, nil)
	}()
	for i := 0; r.State != "ready"; i++ {
		if r.State == "failed" || r.State == "cancelled" || r.State == "error" || i >= 150 {
			return false, "", fmt.Errorf("the test room did not start: %s %s", r.State, r.Error)
		}
		select {
		case <-ctx.Done():
			return false, "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
		started.Run = nil
		if err := f.workshop(ctx, "GET", path, "application/json", nil, &started); err != nil {
			return false, "", err
		}
		r = pick()
	}
	if err := f.workshop(ctx, "PUT", path+"/files?path=src.tgz", "application/octet-stream", raw, nil); err != nil {
		return false, "", err
	}
	cmd, _ := json.Marshal(map[string]any{"timeout_seconds": 900,
		"command": "export PATH=$PATH:/usr/local/go/bin; mkdir -p /work/t && tar xzf /work/src.tgz -C /work/t && cd /work/t && go vet ./... && go test ./... 2>&1"})
	var res struct {
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
		TimedOut bool   `json:"timed_out"`
	}
	if err := f.workshop(ctx, "POST", path+"/exec", "application/json", cmd, &res); err != nil {
		return false, "", err
	}
	return res.ExitCode == 0 && !res.TimedOut, res.Output, nil
}
