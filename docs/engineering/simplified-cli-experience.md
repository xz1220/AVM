# 简化 CLI 体验方案

## 状态

第一阶段已实现：`avm list`、`avm use`、`avm defaults` 和 `avm run [profile]`
已落地，偏好状态存储在 `$AVM_HOME/preferences.yaml`。本文后半部分仍保留后续
增强项和开放问题。

本文把多代理方案讨论整理成一份可落地的技术设计，目标是让 AVM 的日常命令更接近 `gvm`：命令短、用户心智里只有一个主要对象，高级内部概念只在需要调试或脚本化时出现。

## 问题

当前日常启动命令暴露了过多内部模型：

```sh
avm run mbti --runtime claude-code --drift discard
```

用户第一次成功运行前，就需要理解至少四个概念：

- Agent/profile 名称：`mbti`。
- Runtime 适配器：`claude-code`。
- Drift 处理策略：`discard`。
- 运行边界和 managed files，这些还会出现在 preview 输出和 warning 里。

相比之下，`gvm` 这类工具感觉简单，是因为日常模型只有一个主对象和少数短动词：

```sh
gvm install 1.22.0
gvm list
gvm use 1.22.0
```

AVM 应继续保留完整、显式、可脚本化的命令面，但首次使用和日常运行路径不应该要求用户反复输入 `--runtime` 和 `--drift`。

## 产品目标

目标用户心智是：

> AVM 管理当前 agent profile，`avm run` 负责启动它。

日常用户只需要理解：

- **Profile**：已配置好的 agent 身份、instructions、skills 和 runtime 偏好。这是主要用户对象。
- **Runtime**：profile 背后的执行引擎。它应该可以被安全推断、一次性选择后记住，或在需要时显式覆盖。
- **Skills**：profile 具备的能力。第一阶段它仍属于 profile 详情和 runtime 投影，不作为顶层日常命令。
- **Defaults**：profile、runtime、drift 行为的粘性默认值。

长期日常流程应变成：

```sh
avm setup
avm list
avm use mbti --runtime claude-code --drift discard
avm run
```

执行过 `use` 后，短命令应该足够：

```sh
avm run
```

临时指定 profile 时，也应该可以：

```sh
avm run mbti
```

现有显式形式继续可用：

```sh
avm run mbti --runtime claude-code --drift discard
```

## 验证记录：Codex 原生入口

2026-05-24 本机验证了一个重要产品事实：Codex 不一定只能由 `avm run`
代启动。只要启动进程时把 `CODEX_HOME` 和隔离后的 `HOME` 指向同一个
profile boundary，并把 `--cd` 指到 AVM 管理的 workspace，Codex 自己的
交互入口也能进入指定 profile。

验证形态：

```sh
CODEX_HOME=$AVM_HOME/boundaries/mbti/codex \
HOME=$AVM_HOME/boundaries/mbti/codex \
codex --cd $AVM_HOME/boundaries/mbti/codex/workspace
```

这让 AVM 更接近 `gvm` 心智模型：用户可以先选择 active profile，然后继续
使用 Codex 原生命令或页面，而不是每次都显式经过一条 AVM 启动命令。后续
设计需要把这个能力产品化为可逆的 shell/launcher integration，而不是让用户
手动改全局 shell 配置。

仍需解决的问题：

- active profile 切换后，Codex 原生命令如何自动拿到新的 boundary。
- 如何避免全局改写 `HOME`，只在 Codex 子进程内注入隔离环境。
- `codex`、`codex exec`、Codex app/server 等不同入口是否都应被同一套
  launcher 规则覆盖。
- auth、memory、history、plugin/cache 在 profile boundary 内的迁移和诊断。

## 命令分层

### 日常命令

这些命令应优先出现在 `avm --help` 和 README quick start 里。

| 命令 | 含义 |
| --- | --- |
| `avm setup` | 首次设置并导入已存在的 runtime capabilities。 |
| `avm list` | 列出 profiles，标记当前/default 项，并展示解析出的 runtime。 |
| `avm use <profile>` | 设置 active profile，并可顺手保存 runtime/drift 默认值。 |
| `avm run [profile]` | 启动当前或指定 profile。 |
| `avm defaults` | 查看或编辑粘性默认值。 |
| `avm doctor` | 诊断 runtime、auth、preferences 和 boundary 状态。 |

### 高级命令

这些命令继续稳定、可脚本化，但在文档和帮助里作为 reference/debugging 命令出现，而不是普通用户日常路径。

| 命令 | 角色 |
| --- | --- |
| `avm agent ...` | 完整 profile CRUD 和低层 profile 检查。 |
| `avm runtime ...` | Runtime registry 和可用性检查。 |
| `avm capability ...` | Capability store 的低层操作。 |
| `avm package ...` | Package 安装、导出、检查生命周期。 |
| `avm shell ...` | Shell integration 管理。 |
| `avm status [agent]` | 详细状态报告。 |
| `avm completion ...` | Shell completion。 |
| `avm uninstall ...` | 卸载流程。 |

## 命令语义

### `avm list`

`avm list` 是面向日常用户的 profile 列表。

它应该展示：

- 所有已安装 profiles。
- active profile 标记。
- 可以解析时展示 effective runtime。
- 已配置时展示 drift/default 摘要。
- 计算成本低时展示 skill 数量。

示例：

```text
* mbti          claude-code   14 skills   drift=discard
  reviewer      codex          8 skills    drift=ask
  docs-writer   --             5 skills    runtime needed
```

机器输出应使用专门的 model 类型，例如 `[]ProfileListItem`。如果要携带 resolved runtime 和 default source，不要强行塞进现有 `AgentSummary`。

### `avm use <profile>`

`avm use` 把用户意图写入 AVM 管理的 preferences。

示例：

```sh
avm use mbti
avm use mbti --runtime claude-code
avm use mbti --runtime claude-code --drift discard
```

第一阶段应继续让 AVM home 作为状态来源：

```text
$AVM_HOME/preferences.yaml
```

如果支持 project-specific preferences，也应先把 project path 作为 key 存在 AVM home 里，而不是写入当前项目目录。这样符合仓库当前规则：`~/.avm` 是 source of truth。

建议 flags：

| 参数 | 含义 |
| --- | --- |
| `--runtime <runtime>` | 为这个 profile 持久化 runtime。 |
| `--drift <policy>` | 为这个 profile 持久化 drift policy。 |
| `--scope user` | 默认 scope，跨目录生效。 |
| `--scope project` | 对当前 project path 生效，但状态仍存于 AVM home。 |

这个命令不启动 runtime，只更新 preferences，并打印下一次运行会如何解析：

```text
Active profile: mbti
Runtime:        claude-code  (profile default)
Drift:          discard      (profile default)

Next: avm run
```

### `avm run [profile]`

`avm run` 接受可选 profile 参数：

- 带 profile 参数时，运行该 profile。
- 不带 profile 参数时，从 preferences 解析 active profile。
- 显式 flags 永远优先于所有默认值。

运行请求应先被解析，再进入现有 run path：

```text
RunIntent
  -> ProfileResolver
  -> RuntimeResolver
  -> DriftResolver
  -> ResolvedRunRequest
  -> RunService
```

`ResolvedRunRequest` 应包含最终 profile、runtime、drift policy 和 resolution sources，这样 human renderer 和 JSON caller 都能解释本次运行为什么这样解析。

启动前的人类输出示例：

```text
Agent:    mbti
Runtime:  claude-code (from preferences)
Drift:    discard (from preferences)
Boundary: /Users/.../.avm/boundaries/mbti/claude-code
```

### `avm defaults`

`defaults` 是编辑粘性默认值的显式入口。

示例：

```sh
avm defaults
avm defaults set profile mbti
avm defaults set runtime claude-code --profile mbti
avm defaults set drift discard --profile mbti
avm defaults unset runtime --profile mbti
avm defaults explain
```

`explain` 应展示每个值的解析链和来源：

```text
profile: mbti          from user preferences
runtime: claude-code   from profile preferences
drift:   discard       from profile preferences
```

## 解析规则

每个维度独立解析。目标优先级是：

1. CLI flag 或 positional argument。
2. Project-scoped AVM preference。
3. Profile-scoped AVM preference。
4. User-scoped AVM preference。
5. Agent YAML 里的 runtime default，前提是恰好一个 runtime preference 标了 `default: true`。
6. Profile 上只配置了一个 runtime。
7. 已安装且兼容的 runtime 只有一个，且 compatibility 可以被可靠判断。
8. 返回结构化错误，并给出具体 suggested command。

当前 `docs/api/cli-protocol.md` 明确要求 Go CLI 是 plumbing：不做交互 prompt。因此本方案不应给 Go CLI 增加交互式选择。UI frontend 仍可根据结构化错误弹出 prompt，然后重新调用 CLI。

### 运行时歧义

如果 runtime 解析失败是因为仍有多个候选项，错误应保持结构化并可操作。

Human 示例：

```text
avm: agent "mbti" can run on codex or claude-code; choose once with:
     avm use mbti --runtime claude-code
```

JSON 示例：

```json
{
  "error": {
    "code": "RUNTIME_AMBIGUOUS",
    "message": "agent \"mbti\" has multiple runtimes",
    "details": {
      "agent": "mbti",
      "runtimes": ["codex", "claude-code"],
      "suggested_command": "avm use mbti --runtime claude-code"
    }
  }
}
```

### 配置漂移策略

Drift 应变成粘性 run policy，而不是日常反复输入的参数。

现有策略保留：

| 策略 | 含义 |
| --- | --- |
| `keep` | 本次运行保留已有 boundary edits。 |
| `merge` | 在支持的地方把 AVM-managed desired config 与 drift 合并。 |
| `discard` | 用 AVM-managed desired state 替换 drift。 |
| 空值 | 未选择。非交互 CLI 中意味着返回 `DRIFT_DETECTED`。 |

安全默认值仍然是不执行隐式破坏性操作。用户通过下面命令显式选择粘性策略：

```sh
avm use mbti --drift discard
```

之后的运行不再需要：

```sh
--drift discard
```

如果检测到 drift 且没有可解析策略，保持现有 `DRIFT_DETECTED` 行为，但增加 suggested command：

```text
avm: managed runtime files changed; choose a policy once with:
     avm defaults set drift discard --profile mbti
```

## 默认值数据模型

第一阶段 preferences 应保存在 AVM home。

建议文件：

```text
$AVM_HOME/preferences.yaml
```

建议 schema：

```yaml
version: 1
active_profile: mbti

defaults:
  runtime: claude-code
  drift: ask

profiles:
  mbti:
    runtime: claude-code
    drift: discard

projects:
  /Users/danielxing/repos/code/agent-vm:
    active_profile: mbti
    profiles:
      mbti:
        runtime: claude-code
```

规则：

- User 和 project preferences 是 AVM state，不是 portable package 内容。
- Agent YAML 仍是 portable profile definition。
- Preferences 不复制 secrets。
- Runtime boundary 内容仍位于 `$AVM_HOME/boundaries/<agent>/<runtime>/`。
- 写入应是 atomic，并使用 `0600` mode，因为 preferences 可能包含本机路径。

## 架构设计

### 应用模型层

新增 preference 和 resolution 相关 model 类型：

```go
type PreferenceScope string
type ResolutionSource string

type Preferences struct {
    Version       int
    ActiveProfile string
    Defaults      RunDefaults
    Profiles      map[string]RunDefaults
    Projects      map[string]ProjectPreferences
}

type RunIntent struct {
    Agent       string
    Runtime     string
    DriftPolicy DriftPolicy
    CWD         string
}

type ResolvedRunRequest struct {
    Request model.RunRequest
    Sources RunResolutionSources
}
```

最终字段可以根据实现调整，但产品模型必须区分：

- 用户意图。
- 持久化 preferences。
- 已解析请求。
- 解析来源。

### 应用服务层

新增拥有产品规则的服务：

| 服务 | 职责 |
| --- | --- |
| `PreferenceService` | 读写 active profile 和粘性 defaults。 |
| `RunResolver` | 将 profile、runtime、drift 解析为显式 `RunRequest`。 |
| `ProfileFacade` | 面向日常命令的 list/use 入口，复用现有 AgentService。 |

`RunService` 继续拥有执行流程：

```text
load agent
sync profile skills
ask runtime driver for plan and boundary
check drift
write managed files
launch process
record run
```

新的 resolver 位于 `RunService` 之前，产出 `RunService` 现有逻辑已经能理解的显式 request。

### 基础设施层

新增 AVM-owned preference store：

```text
internal/infra/prefstore
```

职责：

- 读取 `$AVM_HOME/preferences.yaml`。
- 原子写入。
- 校验 schema version。
- 只有在实现上能安全保留时，才保留未知 future fields。
- lookup project scope 前 canonicalize project path。
- 不 import runtime packages。

Store 不决定 runtime 或 drift policy。它只读写数据。

### 表现层

新增日常 cobra commands：

```text
internal/presentation/cli/list.go
internal/presentation/cli/use.go
internal/presentation/cli/defaults.go
```

更新 `run.go`，让 `avm run [agent]` 接受零个或一个 profile 参数。命令构造 `RunIntent`，调用 resolver，然后调用现有 runner。

表现层拥有：

- command names 和 flags。
- human 和 JSON rendering。
- help grouping。
- error rendering。

表现层不拥有：

- runtime selection policy。
- drift selection policy。
- preference merge rules。
- runtime compatibility rules。

### 运行时集成层

Runtime drivers 不应知道 `use`、`defaults` 或 profile activation。后续它们可以暴露更多 metadata：

```go
type RuntimeFacts struct {
    Name      string
    Available bool
    Version   string
}
```

这些 metadata 可以改善自动解析，但 selection policy 仍属于 resolver。

## 命令行协议影响

现有 `docs/api/cli-protocol.md` 约定 Go CLI 不 prompt。本文保持这个约束。

新增命令需要 JSON payload 和错误细节：

| 命令 | JSON 输出 |
| --- | --- |
| `avm list --json` | `[]ProfileListItem` |
| `avm use --json` | `UseResult` |
| `avm defaults --json` | `PreferencesView` |
| `avm defaults explain --json` | `ResolutionExplanation` |

可以用非破坏方式给现有错误的 `details` 增加 `suggested_command`：

- `RUNTIME_AMBIGUOUS`
- `RUNTIME_MISSING`
- `DRIFT_DETECTED`
- `MISSING_INPUT`

## 迁移与兼容

兼容规则：

- 保留 `avm agent`、`avm capability`、`avm runtime`、`avm package`。
- 保留 `avm run <agent> --runtime <runtime> --drift <policy>`。
- 新增日常 commands 作为 facade，而不是替代旧命令。
- Agent YAML 继续作为 portable definition；preferences 不写入 package export。
- 用户第一次使用 `avm run <agent> --runtime <runtime> --drift <policy>` 时，可以打印一次提示：

```text
Tip: save this choice with:
  avm use mbti --runtime claude-code --drift discard
```

建议落地顺序：

1. 新增 `prefstore`、model types 和 `PreferenceService`。
2. 新增 `avm defaults` 和 `avm use`。
3. 让 `avm run` 从 preferences 解析缺失的 profile/runtime/drift。
4. 新增 `avm list` 作为日常 profile list。
5. 更新 help output 和 README quick start。
6. 更新 CLI protocol docs，补充新增 JSON payloads。

## 风险

| 风险 | 缓解 |
| --- | --- |
| 隐式 defaults 让运行结果变得意外。 | 人类可读输出总是展示 resolution source，并提供 `avm defaults explain`。 |
| 粘性 `discard` 可能覆盖 boundary edits。 | 永不默认 `discard`；必须由 `use` 或 `defaults set` 显式选择。 |
| 项目级行为让用户困惑。 | Project scope 仍存于 AVM home，并在 `explain` 中展示匹配路径。 |
| 现有脚本依赖当前命令。 | 保留所有当前命令形式和 error codes。 |
| CLI 开始 prompt 后破坏自动化。 | Go CLI 保持非交互；UI 通过结构化错误 prompt 并重新调用。 |
| Runtime 自动选择选错 adapter。 | 只在精确单候选时自动选择；否则返回可操作错误。 |
| 并发运行时 preferences 文件竞争。 | 使用 atomic writes；如有必要增加 lock file。 |

## 测试计划

### 单元测试

- Preference store load/save、missing file、malformed YAML、schema version。
- Project-scoped preferences 的 path canonicalization。
- Resolution precedence：
  - CLI flag。
  - Project preference。
  - Profile preference。
  - User default。
  - Agent YAML default runtime。
  - Single configured runtime。
  - Ambiguity error。
- Drift resolution：无 default、profile default、CLI override。
- Runtime 和 drift 错误中的 suggested commands。

### 服务测试

- `avm use` 更新 active profile，但不触碰 Agent YAML。
- `avm use --runtime` 拒绝未知 runtime。
- `avm run` 不带参数时使用 active profile。
- `avm run <profile>` 使用持久化 runtime 和 drift policy。
- 现有显式 `avm run <profile> --runtime ... --drift ...` 行为保持不变。

### 命令行测试

- `avm list`、`avm use`、`avm defaults`、`avm defaults explain` 的 human output。
- 新命令的 JSON output payload。
- `avm run` 接受零个或一个 profile 参数。
- 非交互歧义返回错误，不等待输入。
- Help output 优先展示日常命令，并将高级命令分组。

### 集成测试

使用 `t.TempDir()` 和 fake runtime registry：

1. 新用户运行 `avm use mbti --runtime claude-code --drift discard`，随后运行 `avm run`。
2. 多 runtime 且无 default 时，返回带 suggested `avm use` 命令的 `RUNTIME_AMBIGUOUS`。
3. 检测到 drift 且无 default 时，返回带 suggested `avm defaults set drift ...` 命令的 `DRIFT_DETECTED`。
4. 显式 flags 覆盖 stored preferences。
5. 当前工作目录匹配时，project-scoped preferences 覆盖 user-scoped preferences。

## 未决问题

1. Public terminology 是否应完全改成 `profile`，并把 `agent` 保留为兼容 namespace？还是先在文档里使用 "Agent profile" 过渡？
2. Phase 1 是否包含 project scope，还是先只支持 AVM home 下的 user/profile defaults？
3. `avm setup` 是否应在外部 UI flow 里询问默认 drift，还是继续只负责诊断和导入？
4. `avm list` 是否需要支持 `avm list runtimes` / `avm list packages`，还是保持 profile-only？
