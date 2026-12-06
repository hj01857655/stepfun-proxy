# 阶跃星辰模型代理设计

## 1. 定位

本文描述一个独立的阶跃星辰模型代理服务：接收 OpenAI Chat Completions、OpenAI Responses 和 Anthropic Messages 请求，按配置选择 StepFun 上游，并返回流式或非流式响应。

代理支持四种上游组合：国内/国外 × API Key 按量/StepCode 订阅。代理独立运行，不读取本机 StepCode 客户端登录态，也不依赖 StepCode 客户端进程。

项目包含 Go 代理、React 管理后台、协议检查、缓存、上下文压缩和本地持久化。账号池只管理 StepCode 官方账号，不实现 Sub2API 式多平台、多类型账号池。中转站仅可作为渠道级上游配置，不进入官方账号池。DSH 的 `step-code` Provider 仅作为协议字段和边界情况的调研参考，不进入运行时。

## 0. 实现状态（2026-12-06）

Go 实现已迁移到 `StepCode/StepFunProxy/`，当前为项目主版本：

- Go 1.23+ 代理，无第三方 Go 运行时依赖，单文件 EXE。
- 默认使用国内按量 Profile：`https://api.stepfun.com/v1`，凭据来自 `STEPFUN_API_KEY` 或 `data/api-key.txt`。
- 另外三种 Profile 通过渠道 Base URL 和独立 Key 配置；当前模型白名单仍固定为 `step-5`，完整 Profile 模型目录切换尚未实现。
- 支持 Chat Completions、Responses、Anthropic Messages 三协议流式/非流式透传。
- 默认只监听 `127.0.0.1:8787`，本地访问使用独立 Token，并支持多个客户端密钥。
- 支持多账号、多渠道、渠道关联多个账号、账号池轮询、启停、删除和本地持久化。
- Go 单元测试、`go vet`、构建通过。
- 真实协议一致性 24/24 通过。
- reasoning/thinking、流式工具调用、工具结果回传、Base64 图片输入均已实测。
- Responses `previous_response_id` 已由代理历史重放解决。
- HTTP gzip 已移除；上游固定请求 `Accept-Encoding: identity`。
- 上下文压缩真实通过：旧消息生成摘要，关键事实可保留。
- `prompt_cache_key` 已确认上游接受且代理透传，但不同 Key 仍命中同一自动前缀缓存，不隔离缓存。
- Node.js 代理实现已移除，Node 仅保留为测试脚本运行器；管理前端使用 React + Vite。

### 1.1 已具备的调研资料

以下资料可以直接用于代理实现：

| 资料 | 来源 | 用途 |
| --- | --- | --- |
| 四个 profile 与端点 | 官方文档、StepCode 安装包 | 区域和计费通道路由 |
| OAuth 登录与凭据结构 | StepCode `server.js` | 订阅账号接入 |
| Chat Completions 请求映射 | DSH `mapper.ts` | 请求体转换 |
| SSE 流式解析 | DSH `mapper.ts` | 文本、工具调用、usage |
| 账号池与换号 | DSH `account-pool.ts`、`adapter.ts` | 401/429 处理 |
| 模型目录与能力 | DSH `model-catalog.ts`、`client.ts` | 模型发现 |
| 用量与缓存统计 | DSH `mapper.ts`、`cache-stats.ts` | Token 统计 |
| 系统提示词组装 | StepCode `server.js` | 可选：复刻 StepCode Agent 行为 |
| 本地 API 鉴权 | StepCode Desktop 主进程 | 代理默认不复用 |

### 1.2 最终架构边界

本代理确定采用纯透传架构：

```text
客户端协议
→ 参数校验、鉴权、账号选择
→ StepFun 同协议
→ 流式响应透传
→ 客户端
```

明确不做：

- 不复用 DSH Agent 内核
- 不引入 DSH `Message` / `StreamChunk`
- 不使用 DSH mapper
- 不运行工具调用循环
- 不管理会话
- 不执行项目文件读写

DSH 源码只用于确认 StepFun 的请求字段、SSE 事件、usage 和错误格式，不进入代理运行时。未来是否需要 Agent 内核属于另一个独立课题，不在当前代理项目范围内。

## 2. 代理链路

```text
客户端
→ OpenAI Chat Completions API
→ 认证与参数校验
→ 模型解析
→ 账号选择
→ 请求映射
→ StepFun 上游
→ SSE 流式解析
→ 标准 OpenAI 流式响应
→ 用量与缓存统计
```

## 3. 四种上游组合

上游由两个正交维度组成：**区域**与**计费方式**。因此共有四种 Profile，而不是四种完全不同的协议。

| Profile | 区域 | 计费方式 | Base URL | 凭据 | 模型列表 |
| --- | --- | --- | --- | --- | --- |
| `platform_cn` | 国内 | API Key 按量 | `https://api.stepfun.com/v1` | StepFun API Key | `{base}/models` |
| `platform_oversea` | 国外 | API Key 按量 | `https://api.stepfun.ai/v1` | StepFun API Key | `{base}/models` |
| `step_plan` | 国内 | StepCode 订阅 | `https://api.stepfun.com/step_plan/v1` | StepCode 订阅 Key | `{base}/models` |
| `step_plan_oversea` | 国外 | StepCode 订阅 | `https://api.stepfun.ai/step_plan/v1` | StepCode 订阅 Key | `{base}/models` |

### 3.1 协议与模型目录

四种 Profile 都使用相同的 OpenAI Chat Completions、Responses 和 Anthropic Messages 代理入口，但模型目录、额度计量和可用能力可能不同。

2026-12-06 本机实测：

- `platform_cn`：39 个模型，包含 `step-5`，真实对话成功。
- `step_plan`：只返回 `step-3.5-flash`、`step-3.5-flash-2603`，不包含 `step-5`。
- 同一凭据不能假定在四种 Profile 下通用。
- 切换 Profile 时必须同时切换 Base URL、凭据和模型白名单。

模型详情接口使用域名根路径：

```text
GET {origin}/v1/models/{model_id}
```

不能拼成 `/step_plan/v1/models/{model_id}`。

### 3.2 账号与渠道独立模型

账号和渠道是两个独立资源，不做账号与渠道的关联。

| 层级 | 管理内容 | 关键字段 |
| --- | --- | --- |
| Step 官方账号 | Step 官方身份、四种 Profile、凭据、额度、启停 | `id`、`name`、`profile`、`apiKey`、`enabled` |
| 中转站渠道 | 中转站名称、Base URL、独立 Key、模型、状态 | `id`、`name`、`baseUrl`、`apiKey`、`models`、`enabled` |

规则：

1. 账号管理只管理 Step 官方账号，不管理中转站。
2. 渠道就是中转站，每个渠道独立保存 Base URL 和 Key，不关联官方账号。
3. 请求可以选择官方账号池或中转站渠道；两者是并列的上游来源。
4. 代理不限制模型，请求模型原样转发；模型是否存在、是否有权限由上游判断。
5. 多个官方账号可以组成账号池；多个中转站渠道可以组成渠道池。
6. 默认官方账号使用 `STEPFUN_API_KEY` 或 `data/api-key.txt`，默认 Base URL 未设置时为 `platform_cn`。
7. 订阅账号的 Token 计量与按量账号的 API 余额分开统计。
8. 官方账号和中转站渠道分别启停，互不影响。

### 3.3 账号池范围

本项目的“账号”特指 StepCode 官方账号，只包含 `platform_cn`、`platform_oversea`、`step_plan`、`step_plan_oversea` 四种 Profile。不引入 Claude OAuth、OpenAI OAuth、Gemini Session、Bedrock、Service Account 等 Sub2API 式账号类型。

中转站不属于官方账号池。若需要接入中转站，只能在渠道层配置上游地址和凭据，不改变账号池的官方账号边界。

#### 用量与额度

- 代理按账号和渠道记录请求数、错误数、输入 Token、输出 Token 和最近使用时间，数据来自真实响应中的 `usage` 字段，持久化在 `data/admin.json`。
- 账号余额和套餐额度用账号自己的 API Key 查询两个 Step 接口，不需要登录态：
  - `GET https://api.stepfun.com/v1/accounts`：按量余额，返回 `balance`、`total_cash_balance`、`total_voucher_balance`，单位元。
  - `GET https://api.stepfun.com/step_plan/v1/usage`：套餐额度快照。`plan.family` 取 `none` / `coding` / `token`；`coding` 带 `five_hour` 与 `weekly` 两个窗口（`used_percent`、`resets_at_ms`），`token` 带 `credit_buckets[]`（`type` 为 `subscription` 或 `topup`，`total`、`remaining` 是数字字符串）。字段结构取自官方客户端的 `decodePlanUsage`。
  - 国外账号按 Profile 把域名换成 `api.stepfun.ai`，这一分支没有实测过；中转站的 Key 不查询。
- 代理在启动时和每个刷新间隔（默认 5 分钟）查询全部账号与默认 Key，余额与套餐各自成败，失败原因保存在快照里展示；快照持久化在 `data/admin.json`。
- 活动赠送额度（`ListMyCreditGrants`）和更细的限流窗口（`QueryStepPlanRateLimit`）只在 Step Dashboard 上，需要 Oasis 登录会话，API Key 查不到，当前未接入。

#### 当前实现边界

当前代码已支持独立 Step 官方账号表和中转站渠道，两者不关联；启用的中转站渠道优先，否则回退官方账号池。代理不再限制模型，请求模型原样转发，由上游返回模型不存在或无权访问等错误。因此：

- 任意模型都会原样转发，代理层不返回本地模型白名单错误。
- 中转站渠道可以暴露任意模型，官方账号池的自然模型范围由 Step 上游决定。
- 四种 Profile 的额度统计和模型目录展示仍需要后续完善。

### 3.4 Chat Completions 请求

代理默认保持客户端请求的流式模式；客户端请求非流式时，上游也使用非流式请求：

```json
{
  "model": "step-5",
  "messages": [],
  "stream": true,
  "stream_options": { "include_usage": true }
}
```

可选字段：

| 字段 | 说明 |
| --- | --- |
| `max_tokens` | 调用方指定或模型目录声明的真实输出上限 |
| `temperature` | 温度 |
| `stop` | 停止词 |
| `tools` | OpenAI function tools |
| `tool_choice` | 固定为 `auto` |
| `reasoning_effort` | 模型目录支持时发送 |
| `prompt_cache_key` | 仅实验开关开启时发送 |

消息结构：

```json
{
  "role": "user",
  "content": [
    { "type": "text", "text": "描述图片" },
    {
      "type": "image_url",
      "image_url": {
        "url": "data:image/png;base64,..."
      }
    }
  ]
}
```

工具调用消息：

```json
{
  "role": "assistant",
  "content": "",
  "tool_calls": [
    {
      "id": "call_xxx",
      "type": "function",
      "function": {
        "name": "search",
        "arguments": "{\"q\":\"stepcode\"}"
      }
    }
  ]
}
```

工具结果：

```json
{
  "role": "tool",
  "tool_call_id": "call_xxx",
  "content": "结果"
}
```

### 3.5 SSE 响应

上游返回 `text/event-stream`，每行格式：

```text
data: {...}
data: [DONE]
```

文本增量：

```json
{
  "choices": [
    {
      "delta": { "content": "你好" },
      "finish_reason": null
    }
  ]
}
```

推理增量兼容两种字段：

```json
{
  "choices": [
    {
      "delta": { "reasoning_content": "思考中" }
    }
  ]
}
```

也兼容：

```json
{
  "choices": [
    {
      "delta": { "reasoning": "思考中" }
    }
  ]
}
```

工具调用增量：

```json
{
  "choices": [
    {
      "delta": {
        "tool_calls": [
          {
            "index": 0,
            "id": "call_xxx",
            "function": {
              "name": "search",
              "arguments": "{\"q\":"
            }
          }
        ]
      }
    }
  ]
}
```

后续参数片段：

```json
{
  "choices": [
    {
      "delta": {
        "tool_calls": [
          {
            "index": 0,
            "function": { "arguments": "\"stepcode\"}" }
          }
        ]
      }
    }
  ]
}
```

结束帧：

```json
{
  "choices": [
    {
      "delta": {},
      "finish_reason": "stop"
    }
  ]
}
```

可能值：

- `stop`
- `length`
- `tool_calls`
- `function_call`

### 3.6 Usage

末尾 usage 帧：

```json
{
  "usage": {
    "prompt_tokens": 1000,
    "completion_tokens": 200,
    "cached_tokens": 300,
    "completion_tokens_details": {
      "reasoning_tokens": 50
    }
  }
}
```

代理统一转换为：

```json
{
  "inputTokens": 700,
  "outputTokens": 200,
  "cacheReadTokens": 300,
  "cacheWriteTokens": 0,
  "reasoningTokens": 50
}
```

计算规则：

```text
inputTokens = prompt_tokens - cached_tokens - cache_write_tokens
cacheWriteTokens = 0
```

### 3.7 错误响应

HTTP 错误：

| 状态码 | 分类 | 处理 |
| --- | --- | --- |
| 401 / 403 | `AUTH` | 标记账号认证失败，换号 |
| 429 | `RATE_LIMIT` | 按 `Retry-After` 冷却，换号 |
| 5xx | 上游错误 | 有限重试 |
| 上下文溢出 | `CONTEXT_OVERFLOW` | 触发压缩或返回明确错误 |

SSE 中也可能返回错误帧：

```json
{
  "error": {
    "message": "..."
  }
}
```

代理必须把 SSE 错误帧当失败处理，不能把半截回答当成成功。

### 3.8 流式结束规则

只有出现以下之一才算完整结束：

- `[DONE]`
- `finish_reason`

如果连接断开且两者都没有，视为截断流，不能返回成功。

### 3.9 三协议策略

StepFun 官方支持三种协议：

- OpenAI Chat Completions
- Anthropic Messages
- OpenAI Responses

代理只采用**三协议直接透传**：

```text
/v1/chat/completions → StepFun Chat Completions
/v1/responses        → StepFun Responses
/v1/messages          → StepFun Messages
```

优点：

- 不需要协议翻译
- 保留各协议原生流式事件
- 实现简单
- 不复用 DSH 内核

需要分别处理：

- 三套流式转发
- 三套错误格式
- 各协议的用量字段
- 账号池、限流和日志

第一版先实现 Chat Completions，再分别增加 Responses 和 Messages 透传适配。不提供统一转 Chat 的分支。

### 3.10 安装包中的协议证据

对本机 `C:\Program Files\StepCode\resources\server\node_modules\@step-harness\web\dist\server.js` 做静态搜索，确认：

```js
STEP_MODEL_API = "openai-completions"
STEP_PROVIDER_DEFAULTS = {
  apiBaseUrl: "https://api.stepfun.com/step_plan",
  authBaseUrl: "https://platform.stepfun.com"
}
```

创建 Step Provider 时也明确返回：

```js
api: "openai-completions"
```

安装包同时包含 `anthropic-messages` 与 `openai-responses` 的 SDK 和自定义供应商选项，但这是 StepCode 对“自定义模型供应商”的通用支持，不是默认 Step Provider 使用的协议。

因此可以确认：**StepCode 客户端到 StepFun 网关的默认模型协议是 OpenAI Chat Completions。** 网关后面的推理服务协议仍不在安装包中暴露。

## 4. 账号池

代理需要维护多个 StepCode 凭据，每个账号记录：

```ts
interface ProxyAccount {
  id: string;
  profile: StepCodeProfile;
  apiKey: string;
  uid?: string;
  enabled: boolean;
  cooldownUntil?: number;
  authFailed?: boolean;
  lastUsedAt?: number;
}
```

账号选择策略：

- `sticky`：固定账号
- `round-robin`：轮询
- `sequential`：按顺序选择可用账号
- 可附加缓存亲和偏好，优先选择已命中相同前缀的账号

去重键：

```text
有 uid：profile + uid
无 uid：profile + sha256(apiKey).slice(0, 16)
```

区域必须参与去重。

## 5. 请求校验与透传

Chat Completions 采用直接透传，不使用 DSH `buildChatRequest()`，也不重建客户端消息。

代理默认原样转发请求体，只做必要的校验和账号路由：

```json
{
  "model": "...",
  "messages": [],
  "stream": true,
  "stream_options": { "include_usage": true }
}
```

可选字段：

| 上游字段 | 来源 |
| --- | --- |
| `max_tokens` | 调用方指定，或模型目录真实声明的输出上限 |
| `temperature` | 调用方指定 |
| `stop` | 调用方指定 |
| `tools` | 调用方工具定义 |
| `tool_choice` | 固定为 `auto` |
| `reasoning_effort` | 调用方指定且模型目录支持 |
| `prompt_cache_key` | 仅在显式开启实验能力时发送 |

重要规则：

- 客户端发送的 `messages`、`tools`、`tool_choice` 原样透传。
- 不擅自把上下文窗口改成 `max_tokens`。
- 不注入 `max_completion_tokens`。
- 不删除或重写工具参数。
- 默认不添加 `prompt_cache_key`。
- 只有客户端显式发送且代理允许时，才透传实验性缓存字段。
- 请求体过大、JSON 非法或模型不存在时在代理层拒绝。

## 6. 图片处理

纯透传代理不解析或重写图片内容，只做限制和校验：

- 图片字段按客户端协议原样转发。
- 单张图片和总请求体设置上限。
- 模型不支持图片时在代理层明确拒绝。
- 不缩放、不转码、不卸载历史图片。
- 不引入 DSH 的附件抽象。

如果后续需要自动缩放或图片预算，再作为独立可选功能增加。

## 7. 流式响应

上游使用 SSE。代理逐行读取：

```text
data: {...}
data: [DONE]
```

需要处理：

- 文本增量
- 工具调用增量
- 工具参数拼接
- `finish_reason`
- 终止帧 `[DONE]`
- 末尾 usage 帧
- 注释心跳帧 `: ping` / `: keep-alive`
- 截断流和异常断流

活跃看门狗：

- 只要收到字节或 SSE 帧就重置空闲计时。
- 长时间思考但持续有字节时不能被误杀。
- 完全静默超过阈值才中止。

## 8. 用量解析

核心参考：`parseStepCodeUsage()`。

输入：

```json
{
  "prompt_tokens": 1000,
  "completion_tokens": 200,
  "cached_tokens": 300
}
```

输出统一为：

```ts
{
  promptTokens: 1000,
  inputTokens: 700,
  outputTokens: 200,
  cacheReadTokens: 300,
  cacheWriteTokens: 0,
  reasoningTokens: 0
}
```

缓存读取字段优先级需要包含顶层 `usage.cached_tokens`，不能只解析 OpenAI 的嵌套字段。

Step 的缓存写侧恒为 0，不虚构金额。

## 9. 重试与账号切换

核心参考：`adapter.ts` 的 `requestStream()`。

### 429

1. 读取 `Retry-After`。
2. 没有该头时默认冷却 5 分钟。
3. 标记当前账号冷却。
4. 如果还有其他可用账号，用同一请求体换账号重试。
5. 否则返回限流错误。

### 401 / 403

1. 标记当前账号认证失败。
2. 不尝试刷新，因为 StepCode 凭据没有刷新链。
3. 如果还有其他可用账号，换账号重试。
4. 否则返回认证错误。

### 5xx 与网络错误

- 由代理统一重试策略处理。
- 请求体必须在重试间保持一致。
- 用户主动取消时立即停止，不重试。

## 10. 模型目录

核心参考：`model-catalog.ts` 与 `client.ts`。

模型目录运行时从上游发现，本地只保留能力兜底表。

模型字段：

- `id`
- `model_type`
- `max_input_tokens`
- `enable_vision_input`
- `enable_reason`
- `reasoning_effort_support_list`

规则：

- `model_type` 存在时，只保留“大语言模型”和“路由模型”。
- 所有模型都没有 `model_type` 时不过滤。
- 图片能力不从模型名推断。
- 推理档位不从模型名推断。
- 目录获取失败时允许使用调用方明确指定的模型，不静默替换。

## 11. 提示词缓存

Step 服务端是自动前缀缓存：

- 前缀至少 256 token 可能命中。
- 官方客户端对 Step 端点不发送缓存参数。
- 命中判据为 `usage.cached_tokens > 0`。

代理默认行为：

- 不发送 `prompt_cache_key`
- 不发送 `prompt_cache_retention`
- 不发送 Anthropic 风格 `cache_control`
- 不发送会话亲和头

只有显式开启实验开关后，才发送截断到 64 个码点的 `prompt_cache_key`。

## 12. 错误分类

| 错误 | 处理 |
| --- | --- |
| 参数错误 | 本地 400，不调用上游 |
| 模型不存在 | 返回明确错误，可附可用模型列表 |
| 认证失败 | 标记账号，换号或返回 401 |
| 限流 | 冷却账号，换号或返回 429 |
| 上下文溢出 | 返回专门错误码，不无限重试 |
| 上游 5xx | 指数退避重试 |
| 网络错误 | 有限重试 |
| 流中断 | 返回截断错误，不伪装成功 |
| 用户取消 | 立即终止上游请求 |

## 13. 代理自身模块

纯代理不依赖 DSH，只实现以下模块：

| 模块 | 职责 |
| --- | --- |
| `profiles.ts` | 四个 profile 与端点 |
| `account-pool.ts` | 账号选择、冷却、认证失败 |
| `model-catalog.ts` | 模型列表与能力缓存 |
| `request-validator.ts` | JSON、大小、模型、协议校验 |
| `upstream-client.ts` | 上游 HTTP/SSE 请求 |
| `stream-forwarder.ts` | 流式转发、心跳、截断检测 |
| `usage-parser.ts` | Token 与缓存用量 |
| `retry-policy.ts` | 429/5xx 退避 |
| `access-control.ts` | 本地访问 Token、origin、限流 |
| `logger.ts` | 操作与接口日志 |
| `server.ts` | HTTP 服务与路由 |

## 14. 推荐模块

```text
stepfun-proxy
├─ profiles.ts
├─ account-pool.ts
├─ model-catalog.ts
├─ request-validator.ts
├─ upstream-client.ts
├─ stream-forwarder.ts
├─ usage-parser.ts
├─ retry-policy.ts
├─ access-control.ts
├─ logger.ts
└─ server.ts
```

## 15. 第一版范围

第一版实现：

- 四个 profile
- 单账号或多账号轮询
- Chat Completions 流式代理
- 工具调用
- 图片输入
- 用量统计
- 401/429 换号
- 基础重试
- 模型目录缓存

暂不实现：

- 多节点分布式账号池
- 复杂缓存亲和
- 自动账号注册
- 额度活动领取
- 桌面端账号切换
- 可视化控制台

## 16. 验收标准

1. 四个 profile 均能发起真实对话。
2. 流式文本与上游一致。
3. 工具调用参数完整。
4. 图片请求按模型能力发送。
5. `cached_tokens` 正确计入缓存读取。
6. 429 能切换账号并按 `Retry-After` 冷却。
7. 401 不会尝试无效刷新。
8. 截断流不会返回成功。
9. 用户取消能中止上游请求。
10. 不向上游发送未声明的缓存参数和编造的输出上限。

## 17. 风控与使用边界

### 17.1 官方允许的接入方式

StepFun 官方明确支持通过 Base URL + API Key 接入第三方工具，例如 Claude Code、Cursor、Cline、OpenCode 等。因此个人在官方支持的工具中使用自己的 API Key 或 Step Plan 账号，属于正常接入。

### 17.2 明确受限的行为

《Step Plan 付费服务协议》明确：

- 订阅服务仅限开通账号自行使用。
- 不得出售、转让、出借、出租、分许可、转授权或提供给第三方使用。
- 不得使用非官方、未授权或未说明可适配的工具、插件、接口。
- 不得通过脚本、代理、令牌轮换、批量注册、逆向接口、异常并发、规避排队机制等方式绕过限制。
- 触发安全、风控、反欺诈或反滥用机制时，平台可限制、暂停或终止服务。

### 17.3 速率限制

API 存在并发、RPM、TPM 限制。Step Plan 虽然按月度 Credit 计费，但仍可能受到平台动态限流和套餐规则约束。

### 17.4 风险等级

| 使用方式 | 风险 |
| --- | --- |
| 自己账号在自己设备上代理到自己使用的客户端 | 较低 |
| 自己账号在多台自己的设备使用 | 中低，需遵守并发和 RPM |
| 多个客户端共享同一个 Key | 中，注意限流 |
| 多账号轮换以绕过限额 | 高 |
| 把代理公开给其他人使用 | 高 |
| 转售、出租、共享订阅额度 | 高，违反协议 |
| 高频并发、批量注册、逆向接口 | 高 |

### 17.5 代理设计约束

为避免触发风控，代理应当：

- 默认只监听本机回环地址。
- 不提供公开注册和多租户共享。
- 不自动注册账号。
- 不通过令牌轮换绕过限额。
- 严格遵守 RPM、TPM 和并发限制。
- 429 时退避，不立即重试。
- 不伪造设备标识。
- 不记录凭据。
- 提供访问 Token 和请求日志。
- 限制单账号并发和每日请求量。

### 17.6 结论

个人自用的本地代理接入官方客户端通常可行，但“代理到其他客户端”不等于没有风控。真正高风险的是共享订阅、公开代理、多账号轮换、异常并发和绕过限流。
