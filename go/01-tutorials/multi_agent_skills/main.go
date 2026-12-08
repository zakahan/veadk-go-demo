package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path"
	"strconv"

	veagent "github.com/volcengine/veadk-go/v2/agent/llmagent"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/cmd/launcher"
	"google.golang.org/adk/v2/cmd/launcher/full"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"
)

type AgentSpec struct{ Name, Description, SpaceID, WorkDir, Prompt string }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ttl := 1800
	if value := os.Getenv("AGENTKIT_TOOL_TTL"); value != "" {
		var err error
		ttl, err = strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("AGENTKIT_TOOL_TTL must be an integer")
		}
	}
	manager, err := NewManager(os.Getenv("AGENTKIT_TOOL_ID"), ttl)
	if err != nil {
		return err
	}
	specs := []AgentSpec{
		{Name: "coordinator", Description: "拆解任务、调度子 Agent、汇总结果"},
		{Name: "analyst", Description: "分析数据，将结果写入共享目录"},
		{Name: "reporter", Description: "读取分析结果并生成报告"},
	}
	seenDirs := map[string]bool{}
	for i := range specs {
		prefix := fmt.Sprintf("AGENT_%d_", i+1)
		specs[i].SpaceID = os.Getenv(prefix + "SKILL_SPACE_ID")
		if specs[i].SpaceID == "" {
			return fmt.Errorf("%sSKILL_SPACE_ID is required", prefix)
		}
		dir := os.Getenv(prefix + "WORKDIR")
		if dir == "" {
			dir = fmt.Sprintf("/home/gem/workspace-%d", i+1)
		}
		dir = path.Clean(dir)
		if !path.IsAbs(dir) || dir == "/" {
			return fmt.Errorf("%sWORKDIR must be an absolute workspace path", prefix)
		}
		for other := range seenDirs {
			if dir == other || stringsHasPathPrefix(dir, other) || stringsHasPathPrefix(other, dir) {
				return fmt.Errorf("Agent work directories must be separate")
			}
		}
		seenDirs[dir] = true
		specs[i].WorkDir = dir
		prompt, err := os.ReadFile("prompts/" + specs[i].Name + ".md")
		if err != nil {
			return err
		}
		specs[i].Prompt = string(prompt)
	}
	analyst, err := newAgent(manager, specs[1])
	if err != nil {
		return err
	}
	reporter, err := newAgent(manager, specs[2])
	if err != nil {
		return err
	}
	root, err := newAgent(manager, specs[0], analyst, reporter)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return full.NewLauncher().Execute(ctx, &launcher.Config{AgentLoader: agent.NewSingleLoader(root), SessionService: session.InMemoryService()}, os.Args[1:])
}

func newAgent(m *Manager, spec AgentSpec, children ...agent.Agent) (agent.Agent, error) {
	tools, err := newToolset(m, spec)
	if err != nil {
		return nil, err
	}
	return veagent.New(&veagent.Config{Config: llmagent.Config{
		Name: spec.Name, Description: spec.Description, SubAgents: children, Toolsets: []tool.Toolset{tools},
		BeforeAgentCallbacks: []agent.BeforeAgentCallback{func(ctx agent.Context) (*genai.Content, error) {
			_, err := m.withSandbox(ctx, spec, nil)
			return nil, err
		}},
		InstructionProvider: func(ctx agent.ReadonlyContext) (string, error) {
			catalog, err := m.withSandbox(ctx, spec, nil)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s\n工作目录：%s。相对路径以此为基准，共享文件放 /home/gem/shared。\n先用 read_file 读取相关 Skill 的 SKILL.md，再执行其指令。沙箱重建后原工作文件可能丢失。\n可用 Skill：\n%s", spec.Prompt, spec.WorkDir, catalog["catalog"]), nil
		},
	}})
}
