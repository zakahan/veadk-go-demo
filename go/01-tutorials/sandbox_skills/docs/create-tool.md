# 创建沙箱 Tool 并挂载 Skill

本说明将原开通文档的操作步骤和配图整理到仓库中，无需访问飞书。
以下以 BytePlus AgentKit 控制台为例。创建的沙箱模板对应本 case 使用的 Tool，运行 Agent 时再由 CreateSession 创建会话实例。

## 1. 准备 TOS 中的 Skill

将展开后的 Skill 文件上传到 TOS，保留目录结构，例如：

```text
skills/
├── github/
│   ├── SKILL.md
│   └── scripts/
└── tos-file/
    ├── SKILL.md
    └── scripts/
```

挂载的是目录，不是 ZIP 文件。Skill 引用的脚本和其他文件也需要一并上传。

## 2. 创建沙箱模板

在 AgentKit 控制台进入 **Sandbox Templates**，选择 **Create sandbox template**。
创建方式选择 **Preset template → AIO Sandbox**，填写模板名称。
也可以使用基于 AIO Sandbox 开发、提供相同文件和 bash 接口的沙箱类型。

根据运行 Agent 的网络环境选择可访问的网络配置。原示例截图选择了 Public network。

![创建 AIO Sandbox 模板](images/create-sandbox.png)

## 3. 配置角色和 TOS 挂载

选择已有角色或通过控制台创建角色，确保角色可以访问待挂载的 TOS Bucket。
展开 **Storage resources**，开启 **TOS mount**，认证方式选择 **IAM Role**。

| 控制台字段 | 本例配置 | 说明 |
| --- | --- | --- |
| Bucket | `agentkit-platform-your-bucket` | 替换成自己的 Bucket；原控制台截图提示名称须以 `agentkit-platform-` 开头 |
| Bucket subdirectory | `/skills` | TOS 中存放 Skill 的目录 |
| Local directory | `/home/gem/skills` | 挂载到沙箱内的路径，与 `prompt.md` 中的 Skill 路径对应 |

下面的控制台截图标出了角色、Bucket、TOS 子目录和沙箱挂载目录：

![TOS 挂载配置：选择角色与 Bucket，设置 TOS 子目录和沙箱挂载路径](images/tos-mount.png)

以上配置会将 `skills/github/SKILL.md` 映射为沙箱中的 `/home/gem/skills/github/SKILL.md`。

## 4. 创建完成后获取 Tool ID

点击 **Create**，返回模板列表，从 **Name/ID** 一列复制完整的 Tool ID。
原文末图显示的是 `Creating`，此时尚未就绪；等状态变为 `Ready` 后再启动示例。

将配置填入本 case 的 `.env`：

```dotenv
CLOUD_PROVIDER=byteplus
AGENTKIT_TOOL_REGION=ap-southeast-1
AGENTKIT_TOOL_ID=your-tool-id
AGENTKIT_TOOL_TTL=1800
```

`your-tool-id` 替换为复制的完整 ID。地域需与创建 Tool 的地域一致。
同时填写模型配置和 BytePlus 凭证，详见 [环境变量模板](../.env.example)。

Tool 已经配置了 TOS 挂载，不需要再填写 `AGENTKIT_TOS_MOUNT_POINTS`。
修改 [prompt.md](../prompt.md) 中的 Skill 名称、描述和路径，使其与自己的 TOS 内容一致。

## 5. 启动并检查挂载

回到 case 目录，按 [README](../README.md#启动-adk-web) 启动 ADK Web。
可以先向 Agent 发送：

> 请用 bash 列出 /home/gem/skills，然后用 read_file 读取 /home/gem/skills/github/SKILL.md，说明这个 Skill 能做什么。

能读取文件表示挂载路径可用；执行 Skill 的业务操作还需要它对应的凭证，例如 GitHub 登录或 TOS 上传权限。
