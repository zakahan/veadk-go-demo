package main

import "testing"

func TestEnvironmentConfig(t *testing.T) {
	t.Setenv("AGENTKIT_TOOL_ID", "test-tool")
	t.Setenv("AGENTKIT_TOOL_TTL", "120")
	t.Setenv("SANDBOX_ENDPOINT", "")
	t.Setenv("AGENTKIT_TOS_MOUNT_POINTS", `[{"BucketName":"bucket","LocalMountPath":"/home/gem/skills"}]`)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ToolID != "test-tool" || cfg.TTL != 120 || len(cfg.Mounts) != 1 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	t.Setenv("AGENTKIT_TOOL_TTL", "")
	cfg, err = loadConfig()
	if err != nil || cfg.TTL != 1800 {
		t.Fatalf("default TTL: %d, %v", cfg.TTL, err)
	}
	for _, value := range []string{"invalid", "0", "59", "86401"} {
		t.Setenv("AGENTKIT_TOOL_TTL", value)
		if _, err := loadConfig(); err == nil {
			t.Fatalf("accepted invalid TTL %q", value)
		}
	}
	t.Setenv("AGENTKIT_TOOL_TTL", "120")
	t.Setenv("AGENTKIT_TOS_MOUNT_POINTS", "invalid")
	if _, err := loadConfig(); err == nil {
		t.Fatal("accepted malformed mount configuration")
	}
}
