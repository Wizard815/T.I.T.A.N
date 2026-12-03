package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Message is an OpenAI-style chat message.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type Tool struct {
	Type     string  `json:"type"`
	Function ToolDef `json:"function"`
}

type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// Models calls Argos's OpenAI-compatible API. Which real model (local or
// cloud) each name means is decided in Argos.
type Models struct {
	URL     string // e.g. http://argos:8080/v1
	APIKey  string
	HTTP    *http.Client
	Timeout time.Duration
	Switch  *Switch // the owner's "Model calls" switch; nil = always on
}

var ErrNoModels = errors.New("no model is set up (argos.url in titan.yaml)")

// ErrModelsOff is every model call while the owner has model calls switched off.
var ErrModelsOff = errors.New("model calls are switched off in T.I.T.A.N (Owner → Model calls)")

// Switch is the owner's "Model calls" switch. Off stops every model call
// (Argos and the ranker) before anything leaves T.I.T.A.N.
type Switch struct{ off atomic.Bool }

// On reports whether model calls may run. A nil switch is always on.
func (s *Switch) On() bool { return s == nil || !s.off.Load() }

// Set turns model calls on or off.
func (s *Switch) Set(on bool) { s.off.Store(!on) }

type priorityKey struct{}

// Background marks ctx as work nobody is waiting on (self-heal triage):
// Argos is sent X-Argos-Priority: low, so it never unloads another app's
// model for it. The call waits for room instead, up to Models.Timeout.
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityKey{}, "low")
}

// Priority is the X-Argos-Priority ctx asks for ("" = normal).
func Priority(ctx context.Context) string {
	p, _ := ctx.Value(priorityKey{}).(string)
	return p
}

// Opts limit one call. Zero means "the model's own defaults".
type Opts struct {
	MaxTokens int  // cap on the answer's length (max_tokens)
	NoThink   bool // ask the model to answer without reasoning first
}

// Chat asks one model. Errors say which model failed and why.
func (m *Models) Chat(ctx context.Context, model string, msgs []Message, tools []Tool, jsonOut bool) (Message, error) {
	return m.ChatWith(ctx, model, msgs, tools, jsonOut, Opts{})
}

// ChatWith is Chat with limits on the answer.
func (m *Models) ChatWith(ctx context.Context, model string, msgs []Message, tools []Tool, jsonOut bool, o Opts) (Message, error) {
	if m == nil || m.URL == "" {
		return Message{}, ErrNoModels
	}
	if !m.Switch.On() {
		return Message{}, ErrModelsOff
	}
	if model == "" {
		return Message{}, errors.New("no model name given")
	}
	body := map[string]any{"model": model, "messages": msgs, "temperature": 0, "stream": false}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if jsonOut {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	if o.MaxTokens > 0 {
		body["max_tokens"] = o.MaxTokens
	}
	if o.NoThink {
		// llama.cpp (via Argos) passes this to the chat template; Qwen3 and
		// similar models then skip their reasoning block.
		body["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
	}
	b, _ := json.Marshal(body)
	if m.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.Timeout)
		defer cancel()
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(m.URL, "/")+"/chat/completions", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Argos-App", "titan") // Argos counts usage and applies rules per app
	if p := Priority(ctx); p != "" {
		req.Header.Set("X-Argos-Priority", p) // Argos's scheduler: low waits, never unloads
	}
	if m.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.APIKey)
	}
	hc := m.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Message{}, fmt.Errorf("%s: Argos isn't answering: %v", model, err)
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != 200 {
		return Message{}, fmt.Errorf("%s: Argos answered %d: %s", model, resp.StatusCode, trim(string(rb), 200))
	}
	var out struct {
		Choices []struct {
			Message Message `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rb, &out); err != nil || len(out.Choices) == 0 {
		return Message{}, fmt.Errorf("%s: Argos's answer had no message", model)
	}
	return out.Choices[0].Message, nil
}

// First tries each model in order and returns the first answer, with the
// model that gave it.
func (m *Models) First(ctx context.Context, models []string, msgs []Message, tools []Tool, jsonOut bool) (Message, string, error) {
	return m.FirstWith(ctx, models, msgs, tools, jsonOut, Opts{})
}

// FirstWith is First with limits on the answer.
func (m *Models) FirstWith(ctx context.Context, models []string, msgs []Message, tools []Tool, jsonOut bool, o Opts) (Message, string, error) {
	if m != nil && !m.Switch.On() {
		return Message{}, "", ErrModelsOff
	}
	var errs []string
	for _, name := range models {
		if name == "" {
			continue
		}
		msg, err := m.ChatWith(ctx, name, msgs, tools, jsonOut, o)
		if err == nil {
			return msg, name, nil
		}
		errs = append(errs, err.Error())
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) == 0 {
		return Message{}, "", ErrNoModels
	}
	return Message{}, "", errors.New(strings.Join(errs, "; "))
}

func trim(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
