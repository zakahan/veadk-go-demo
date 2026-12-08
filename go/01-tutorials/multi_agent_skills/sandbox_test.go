package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/adk/v2/agent"
)

type adkContext = agent.Context

type testContext struct {
	adkContext
	context.Context
	user, id string
}

func (c testContext) AppName() string             { return "test" }
func (c testContext) UserID() string              { return c.user }
func (c testContext) SessionID() string           { return c.id }
func (c testContext) Deadline() (time.Time, bool) { return c.Context.Deadline() }
func (c testContext) Done() <-chan struct{}       { return c.Context.Done() }
func (c testContext) Err() error                  { return c.Context.Err() }
func (c testContext) Value(k any) any             { return c.Context.Value(k) }

func TestSharedSandboxAndLazySkills(t *testing.T) {
	var mu sync.Mutex
	creates := 0
	inits := map[string]int{}
	failNext := false
	var commands []string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/" {
			creates++
			fmt.Fprintf(w, `{"Result":{"Endpoint":%q}}`, fmt.Sprintf("%s/sandbox-%d", server.URL, creates))
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		command, _ := body["command"].(string)
		if strings.Contains(command, "sync_skills.py") {
			encoded := strings.Split(command, "'")[1]
			raw, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				t.Error(err)
			}
			var cfg map[string]string
			if err := json.Unmarshal(raw, &cfg); err != nil {
				t.Error(err)
			}
			if cfg["session_token"] != "test-token" {
				t.Error("STS missing")
			}
			inits[cfg["space_id"]]++
			if failNext {
				failNext = false
				fmt.Fprint(w, `{"success":true,"data":{"status":"completed","exit_code":1}}`)
				return
			}
			fmt.Fprint(w, `{"success":true,"data":{"status":"completed","exit_code":0,"stdout":"{\"catalog\":[]}"}}`)
			return
		}
		commands = append(commands, command)
		fmt.Fprint(w, `{"success":true,"data":{"status":"completed","exit_code":0}}`)
	}))
	defer server.Close()
	t.Setenv("AGENTKIT_TOOL_HOST", strings.TrimPrefix(server.URL, "http://"))
	t.Setenv("AGENTKIT_TOOL_SCHEME", "http")
	t.Setenv("VOLCENGINE_ACCESS_KEY", "test-ak")
	t.Setenv("VOLCENGINE_SECRET_KEY", "test-sk")
	t.Setenv("VOLCENGINE_SESSION_TOKEN", "test-token")
	m, _ := NewManager("tool-test", 1800)
	ctx := testContext{Context: context.Background(), user: "user", id: "one"}
	main := AgentSpec{Name: "main", SpaceID: "ss-main", WorkDir: "/home/gem/workspace-1"}
	child := AgentSpec{Name: "child", SpaceID: "ss-child", WorkDir: "/home/gem/workspace-2"}
	// Concurrent first entries still create and initialize only once.
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := m.withSandbox(ctx, main, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if creates != 1 || inits["ss-main"] != 1 || inits["ss-child"] != 0 {
		t.Fatalf("unexpected eager/repeated initialization: %d %v", creates, inits)
	}
	if _, err := m.withSandbox(ctx, child, nil); err != nil {
		t.Fatal(err)
	}
	if creates != 1 || inits["ss-child"] != 1 {
		t.Fatal("child did not reuse sandbox")
	}
	set, _ := newToolset(m, child)
	if _, err := set.bash(ctx, BashArgs{Command: "pwd"}); err != nil {
		t.Fatal(err)
	}
	if len(commands) != 1 || commands[0] != "cd '/home/gem/workspace-2' && bash -c 'pwd'" {
		t.Fatalf("workdir: %v", commands)
	}
	if set.file("skills/demo/SKILL.md") != "/home/gem/workspace-2/skills/demo/SKILL.md" {
		t.Fatal("relative file path")
	}
	b := m.session(ctx)
	b.expires = time.Now().Add(-time.Second)
	if _, err := m.withSandbox(ctx, child, nil); err != nil {
		t.Fatal(err)
	}
	if creates != 2 || inits["ss-child"] != 2 || inits["ss-main"] != 1 {
		t.Fatal("recreation did not lazily reset Agent state")
	}
	failNext = true
	if _, err := m.withSandbox(ctx, main, nil); err == nil {
		t.Fatal("failed bootstrap accepted")
	}
	if _, err := m.withSandbox(ctx, main, nil); err != nil {
		t.Fatal(err)
	}
	if inits["ss-main"] != 3 {
		t.Fatal("failed initialization was cached")
	}
	other := ctx
	other.user = "other-user"
	if _, err := m.withSandbox(other, main, nil); err != nil {
		t.Fatal(err)
	}
	if creates != 3 {
		t.Fatal("cross-user sandbox sharing")
	}
}
