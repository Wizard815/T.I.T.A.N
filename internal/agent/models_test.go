package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Self-heal triage tells Argos's scheduler it can wait; a person's chat does not.
func TestTitan_ModelsSendArgosPriority(t *testing.T) {
	var got []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Clone())
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer srv.Close()
	m := &Models{URL: srv.URL}
	if _, err := m.Chat(context.Background(), "titan-agent", nil, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Chat(Background(context.Background()), "titan-agent", nil, nil, false); err != nil {
		t.Fatal(err)
	}
	if got[0].Get("X-Argos-App") != "titan" || got[0].Get("X-Argos-Priority") != "" {
		t.Fatalf("chat: %v", got[0])
	}
	if got[1].Get("X-Argos-Priority") != "low" {
		t.Fatalf("background: %v", got[1])
	}
}
