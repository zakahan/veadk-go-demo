package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/volcengine/veadk-go/v2/integrations/agentkit"
	"github.com/volcengine/veadk-go/v2/integrations/ve_sign"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

// Each ADK conversation owns one sandbox and its per-Agent initialization records.
type binding struct {
	mu       sync.Mutex
	endpoint string
	expires  time.Time
	catalogs map[AgentSpec]string
}
type Manager struct {
	toolID   string
	ttl      int
	client   *http.Client
	mu       sync.Mutex
	sessions map[[3]string]*binding
}

func NewManager(toolID string, ttl int) (*Manager, error) {
	if toolID == "" {
		return nil, errors.New("AGENTKIT_TOOL_ID is required")
	}
	if ttl < 60 || ttl > 86400 {
		return nil, errors.New("AGENTKIT_TOOL_TTL must be 60..86400 seconds")
	}
	return &Manager{toolID: toolID, ttl: ttl, sessions: make(map[[3]string]*binding), client: &http.Client{Timeout: 190 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (m *Manager) session(ctx agent.ReadonlyContext) *binding {
	key := [3]string{ctx.AppName(), ctx.UserID(), ctx.SessionID()}
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.sessions[key]
	if b == nil {
		b = &binding{}
		m.sessions[key] = b
	}
	return b
}

// Serialize initialization and tool execution within a conversation. Different conversations run independently.
func (m *Manager) withSandbox(ctx agent.ReadonlyContext, spec AgentSpec, op func(string) (map[string]any, error)) (map[string]any, error) {
	b := m.session(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.endpoint == "" || !time.Now().Before(b.expires) {
		c, err := agentkit.NewClient(nil, agentkit.WithDoRequest(func(req ve_sign.VeRequest) ([]byte, error) { return req.DoRequestWithContext(ctx, m.client) }))
		if err != nil {
			return nil, err
		}
		started := time.Now()
		result, err := c.Do("CreateSession", map[string]any{"ToolId": m.toolID, "Ttl": m.ttl, "TtlUnit": "second", "Envs": []any{}, "Metadata": []any{}})
		if err != nil {
			return nil, errors.New("CreateSession request failed")
		}
		if meta, ok := result["ResponseMetadata"].(map[string]any); ok && meta["Error"] != nil {
			return nil, errors.New("CreateSession rejected")
		}
		data, _ := result["Result"].(map[string]any)
		endpoint, _ := data["Endpoint"].(string)
		if endpoint == "" {
			return nil, errors.New("CreateSession returned no Endpoint")
		}
		b.endpoint = endpoint
		b.expires = started.Add(time.Duration(m.ttl) * time.Second)
		b.catalogs = make(map[AgentSpec]string)
	}
	catalog, ok := b.catalogs[spec]
	if !ok {
		var err error
		catalog, err = m.initialize(ctx, b.endpoint, spec)
		if err != nil {
			return nil, err
		}
		b.catalogs[spec] = catalog
	}
	if op != nil {
		return op(b.endpoint)
	}
	return map[string]any{"catalog": catalog}, nil
}

func shellQuote(value string) string                 { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
func stringsHasPathPrefix(value, prefix string) bool { return strings.HasPrefix(value, prefix+"/") }

func (m *Manager) initialize(ctx context.Context, endpoint string, spec AgentSpec) (string, error) {
	ak, sk, headers, err := agentkit.Credentials(nil)
	if err != nil {
		return "", err
	}
	token := headers["X-Security-Token"]
	if token == "" {
		return "", errors.New("Skill initialization requires short-lived VOLCENGINE_SESSION_TOKEN")
	}
	service, region, host, scheme := agentkit.EndpointConfig()
	payload := map[string]string{"access_key": ak, "secret_key": sk, "session_token": token, "space_id": spec.SpaceID, "work_dir": spec.WorkDir, "api_endpoint": scheme + "://" + host, "region": region, "service": service, "tos_endpoint": os.Getenv("TOS_ENDPOINT")}
	if payload["tos_endpoint"] == "" {
		suffix := "volces.com"
		if os.Getenv("CLOUD_PROVIDER") == "byteplus" {
			suffix = "bytepluses.com"
		}
		payload["tos_endpoint"] = "https://tos-" + region + "." + suffix
	}
	raw, _ := json.Marshal(payload)
	// This bootstrap runs directly, outside model tools/events. Never log the request or return its echoed command.
	command := "printf %s " + shellQuote(base64.StdEncoding.EncodeToString(raw)) + " | base64 -d | python3 /opt/agentkit-demo/sync_skills.py"
	data, err := m.post(ctx, endpoint, "/v1/bash/exec", map[string]any{"command": command, "async_mode": false, "hard_timeout": 180, "max_output_length": 50000})
	if err != nil {
		return "", errors.New("Skill bootstrap request failed")
	}
	if code, ok := data["exit_code"].(float64); !ok || code != 0 || data["status"] != "completed" {
		return "", errors.New("Skill bootstrap failed; check Space ID, STS permissions and sandbox image")
	}
	output, _ := data["stdout"].(string)
	var result struct {
		Catalog []map[string]string `json:"catalog"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil || result.Catalog == nil {
		return "", errors.New("invalid Skill catalog response")
	}
	catalog, _ := json.Marshal(result.Catalog)
	return string(catalog), nil
}

func (m *Manager) post(ctx context.Context, endpoint, route string, body any) (map[string]any, error) {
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
	resp, err := m.client.Do(req)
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

type sandboxToolset struct {
	manager *Manager
	spec    AgentSpec
	tools   []tool.Tool
}

func (s *sandboxToolset) Name() string                                     { return "SandboxToolset" }
func (s *sandboxToolset) Tools(agent.ReadonlyContext) ([]tool.Tool, error) { return s.tools, nil }
func newToolset(m *Manager, spec AgentSpec) (*sandboxToolset, error) {
	s := &sandboxToolset{manager: m, spec: spec}
	constructors := []func() (tool.Tool, error){
		func() (tool.Tool, error) {
			return functiontool.New(functiontool.Config{Name: "bash", Description: "Run a command in this Agent's sandbox working directory."}, s.bash)
		},
		func() (tool.Tool, error) {
			return functiontool.New(functiontool.Config{Name: "read_file", Description: "Read a sandbox file; relative paths use this Agent's working directory."}, s.read)
		},
		func() (tool.Tool, error) {
			return functiontool.New(functiontool.Config{Name: "write_file", Description: "Write a sandbox file."}, s.write)
		},
		func() (tool.Tool, error) {
			return functiontool.New(functiontool.Config{Name: "edit_file", Description: "Replace exact text in a sandbox file."}, s.edit)
		},
	}
	for _, f := range constructors {
		t, err := f()
		if err != nil {
			return nil, err
		}
		s.tools = append(s.tools, t)
	}
	return s, nil
}
func (s *sandboxToolset) call(ctx agent.Context, route string, body any) (map[string]any, error) {
	return s.manager.withSandbox(ctx, s.spec, func(endpoint string) (map[string]any, error) { return s.manager.post(ctx, endpoint, route, body) })
}
func (s *sandboxToolset) file(value string) string {
	if path.IsAbs(value) {
		return path.Clean(value)
	}
	return path.Join(s.spec.WorkDir, value)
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

func (s *sandboxToolset) bash(ctx agent.Context, a BashArgs) (map[string]any, error) {
	return s.call(ctx, "/v1/bash/exec", map[string]any{"command": "cd " + shellQuote(s.spec.WorkDir) + " && bash -c " + shellQuote(a.Command), "async_mode": false, "hard_timeout": 60, "max_output_length": 50000})
}
func (s *sandboxToolset) read(ctx agent.Context, a ReadArgs) (map[string]any, error) {
	return s.call(ctx, "/v1/file/read", map[string]any{"file": s.file(a.Path)})
}
func (s *sandboxToolset) write(ctx agent.Context, a WriteArgs) (map[string]any, error) {
	return s.call(ctx, "/v1/file/write", map[string]any{"file": s.file(a.Path), "content": a.Content})
}
func (s *sandboxToolset) edit(ctx agent.Context, a EditArgs) (map[string]any, error) {
	return s.call(ctx, "/v1/file/str_replace_editor", map[string]any{"command": "str_replace", "path": s.file(a.Path), "old_str": a.Old, "new_str": a.New})
}
