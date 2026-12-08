package main

import (
	"context"
	"encoding/json"
	"fmt"
	"google.golang.org/adk/v2/agent"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSandboxTransport(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/sandbox/v1/file/read" || r.URL.Query().Get("token") != "secret" {
			t.Errorf("lost endpoint path/query")
		}
		if r.Method != "POST" {
			t.Errorf("method = %s", r.Method)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["file"] != "/tmp/test.txt" {
			t.Errorf("body = %v, %v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"content":"hello"}}`))
	}))
	s, err := NewSandbox(SandboxConfig{Endpoint: server.URL + "/sandbox?token=secret"})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"bash", "read_file", "write_file", "edit_file"}
	ts, _ := s.Tools(nil)
	for i, name := range names {
		if ts[i].Name() != name {
			t.Fatalf("tool %d", i)
		}
	}
	data, err := s.call(context.Background(), "/v1/file/read", map[string]any{"file": "/tmp/test.txt"})
	if err != nil || data["content"] != "hello" || calls != 1 {
		t.Fatalf("%v %v calls=%d", data, err, calls)
	}
	server.Close()
	_, err = s.call(context.Background(), "/v1/file/read", nil)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unsafe error: %v", err)
	}
}

// Explicitly opt in; this creates a short-lived sandbox unless SANDBOX_ENDPOINT is supplied.
func TestLiveSandbox(t *testing.T) {
	if os.Getenv("LIVE_SANDBOX") != "1" {
		t.Skip("set LIVE_SANDBOX=1 to call real sandbox")
	}
	s, err := NewSandbox(SandboxConfig{ToolID: os.Getenv("AGENTKIT_TOOL_ID"), Endpoint: os.Getenv("SANDBOX_ENDPOINT"), TTL: 60})
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		route string
		body  map[string]any
		key   string
		want  string
	}{
		{"/v1/file/write", map[string]any{"file": "/tmp/veadk-demo-test.txt", "content": "hello"}, "", ""},
		{"/v1/file/str_replace_editor", map[string]any{"command": "str_replace", "path": "/tmp/veadk-demo-test.txt", "old_str": "hello", "new_str": "world"}, "", ""},
		{"/v1/file/read", map[string]any{"file": "/tmp/veadk-demo-test.txt"}, "content", "world"},
		{"/v1/bash/exec", map[string]any{"command": "cat /tmp/veadk-demo-test.txt && rm /tmp/veadk-demo-test.txt", "async_mode": false, "hard_timeout": 60}, "stdout", "world"},
	}
	for _, step := range steps {
		data, err := s.call(context.Background(), step.route, step.body)
		if err != nil {
			t.Fatalf("%s: %v", step.route, err)
		}
		if step.key != "" && data[step.key] != step.want {
			t.Fatalf("%s unexpected %s: %v", step.route, step.key, data[step.key])
		}
		t.Log(step.route, "OK")
	}
}

type conversationContext struct {
	context.Context
	agent.ReadonlyContext
	app, user, id string
}

func (c conversationContext) AppName() string   { return c.app }
func (c conversationContext) UserID() string    { return c.user }
func (c conversationContext) SessionID() string { return c.id }

// Explicit forwarding resolves context methods shared by the embedded interfaces.
func (c conversationContext) Deadline() (time.Time, bool) { return c.Context.Deadline() }
func (c conversationContext) Done() <-chan struct{}       { return c.Context.Done() }
func (c conversationContext) Err() error                  { return c.Context.Err() }
func (c conversationContext) Value(k any) any             { return c.Context.Value(k) }

func TestConversationIsolation(t *testing.T) {
	creates := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		creates++
		fmt.Fprintf(w, `{"Result":{"Endpoint":"http://sandbox-%d"}}`, creates)
	}))
	defer server.Close()
	t.Setenv("VOLCENGINE_ACCESS_KEY", "test")
	t.Setenv("VOLCENGINE_SECRET_KEY", "test")
	t.Setenv("AGENTKIT_TOOL_HOST", strings.TrimPrefix(server.URL, "http://"))
	t.Setenv("AGENTKIT_TOOL_SCHEME", "http")
	s, err := NewSandbox(SandboxConfig{ToolID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	first := conversationContext{Context: context.Background(), app: "app", user: "one", id: "session"}
	second := first
	second.user = "two"
	a, err := s.getEndpoint(first)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.getEndpoint(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.getEndpoint(second)
	if err != nil {
		t.Fatal(err)
	}
	if a != again || a == b || creates != 2 {
		t.Fatalf("isolation failed: %q %q %q creates=%d", a, again, b, creates)
	}
	s.bindings[[3]string{"app", "one", "session"}] = sandboxBinding{a, time.Now().Add(-time.Second)}
	c, err := s.getEndpoint(first)
	if err != nil || c == a || creates != 3 {
		t.Fatalf("expiration failed: %v", err)
	}
	fixed, _ := NewSandbox(SandboxConfig{Endpoint: server.URL})
	if _, err := fixed.getEndpoint(first); err != nil {
		t.Fatal(err)
	}
	if _, err := fixed.getEndpoint(second); err == nil {
		t.Fatal("fixed endpoint shared between conversations")
	}
}
