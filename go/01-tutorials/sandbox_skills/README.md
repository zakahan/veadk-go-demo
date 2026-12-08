# Sandbox Skills

一个 VeADK Go Agent，挂载本 case 的 `SandboxToolset`：`bash`、`read_file`、`write_file`、`edit_file`。
使用正式发布的 `veadk-go/v2 v2.0.0`，不依赖 PR #104。需要 Go 1.26.5（支持自动下载工具链）。

## 调用时序

采用极简调用架构：首次调用工具时创建沙箱，同一 ADK 会话复用 Endpoint；Skill 通过 TOS 挂载到 `/home/gem/skills`。

```mermaid
sequenceDiagram
    autonumber
    actor U as 用户 / ADK Web
    participant A as Go Agent / 模型
    participant T as SandboxToolset
    participant C as AgentKit 控制面
    participant S as AIO 沙箱
    participant O as TOS

    Note over A: 启动时读取 prompt.md（提示词及 Skill 列表）
    U->>A: 提交任务
    A->>T: read_file：读取对应 SKILL.md
    alt 当前 ADK 会话尚无沙箱，或 TTL 已到期
        T->>C: CreateSession(ToolId, Ttl, 可选 TosMountPoints)
        C->>S: 创建沙箱，应用 Tool 配置或请求中的挂载参数
        S->>O: 挂载 Skill 目录到 /home/gem/skills
        O-->>S: Skill 文件可访问
        C-->>T: 同步返回带鉴权的 Endpoint
        Note over T: 按 app / user / session 保存绑定，无需 GetSession 轮询
    else 沙箱仍有效
        Note over T: 复用当前会话的 Endpoint
    end
    T->>S: POST /v1/file/read
    S-->>T: SKILL.md 内容
    T-->>A: 工具结果
    loop 模型按照 Skill 指令执行任务
        A->>T: bash / read_file / write_file / edit_file
        T->>S: 对应数据面接口，单次同步 POST
        S-->>T: 执行结果
        T-->>A: 工具结果
    end
    A-->>U: 最终回答
    Note over C,S: TTL 到期自动回收；下次调用工具时重新创建
```

## 准备沙箱 Tool

首次使用请先阅读本地的 [创建沙箱 Tool 并挂载 Skill](docs/create-tool.md)，完成 AIO Sandbox 模板创建、角色选择、TOS 挂载和 Tool ID 配置。

## 启动 ADK Web

在本目录执行：

```bash
cp .env.example .env
# 编辑 .env，填写模型与沙箱凭证
set -a
source .env
set +a
go run . web api webui
```

浏览器打开 http://localhost:8080/ui/，选择 `sandbox_agent` 对话。终端会输出实际访问地址。
这是 ADK Go 的 Web launcher 启动方式；Python 的 `adk web` 命令不能直接加载 Go Agent。
也可以用 `go run . console` 启动终端交互。

`.env.example` 默认展示 BytePlus 配置，请填写自己的 Tool ID；本示例使用的 Skill 挂载路径为：

- `/home/gem/skills/github/SKILL.md`
- `/home/gem/skills/tos-file/SKILL.md`

两份文件均已在真实沙箱读取。GitHub/TOS 的业务操作还需要相应授权。

## 运行效果

下面展示 ADK Web 中的实际对话：Agent 通过 `bash` 执行 `pwd`、检查 `/home/gem/skills` 并读取 Skill 文件，再说明可用 Skill 及所在目录。

![ADK Web：sandbox_agent 调用沙箱工具并查询 Skill](docs/images/adk-web.png)

## 文件

| 文件 | 用途 |
| --- | --- |
| `main.go` | 定义 Agent，挂载 Toolset，启动 ADK launcher |
| `sandbox.go` | 四个工具、按 ADK 会话创建和复用沙箱 |
| `prompt.md` | Agent 提示词及 Skill 名称、描述和路径 |
| `.env.example` | 模型、云平台、Tool ID、TTL 和凭证模板 |

## 会话与 Skill

运行配置全部通过环境变量提供：

- `CLOUD_PROVIDER`：BytePlus 填 `byteplus`；火山填 `volcengine`。
- `AGENTKIT_TOOL_REGION`：如 `ap-southeast-1` 或 `cn-beijing`。
- `AGENTKIT_TOOL_ID`：对应环境的 Tool ID。
- `AGENTKIT_TOOL_TTL`：沙箱 TTL，单位秒，默认 1800，范围 60～86400。

`.env` 通过上面的 `source` 命令导入，程序读取进程环境变量。
首次调用工具时执行 CreateSession，以 ADK 的 app/user/session 区分沙箱。TTL 到期后重新创建，旧文件可能丢失。
删除 Web 会话或退出程序后，沙箱由 TTL 回收；对话和沙箱绑定仅保存在内存中。

`SANDBOX_ENDPOINT` 可连接已有沙箱，仅允许一个对话使用；多会话请配置 Tool ID 并清空该变量。

提示词和 Skill 列表统一在 `prompt.md` 中维护，启动时直接作为 Agent 的 Instruction 读取。
修改后重启程序生效。模型需要某个 Skill 时，先读取对应 `SKILL.md`，再执行其中的指令。
工作目录由用户要求或 Skill 指令决定，未指定时先用 `pwd` 确认。

Tool 已配置挂载时，无需额外参数。需要在 CreateSession 时指定挂载，可设置环境变量：

```bash
export AGENTKIT_TOS_MOUNT_POINTS='[{"BucketName":"your-bucket","BucketPath":"skills/","LocalMountPath":"/home/gem/skills"}]'
```

已有 Endpoint 模式不会重新应用挂载参数。
所有工具只访问远端沙箱；bash 单次同步 POST，最长 60 秒，不自动重试结果不确定的操作。

## 验证

```bash
go test ./...
go vet ./...
# 使用真实凭证创建 TTL=60 秒的沙箱，验证四个接口
LIVE_SANDBOX=1 AGENTKIT_TOOL_ID=your-tool-id go test -count=1 -run TestLiveSandbox -v
```

已验证火山与 BytePlus 的 CreateSession 和四个数据面接口，并在 ADK Web 中完成真实模型调用沙箱工具、读取 Skill 文件并返回结果的验证。
