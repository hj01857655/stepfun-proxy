# StepFun 本机代理

项目设计与调研文档统一放在 [docs/stepfun-proxy-design.md](docs/stepfun-proxy-design.md)。

## 渠道与客户端密钥

控制台支持多个 Step 官方账号、多个中转站渠道和多个本地客户端密钥。账号与渠道相互独立：启用的中转站渠道优先，否则使用官方账号池。代理按账号和渠道记录请求数、错误数、输入/输出 Token 和最近使用时间。账号余额和套餐额度用账号自己的 API Key 查询 Step 的 `GET /v1/accounts` 和 `GET /step_plan/v1/usage`，启动时和每 5 分钟自动刷新，也可在控制台手动刷新；默认 Key 的额度固定显示在账号列表第一行。渠道按轮询方式选择，停用渠道不参与请求；客户端密钥只保存 SHA-256 哈希，明文仅在创建时返回一次。管理数据持久化在 `data/admin.json`，该文件包含上游 API Key，已由 `.gitignore` 排除，不应分享或提交。

相关接口：

```text
GET/POST       /api/admin/accounts
PATCH/DELETE   /api/admin/accounts/{id}
GET/POST       /api/admin/channels
PATCH/DELETE   /api/admin/channels/{id}
GET/POST       /api/admin/tokens
PATCH/DELETE   /api/admin/tokens/{id}
POST            /api/admin/quota                刷新全部账号与默认 Key 的额度
POST            /api/admin/accounts/{id}/quota  刷新单个账号的额度
GET            /api/logs
GET            /api/endpoints
```

## 管理页面

Go 代理内置 React 管理控制台，访问 `http://127.0.0.1:8787/ui`。页面包含运行概览、账号管理、渠道管理、密钥管理、请求日志、接入配置、系统设置七个模块，展示真实运行指标、缓存命中率、最近 200 条请求日志、端点状态、协议检查报告和客户端接入信息。本地 Token 仅保存在浏览器当前会话，不写入本地存储。账号管理页展示默认 Key 和每个账号的余额、套餐额度与 Token 用量；余额与套餐额度来自 Step 的额度接口，查询失败时单元格直接显示原因。添加账号、添加渠道、创建密钥在弹窗中完成，新密钥的明文只在弹窗里显示一次；删除需要经过确认对话框；点击余额或套餐额度单元格可以查看详情。

前端开发与构建：

```powershell
npm run ui:dev
npm run ui:build
```

修改前端后需要重新执行 `go build -trimpath -ldflags="-s -w" -o stepfun-proxy.exe .`，因为页面资源嵌入 Go 可执行文件。

使用 **StepFun API Key 按量余额**，不走 StepCode 订阅。提供 OpenAI 兼容和 Anthropic 兼容端点，默认只监听 `127.0.0.1`，并且只允许 `step-5`。

## 0. Go 版本（推荐）

当前主版本为 Go 1.23+，无第三方依赖。需要 Go 1.23 或更高版本。

```powershell
cd E:\VSCodeSpace\Agent\StepCode\StepFunProxy
go build -trimpath -ldflags="-s -w" -o stepfun-proxy.exe .
.\stepfun-proxy.exe
```

也可以运行 `.\build.ps1` 构建，或运行 `.\start.ps1` 自动构建并启动。
Node.js 代理实现已移除；Node 仅保留用于协议与真实上游测试脚本。

## 1. 配置 API Key

方式一：环境变量

```powershell
$env:STEPFUN_API_KEY = "你的 StepFun API Key"
```

方式二：本地文件

创建：

```text
StepFunProxy/data/api-key.txt
```

把 StepFun API Key 单独放进去。该目录已在 `.gitignore` 中，不会提交。

## 2. 启动

```powershell
cd E:\VSCodeSpace\Agent\StepCode\StepFunProxy
.\build.ps1
.\stepfun-proxy.exe
```

`start.ps1` 会在可执行文件不存在时自动构建。构建产物为单文件 `stepfun-proxy.exe`。

默认地址：

```text
http://127.0.0.1:8787
```

首次启动会生成本地访问 Token：

```text
StepFunProxy/data/access-token.txt
```

客户端使用这个 Token，不使用 StepFun API Key。

## 3. 检查上游 Key

```powershell
.\stepfun-proxy.exe --check
```

只输出 HTTP 状态、模型数量和模型 ID，不输出 Key。

## 4. 真实联调结果（2026-12-06）

Go 主版本已在 `8787` 端口完成完整真实上游验证：17 项全部通过，包括三协议流式/非流式、工具调用、图片输入、并发、取消、请求体限制和日志脱敏。`step-5` 为推理模型，`max_tokens` 过小时可能仅返回 reasoning 并以 `length` 结束。

使用 `ListAccessKeys` 获取的国区按量 Key 验证：

| 检查 | 结果 |
| --- | --- |
| 上游 `/v1/models` | 200，39 个模型 |
| 本地 `/v1/models` | 只返回 `step-5` |
| 本地 `/health` | 200 |
| Chat Completions 非流式 | 200，返回 `OK` |
| Chat Completions 流式 | 200，SSE 正常结束 |
| Anthropic Messages | 200，返回 `MESSAGES_OK` |
| OpenAI Responses | 200，`step-5` 可用 |
| 其他模型 | 本地 400 拒绝 |

## 5. 支持的端点

```text
GET  /v1/models
POST /v1/chat/completions
POST /v1/responses
POST /v1/messages
GET  /health
```

请求体和响应体直接透传，不做 DSH 协议转换。

## 6. OpenAI 兼容客户端

```text
Base URL: http://127.0.0.1:8787/v1
API Key:  data/access-token.txt 中的内容
Model:    step-5
```

适用于 Cline、OpenCode、Cherry Studio 等支持自定义 OpenAI Base URL 的客户端。

## 7. Claude Code

```powershell
$env:ANTHROPIC_BASE_URL = "http://127.0.0.1:8787"
$env:ANTHROPIC_AUTH_TOKEN = "data/access-token.txt 中的内容"
```

然后启动 Claude Code，并将模型设置为 `step-5`。

## 8. 环境变量

```text
STEPFUN_API_KEY         StepFun API Key
STEPFUN_BASE_URL        默认 https://api.stepfun.com/v1
STEPFUN_PROXY_HOST      默认 127.0.0.1
STEPFUN_PROXY_PORT      默认 8787
STEPFUN_PROXY_TOKEN     可选，覆盖自动生成的本地 Token
STEPFUN_CACHE_ENABLED    默认 true，设为 false 关闭缓存
STEPFUN_CACHE_TTL        默认 5m，缓存有效期
STEPFUN_CACHE_ENTRIES    默认 128，LRU 最大条目数
STEPFUN_CACHE_MAX_MB     默认 8，单条响应缓存上限
STEPFUN_REASONING_EFFORT 可选：low/medium/high/xhigh/max；Chat 与 Responses
STEPFUN_THINKING         可选：enabled/disabled；仅 Anthropic Messages
STEPFUN_THINKING_BUDGET  默认 4096，thinking enabled 时至少 1024
STEPFUN_CONTEXT_COMPRESS 默认 true，false 关闭上下文压缩
STEPFUN_CONTEXT_MAX_TOKENS 默认 100000，超过后压缩旧消息
STEPFUN_CONTEXT_KEEP_MESSAGES 默认 12，保留最近消息数
STEPFUN_CONTEXT_SUMMARY_TOKENS 默认 1024，摘要最大 Token
STEPFUN_RESPONSE_HISTORY 默认 true，false 关闭 Responses 历史重放
STEPFUN_RESPONSE_HISTORY_TTL 默认 1h
STEPFUN_RESPONSE_HISTORY_ENTRIES 默认 256
STEPFUN_QUOTA_REFRESH 默认 5m，余额与套餐额度的自动刷新间隔，0 或 false 关闭
```

推理配置默认留空，不修改客户端请求。`STEPFUN_REASONING_EFFORT=high` 和 `low` 实测均使 Chat 与 Responses 的 `reasoning_tokens` 降为 0；不设置时保留上游默认推理输出。强度字段对推理量的调节目前表现为上游开关行为，尚未细分各档位效果。Anthropic `thinking=enabled` 会返回 thinking 块，但当前上游对 `thinking=disabled` 未生效，仍可能返回 thinking 块。

缓存默认开启，有效期 5 分钟。设置 `STEPFUN_CACHE_ENABLED=false` 可关闭，或将 `STEPFUN_CACHE_TTL=0s`。仅缓存 `stream:false` 的 2xx JSON 响应，以方法、端点和完整请求体哈希精确匹配；不会跨不同请求体、模型或流式请求复用。响应头通过 `X-Cache: HIT/MISS/BYPASS` 标识来源。

国际区按量 API：

```powershell
$env:STEPFUN_BASE_URL = "https://api.stepfun.ai/v1"
```

## 9. 安全说明

- 默认只监听本机回环地址。
- 本地请求必须携带 `data/access-token.txt` 中的 Token。
- 日志只记录方法、路径、状态码和耗时，不记录 Key、Token、请求体或响应体。
- 请求体上限 20 MiB。
- 上游固定请求 `Accept-Encoding: identity`，不启用 HTTP 传输压缩。
- 上下文压缩默认开启，阈值 100000 估算 Token。超过阈值时保留系统消息和最近 12 条消息，用代理配置的上游 Key 将旧对话总结为摘要。支持 Chat、Messages 和 Responses 普通文本多轮；工具调用、多模态及 `previous_response_id` 请求不压缩。摘要失败时记录日志并原样发送请求。
- 不提供公开注册、多租户或账号轮换。

## 10. 测试

### 10.1 Go 单元测试与静态检查

```powershell
go test ./...
go vet ./...
go build -trimpath -ldflags="-s -w" -o stepfun-proxy.exe .
```

覆盖健康检查、本地鉴权、模型过滤、Chat SSE、Responses、Anthropic Messages、模型白名单、非法 JSON、缓存精确匹配和流式绕过缓存。流式测试会阻塞上游结束，验证客户端仍能提前收到第一段 SSE。

### 10.2 真实协议一致性检查

需要先启动 Go 代理：

```powershell
npm run test:protocol
# 或指定端口
$env:PROXY_URL = "http://127.0.0.1:8788"
node test/protocol-check.mjs
```

覆盖 24 项：三类协议的非流式、流式、工具调用、流式工具调用、图片输入、多轮上下文及工具结果回传；Responses 另含 `previous_response_id` 链式上下文检查。会断言响应结构、SSE 首尾事件、文本增量、`[DONE]` 结束帧、工具参数增量和图片请求，报告写入 `data/protocol-report.json`。

2026-12-06 对 Go 主版本执行：**24/24 通过**。三类流式工具调用、Base64 图片输入，以及 Chat `reasoning/reasoning_content`、Responses `reasoning_text`、Messages `thinking/thinking_delta` 的原样透传均通过。Responses `previous_response_id` 由代理保存历史并重放完整上下文，非流式和流式响应均可继续链式多轮。

### 10.3 完整真实测试矩阵

```powershell
npm run test:real
```

Node.js 仅作为测试脚本运行器，**代理运行时仍是 Go**。测试会消耗少量按量额度，覆盖：

1. 健康检查
2. 未授权请求
3. 模型列表只返回 `step-5`
4. 三协议拒绝其他模型
5. 非法 JSON
6. Chat 非流式
7. Chat 流式
8. Responses 非流式
9. Responses 流式
10. Messages 非流式
11. Messages 流式
12. Chat 工具调用
13. 图片输入
14. 三路并发
15. 客户端取消
16. 请求体 20 MiB 限制
17. 日志中不出现 Key 和 Token

2026-12-06 对 Go 主版本执行：**17/17 通过**。详细结果写入：

```text
StepFunProxy/data/real-test-results.json
```

### 10.4 思考与上游缓存专项检查

先以关闭本地响应缓存的方式启动代理，避免第二次请求被本地缓存截获：

```powershell
$env:STEPFUN_CACHE_TTL = "0s"
.\stepfun-proxy.exe
```

另开终端执行：

```powershell
npm run test:reasoning-cache
```

覆盖 9 项：

1. Chat 非流式 reasoning
2. Chat 流式 reasoning
3. Responses 非流式 reasoning
4. Responses 流式 reasoning
5. Messages 非流式 thinking
6. Messages 流式 thinking
7. Chat 上游提示词缓存命中
8. Responses 上游提示词缓存命中
9. Messages 上游提示词缓存命中

2026-12-06 对 Go 主版本执行：**9/9 通过**。第二次相同长请求的缓存命中 Token 分别为 Chat 5376、Responses 5632、Messages 5632。报告写入：

```text
StepFunProxy/data/reasoning-cache-report.json
```

注意：该测试验证的是上游自动提示词缓存，不是代理本地响应缓存。实验性 `prompt_cache_key` 的专项结果见 10.7。

### 10.6 上下文压缩专项检查

以低阈值启动代理，强制触发长对话压缩：

```powershell
$env:STEPFUN_PROXY_PORT = "8789"
$env:STEPFUN_CACHE_ENABLED = "false"
$env:STEPFUN_CONTEXT_COMPRESS = "true"
$env:STEPFUN_CONTEXT_MAX_TOKENS = "100"
$env:STEPFUN_CONTEXT_KEEP_MESSAGES = "2"
$env:STEPFUN_CONTEXT_SUMMARY_TOKENS = "256"
.\stepfun-proxy.exe
```

另开终端执行：

```powershell
npm run test:context-compression
```

2026-12-06 真实结果：24 条消息压缩为 4 条，早期关键数字 `7319` 仍被正确回答，报告写入 `data/context-compression-report.json`。

### 10.7 `prompt_cache_key` 专项检查

以关闭本地缓存和上下文压缩的 identity 模式启动代理：

```powershell
$env:STEPFUN_PROXY_PORT = "8790"
$env:STEPFUN_CACHE_ENABLED = "false"
$env:STEPFUN_CONTEXT_COMPRESS = "false"
.\stepfun-proxy.exe
```

另开终端执行：

```powershell
npm run test:prompt-cache-key
```

2026-12-06 真实结果：

- 上游接受该字段，代理原样透传。
- 相同 `prompt_cache_key` 的第二次请求命中上游缓存。
- 换成不同 `prompt_cache_key` 仍命中同一自动前缀缓存，说明该字段**不隔离 StepFun 自动前缀缓存**。

报告写入 `data/prompt-cache-key-report.json`。

### 10.8 Responses `previous_response_id` 专项检查

```powershell
npm run test:previous-response-id
```

2026-12-06 实测：直连上游不会延续 `previous_response_id` 前文；代理默认开启历史重放，保存响应 ID 对应的输入输出，在链式请求中重放完整历史。非流式和流式响应均已验证可保留前文。历史默认保留 1 小时、最多 256 条，可通过环境变量调整或关闭。

报告写入 `data/previous-response-id-report.json`。

### 10.9 运行统计与流式实现

携带本地 Token 请求 `GET /stats` 可查看请求数、错误数、流式请求数和缓存命中统计。收到中断信号后会优雅关闭，最多等待进行中的请求 10 秒。

流式实现逐块刷新写缓冲区，支持 SSE 和任意 HTTP 分块响应；客户端断开会通过请求上下文取消上游请求。上游固定使用 `Accept-Encoding: identity`，不启用 HTTP 传输压缩。
