package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/volcengine/veadk-go/v2/integrations/agentkit"
	"os"
	"testing"
	"time"
)

// Explicitly opt in: creates a sandbox that expires after ten minutes.
func TestLiveMultiAgentSandbox(t *testing.T) {
	if os.Getenv("LIVE_MULTI_AGENT") != "1" {
		t.Skip("set LIVE_MULTI_AGENT=1 with real Tool/Space IDs and STS")
	}
	m, err := NewManager(os.Getenv("AGENTKIT_TOOL_ID"), 600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	ac := testContext{Context: ctx, user: "live-test", id: fmt.Sprintf("live-%d", time.Now().UnixNano())}
	var endpoint string
	for i := 1; i <= 3; i++ {
		spec := AgentSpec{Name: fmt.Sprintf("agent%d", i), SpaceID: os.Getenv(fmt.Sprintf("AGENT_%d_SKILL_SPACE_ID", i)), WorkDir: fmt.Sprintf("/home/gem/workspace-%d", i)}
		result, err := m.withSandbox(ac, spec, nil)
		if err != nil {
			diagnoseBootstrap(t, m, ac, spec)
			t.Fatalf("agent %d bootstrap: %v", i, err)
		}
		b := m.session(ac)
		if i == 1 {
			endpoint = b.endpoint
		} else if b.endpoint != endpoint {
			t.Fatal("Agents do not share the same sandbox")
		}
		if len(b.catalogs) != i {
			t.Fatalf("initialized Agents: %d; want %d", len(b.catalogs), i)
		}
		var catalog []map[string]string
		if err := json.Unmarshal([]byte(result["catalog"].(string)), &catalog); err != nil {
			t.Fatal(err)
		}
		toolset, err := newToolset(m, spec)
		if err != nil {
			t.Fatal(err)
		}
		for _, skill := range catalog {
			content, err := toolset.read(ac, ReadArgs{Path: skill["path"] + "/SKILL.md"})
			if err != nil || content["content"] == "" {
				t.Fatalf("read Skill %s: %v", skill["name"], err)
			}
			t.Logf("agent %d: read Skill %s", i, skill["name"])
		}
		if i == 1 {
			if _, err := toolset.write(ac, WriteArgs{Path: "/home/gem/shared/live-check.txt", Content: "shared-sandbox-ok"}); err != nil {
				t.Fatal(err)
			}
		} else {
			data, err := toolset.read(ac, ReadArgs{Path: "/home/gem/shared/live-check.txt"})
			if err != nil || data["content"] != "shared-sandbox-ok" {
				t.Fatalf("cross-Agent shared file failed: %v", err)
			}
		}
		if _, err := m.withSandbox(ac, spec, nil); err != nil {
			t.Fatal(err)
		}
		t.Logf("agent %d initialized; %d Skills; shared sandbox and repeat entry OK", i, len(catalog))
	}
}

func diagnoseBootstrap(t *testing.T, m *Manager, ctx testContext, spec AgentSpec) {
	t.Helper()
	endpoint := m.session(ctx).endpoint
	if endpoint == "" {
		return
	}
	ak, sk, h, err := agentkit.Credentials(nil)
	if err != nil {
		return
	}
	service, region, host, scheme := agentkit.EndpointConfig()
	cfg := map[string]string{"access_key": ak, "secret_key": sk, "session_token": h["X-Security-Token"], "space_id": spec.SpaceID, "work_dir": spec.WorkDir, "api_endpoint": scheme + "://" + host, "region": region, "service": service, "tos_endpoint": "https://tos-" + region + ".bytepluses.com"}
	raw, _ := json.Marshal(cfg)
	script := `import json,sys,runpy,traceback
cfg=json.load(sys.stdin)
try:
    module=runpy.run_path("/opt/agentkit-demo/sync_skills.py")
    module["sync"](cfg)
    print("sync succeeded on diagnostic retry")
except Exception as e:
    print("exception:",type(e).__name__)
    for attr in ("status_code","code"):
        value=getattr(e,attr,None)
        if isinstance(value,(str,int)): print(attr,value)
    if type(e) in (KeyError,ValueError,ModuleNotFoundError): print("detail:",str(e))
    for f in traceback.extract_tb(e.__traceback__): print(f.filename,f.lineno,f.name)
`
	command := "printf %s " + shellQuote(base64.StdEncoding.EncodeToString(raw)) + " | base64 -d | python3 -c " + shellQuote(script)
	data, err := m.post(ctx, endpoint, "/v1/bash/exec", map[string]any{"command": command, "async_mode": false, "hard_timeout": 180, "max_output_length": 10000})
	if err != nil {
		t.Log("diagnostic request failed")
		return
	}
	t.Logf("bootstrap diagnostic: %s", data["stdout"])
}
