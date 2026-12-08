# 多 Agent 共用沙箱，进入节点时动态拉取 Skill

一个主 Agent 挂两个子 Agent，三者都有 `bash`、`read_file`、`write_file`、`edit_file`。
同一 ADK 会话共用一个 AIO 沙箱；每个 Agent 在 `BeforeAgentCallbacks` 中按需拉取自己的 Skill Space。
采用极简调用架构：`CreateSession` 同步返回 Endpoint，数据面使用同步 POST，沙箱由 TTL 回收。

| Agent | 职责 | Skill Space 环境变量 | 默认工作目录 |
| --- | --- | --- | --- |
| `coordinator` | 拆解任务、调度和汇总 | `AGENT_1_SKILL_SPACE_ID` | `/home/gem/workspace-1` |
| `analyst` | 数据分析 | `AGENT_2_SKILL_SPACE_ID` | `/home/gem/workspace-2` |
| `reporter` | 生成报告 | `AGENT_3_SKILL_SPACE_ID` | `/home/gem/workspace-3` |

目录可通过 `AGENT_N_WORKDIR` 自定义，与 Agent 名称无关。各自的 Skill 放在工作目录的 `skills/` 下，共享结果放 `/home/gem/shared`。

## 调用时序

下面以主 Agent 调度 analyst 为例；reporter 只有实际被调度进入时才初始化。

```mermaid
sequenceDiagram
    autonumber
    actor U as 用户 / ADK Web
    participant A as 当前 Agent
    participant H as BeforeAgent hook / 共享 Manager
    participant C as AgentKit 控制面
    participant S as 同一会话的 AIO 沙箱
    participant K as Skill Space / TOS

    U->>A: 提交任务，进入 coordinator
    A->>H: 执行 BeforeAgentCallbacks
    alt 当前会话没有沙箱，或 TTL 已到期
        H->>C: CreateSession(ToolId, Ttl)
        C-->>H: 同步返回带鉴权的 Endpoint
        Note over H: 按 app / user / session 绑定，重置各 Agent 初始化记录
    end
    alt 当前 Agent 尚未初始化
        H->>S: POST bash/exec：内置脚本 + 短期 STS + Space ID + 工作目录
        S->>K: ListSkillsBySpaceId
        K-->>S: Skill 元数据及 TOS 对象路径
        S->>K: 使用 STS 下载 Skill ZIP
        K-->>S: Skill 文件
        Note over S: 解压到当前工作目录的 skills/，全部成功后发布
        S-->>H: 返回 Skill 名称、描述和沙箱路径
        Note over H: 记录当前 Agent 初始化成功
    end
    H-->>A: hook 完成
    Note over A: InstructionProvider 注入当前 Agent 的 Skill 列表，开始模型推理
    A->>S: 经 Toolset 读取 SKILL.md、执行脚本或操作文件
    S-->>A: 工具结果
    A->>A: 按需 transfer 到 analyst
    A->>H: analyst 的 BeforeAgentCallbacks
    Note over H,S: 复用同一 Endpoint，仅初始化 analyst 的 workspace-2/skills
    H->>S: 内置脚本 + STS + analyst 的 Space ID 和目录
    S->>K: 查询并下载 analyst 的 Skill
    K-->>S: Skill 文件
    S-->>H: analyst 的 Skill 列表
    H-->>A: analyst 开始执行
    A->>S: 分析数据，将结果写入 /home/gem/shared
    S-->>A: 分析结果和文件路径
    A->>A: transfer 回 coordinator，按需继续调度 reporter
    A-->>U: 最终结果
    Note over C,S: TTL 到期自动回收；之后进入 Agent 时重新创建并初始化
```

## 1. 准备带同步脚本的镜像

本 case 以指定镜像为基础，只增加 TOS SDK 和同步脚本，保留原 `/opt/gem/run.sh` 入口：

```text
enterprise-public-ap-southeast-1.cr.volces.com/vefaas-public/agentkit-sandbox:all-in-one-1.1.6
```

在当前目录构建并推送到自己的镜像仓库：

```bash
export DEMO_IMAGE=your-registry/your-namespace/multi-agent-skills:demo
# 将上面的地址替换为自己可推送、AgentKit 可拉取的仓库地址
docker build -t "$DEMO_IMAGE" image/
docker push "$DEMO_IMAGE"
```

在 AgentKit 创建自定义 AIO Sandbox Tool，使用这个派生镜像，将 Tool ID 填入 `.env`。
本方案不挂载 TOS，也不在容器启动时设置全局 `SKILL_SPACE_ID`。同步脚本路径为 `/opt/agentkit-demo/sync_skills.py`，只在节点进入时由 hook 调用。

## 2. 配置三个 Agent

```bash
cp .env.example .env
# 编辑 .env，填写模型、Tool ID、STS 和三个 Skill Space ID
set -a
source .env
set +a
```

- `AGENTKIT_TOOL_ID`、`CLOUD_PROVIDER`、`AGENTKIT_TOOL_REGION`、`AGENTKIT_TOOL_TTL` 控制沙箱环境。
- `AGENT_1/2/3_SKILL_SPACE_ID` 分别配置三个节点，允许指向不同 Space。
- `AGENT_1/2/3_WORKDIR` 配置工作目录；不能相同，也不能互相嵌套。
- 本地运行时，`VOLCENGINE_ACCESS_KEY`、`VOLCENGINE_SECRET_KEY`、`VOLCENGINE_SESSION_TOKEN` 配置同一组有效的短期 STS，具有创建会话、查询 Skill Space 和读取对应 TOS 对象的权限。
- 部署到 Runtime 时，可使用角色挂载的 `/var/run/secrets/iam/credential`；不填写环境变量或 SDK 配置中的 AK/SK，VeADK 会回退读取该文件。每次创建沙箱或初始化 Skill 时重新读取，由平台负责凭证轮换。
- `MODEL_AGENT_NAME`、`MODEL_AGENT_API_KEY` 配置模型，支持通过 `MODEL_AGENT_API_BASE` 指定端点。

三个节点的提示词分别在 `prompts/coordinator.md`、`prompts/analyst.md`、`prompts/reporter.md`。
Skill 清单由沙箱内脚本从 Skill Space 查询后返回，不需要手填到提示词。

## 3. 启动 ADK Web

```bash
go run . web api webui
```

打开 http://localhost:8080/ui/，选择 `coordinator`。
端口被占用时：

```bash
go run . web -port 8081 api -webui_address localhost:8081 \
  webui -api_server_address http://localhost:8081/api
```

可以用一个简单任务观察节点切换和共享文件：

> 请让 analyst 分析数列 10、20、30，将统计结果写到共享目录；然后让 reporter 根据这个文件生成一份 Markdown 报告，最后汇总报告位置。

只有主 Agent 处理的任务不会下载子 Agent 的 Skill。子 Agent 执行完后通过 ADK 的 transfer 返回主 Agent，继续调度或汇总。

## 实现

| 文件 | 用途 |
| --- | --- |
| `main.go` | 定义主子 Agent、BeforeAgent hook、InstructionProvider 和 ADK Web |
| `sandbox.go` | 共享会话沙箱、按 Agent 初始化、四个工具与工作目录映射 |
| `image/sync_skills.py` | 查询 Skill Space、用 STS 从 TOS 下载、校验 ZIP 并发布 Skill 目录 |
| `image/Dockerfile` | 基于指定 AIO 镜像添加内置同步脚本 |
| `prompts/` | 三个 Agent 的职责与协作方式 |

hook 每次进入 Agent 都触发，但下载仅在该沙箱首次初始化当前 Agent 时进行。
`InstructionProvider` 读取对应 Skill 清单；工具执行前也检查绑定，处理会话执行期间的 TTL 过期。
同一会话的初始化与工具执行串行，避免并发重复创建或下载；不同会话使用独立锁和沙箱。
失败不会标记初始化完成。脚本在临时目录完成所有下载后才发布 `skills/`，重试不会读到半套 Skill。
已初始化的 Skill 在当前沙箱内保持快照；更新 Skill Space 后，新建会话即可拉取新版本。

STS 只通过后端 bootstrap 请求传给脚本的 stdin，不进入模型提示词或 ADK 工具事件，也不写入镜像和 Skill 文件。
bootstrap 使用 bash 管道，沙箱侧仍能接触这组短期凭证。同一沙箱中的目录是协作约定，不是权限隔离。
本地通过环境变量提供 STS 时，到期后更新 `.env` 并重启；Runtime 挂载凭证模式会在下一次取凭证时读取文件中的当前值。Skill 拉取使用 Runtime 传入的 STS，不依赖 Tool 自身的角色凭证。ADK 会话与绑定保存在进程内存，旧沙箱由 TTL 回收。

## 本地验证

```bash
go test -race ./...
go vet ./...
python3 -m unittest discover -s image -v
```

测试覆盖会话共享与跨用户隔离、按需初始化、并发去重、TTL 重建、失败重试、工作目录映射，以及 ZIP 路径校验与原子发布。

## 云端实测

2026-12-08 使用 BytePlus Tool、基于 AIO 1.1.6 的派生镜像和真实模型，通过 ADK Web API 验证通过（当时基础镜像来自 cn-beijing 仓库；当前已改为上述 ap-southeast-1 仓库地址，尚未重新构建验证）：

- 云端集成测试：三个 Agent 共用一个沙箱，分别加载 8、0、7 个 Skill；Skill 文件读取、共享文件读写、重复进入均正常。
- 完整协作：`coordinator → analyst → coordinator → reporter → coordinator`，四次模型驱动的转交成功。三个 Agent 的实际工作目录分别为 `/home/gem/workspace-1`、`/home/gem/workspace-2`、`/home/gem/workspace-3`。
- analyst 对数列 10、20、30 生成 `analysis.json`（数量 3、总和 60、平均值 20）；reporter 读取后生成 `/home/gem/shared/report.md`，主 Agent 读回并汇总。
- 实际 Skill 执行：reporter 读取已下载的 `SKILL.md`，按指令读取同目录的 `marker.txt`，写入共享结果文件；主 Agent 读回内容一致。该轮仅调度 reporter。

使用自己的 `.env` 配置后，可运行云端集成测试（会创建 TTL 为 600 秒的沙箱）：

```bash
set -a
source .env
set +a
LIVE_MULTI_AGENT=1 go test -run '^TestLiveMultiAgentSandbox$' -v -count=1
```
