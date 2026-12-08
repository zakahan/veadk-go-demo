package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"

	veagent "github.com/volcengine/veadk-go/v2/agent/llmagent"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/cmd/launcher"
	"google.golang.org/adk/v2/cmd/launcher/full"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	sandbox, err := NewSandbox(cfg)
	if err != nil {
		return err
	}
	prompt, err := os.ReadFile("prompt.md")
	if err != nil {
		return err
	}
	a, err := veagent.New(&veagent.Config{Config: llmagent.Config{
		Name: "sandbox_agent", Instruction: string(prompt), Toolsets: []tool.Toolset{sandbox},
	}})
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	l := full.NewLauncher()
	return l.Execute(ctx, &launcher.Config{
		AgentLoader:    agent.NewSingleLoader(a),
		SessionService: session.InMemoryService(),
	}, os.Args[1:])
}

func loadConfig() (SandboxConfig, error) {
	cfg := SandboxConfig{ToolID: os.Getenv("AGENTKIT_TOOL_ID"), Endpoint: os.Getenv("SANDBOX_ENDPOINT"), TTL: 1800}
	if value := os.Getenv("AGENTKIT_TOOL_TTL"); value != "" {
		ttl, err := strconv.Atoi(value)
		if err != nil || ttl < 60 || ttl > 86400 {
			return cfg, fmt.Errorf("AGENTKIT_TOOL_TTL must be 60..86400 seconds")
		}
		cfg.TTL = ttl
	}
	if value := os.Getenv("AGENTKIT_TOS_MOUNT_POINTS"); value != "" {
		if err := json.Unmarshal([]byte(value), &cfg.Mounts); err != nil {
			return cfg, fmt.Errorf("AGENTKIT_TOS_MOUNT_POINTS: %w", err)
		}
	}
	return cfg, nil
}
