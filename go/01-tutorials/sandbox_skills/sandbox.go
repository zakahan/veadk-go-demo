package main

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
	"strings"
	"sync"
	"time"

	"github.com/volcengine/veadk-go/v2/integrations/agentkit"
	"github.com/volcengine/veadk-go/v2/integrations/ve_sign"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

type TosMount struct{ BucketName, BucketPath, LocalMountPath string }
type SandboxConfig struct {
	ToolID   string
	TTL      int
	Mounts   []TosMount
	Endpoint string
}

// Sandbox lazily binds a separate sandbox to each ADK conversation.
type Sandbox struct {
	cfg        SandboxConfig
	client     *http.Client
	mu         sync.Mutex
	bindings   map[[3]string]sandboxBinding
	fixedOwner *[3]string
	tools      []tool.Tool
}

type sandboxBinding struct {
	endpoint string
	expires  time.Time
}

func NewSandbox(cfg SandboxConfig) (*Sandbox, error) {
	if cfg.Endpoint == "" && cfg.ToolID == "" {
		return nil, errors.New("set AGENTKIT_TOOL_ID or SANDBOX_ENDPOINT")
	}
	if cfg.TTL == 0 {
		cfg.TTL = 1800
	}
	if cfg.TTL < 60 || cfg.TTL > 86400 {
		return nil, errors.New("ttl must be 60..86400 seconds")
	}
	s := &Sandbox{cfg: cfg, bindings: make(map[[3]string]sandboxBinding), client: &http.Client{
		Timeout: 70 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	constructors := []func() (tool.Tool, error){
		func() (tool.Tool, error) {
			return functiontool.New(functiontool.Config{Name: "bash", Description: "Execute a command in the sandbox (maximum 60 seconds)."}, s.bash)
		},
		func() (tool.Tool, error) {
			return functiontool.New(functiontool.Config{Name: "read_file", Description: "Read a UTF-8 file in the sandbox."}, s.readFile)
		},
		func() (tool.Tool, error) {
			return functiontool.New(functiontool.Config{Name: "write_file", Description: "Write a UTF-8 file in the sandbox."}, s.writeFile)
		},
		func() (tool.Tool, error) {
			return functiontool.New(functiontool.Config{Name: "edit_file", Description: "Replace exact text in a sandbox file."}, s.editFile)
		},
	}
	for _, makeTool := range constructors {
		t, err := makeTool()
		if err != nil {
			return nil, err
		}
		s.tools = append(s.tools, t)
	}
	return s, nil
}
func (s *Sandbox) Name() string                                     { return "SandboxToolset" }
func (s *Sandbox) Tools(agent.ReadonlyContext) ([]tool.Tool, error) { return s.tools, nil }
func (s *Sandbox) getEndpoint(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [3]string{"live-test", "", ""}
	if ac, ok := ctx.(agent.ReadonlyContext); ok {
		key = [3]string{ac.AppName(), ac.UserID(), ac.SessionID()}
	}
	if s.cfg.Endpoint != "" {
		if s.fixedOwner != nil && *s.fixedOwner != key {
			return "", errors.New("SANDBOX_ENDPOINT is bound to another conversation; use tool_id for multiple sessions")
		}
		s.fixedOwner = &key
		return s.cfg.Endpoint, nil
	}
	for k, binding := range s.bindings {
		if !time.Now().Before(binding.expires) {
			delete(s.bindings, k)
		}
	}
	if binding, ok := s.bindings[key]; ok {
		return binding.endpoint, nil
	}
	c, err := agentkit.NewClient(nil, agentkit.WithDoRequest(func(req ve_sign.VeRequest) ([]byte, error) {
		return req.DoRequestWithContext(ctx, s.client)
	}))
	if err != nil {
		return "", err
	}
	body := map[string]any{"ToolId": s.cfg.ToolID, "Ttl": s.cfg.TTL, "TtlUnit": "second", "Envs": []any{}, "Metadata": []any{}}
	if len(s.cfg.Mounts) > 0 {
		body["TosMountPoints"] = s.cfg.Mounts
	}
	started := time.Now()
	response, err := c.Do("CreateSession", body)
	if err != nil {
		return "", errors.New("CreateSession request failed")
	}
	if meta, ok := response["ResponseMetadata"].(map[string]any); ok && meta["Error"] != nil {
		return "", errors.New("CreateSession rejected by AgentKit")
	}
	result, _ := response["Result"].(map[string]any)
	endpoint, _ := result["Endpoint"].(string)
	if endpoint == "" {
		return "", errors.New("CreateSession returned no Endpoint")
	}
	s.bindings[key] = sandboxBinding{endpoint, started.Add(time.Duration(s.cfg.TTL) * time.Second)}
	return endpoint, nil
}

func (s *Sandbox) call(ctx context.Context, route string, body any) (map[string]any, error) {
	endpoint, err := s.getEndpoint(ctx)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Fragment != "" {
		return nil, errors.New("invalid sandbox endpoint")
	}
	u.Path = strings.TrimRight(u.Path, "/") + route
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("invalid sandbox request")
	}
	req.Header.Set("Content-Type", "application/json")
	if key := os.Getenv("SANDBOX_API_KEY"); key != "" {
		req.Header.Set("X-API-Key", key)
	}
	resp, err := s.client.Do(req)
	// Transport errors may contain the signed URL. Never expose it or retry an uncertain operation.
	if err != nil {
		return nil, errors.New("sandbox request failed or timed out; execution may have completed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sandbox HTTP %d", resp.StatusCode)
	}
	const maxResponse = 1 << 20
	raw, err = io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxResponse {
		return nil, errors.New("sandbox response exceeds 1 MiB")
	}
	var result struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if !result.Success {
		return nil, errors.New("sandbox operation failed")
	}
	return result.Data, nil
}

type BashArgs struct {
	Command string `json:"command"`
}
type ReadArgs struct {
	Path string `json:"path"`
}
type WriteArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}
type EditArgs struct {
	Path string `json:"path"`
	Old  string `json:"old_string"`
	New  string `json:"new_string"`
}

func (s *Sandbox) bash(ctx agent.Context, a BashArgs) (map[string]any, error) {
	return s.call(ctx, "/v1/bash/exec", map[string]any{"command": a.Command, "async_mode": false, "hard_timeout": 60, "max_output_length": 50000})
}
func (s *Sandbox) readFile(ctx agent.Context, a ReadArgs) (map[string]any, error) {
	return s.call(ctx, "/v1/file/read", map[string]any{"file": a.Path})
}
func (s *Sandbox) writeFile(ctx agent.Context, a WriteArgs) (map[string]any, error) {
	return s.call(ctx, "/v1/file/write", map[string]any{"file": a.Path, "content": a.Content})
}
func (s *Sandbox) editFile(ctx agent.Context, a EditArgs) (map[string]any, error) {
	return s.call(ctx, "/v1/file/str_replace_editor", map[string]any{"command": "str_replace", "path": a.Path, "old_str": a.Old, "new_str": a.New})
}
