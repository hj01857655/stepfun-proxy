# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Stack

React + Vite + TypeScript，前端由 Go 代理在本机托管。

## Users

本机 StepFun 代理使用者，负责查看运行状态、排查客户端连接、确认缓存和协议测试结果。

## Product Purpose

提供 StepFun 本机代理的运营与排障仪表盘，让用户快速确认服务是否可用、请求是否命中缓存、协议检查是否通过，并取得客户端接入配置。

## Positioning

围绕真实代理运行数据与协议检查结果，而不是静态演示；所有 Key 和 Token 都不在页面中展示或存储到磁盘。

## Operating Context

用户在 Windows 本机运行 Go 代理，通过浏览器打开本地页面，查看状态并复制 OpenAI/Anthropic 客户端配置。

## Capabilities and Constraints

- 展示健康状态、请求数、错误数、流式请求数。
- 展示缓存命中、上下文压缩状态和 Responses 历史重放状态。
- 展示真实协议检查报告。
- 提供 OpenAI 与 Anthropic 客户端配置复制。
- 页面只能访问本机代理，鉴权 Token 仅保存在当前会话。
- 不展示 StepFun API Key 或本地 Token 明文。
- 配置为只读；修改环境变量后需重启代理。

## Brand Commitments

用户选择深色技术控制台风格。

## Evidence on Hand

- Go 代理的 `/health`、`/stats` 接口。
- `data/protocol-report.json` 真实协议检查报告。
- `README.md` 中的客户端配置说明。

## Product Principles

- 真实数据优先，不制造演示指标。
- 排障信息优先于装饰。
- 敏感凭据永不进入页面持久存储。
- 状态、错误和恢复操作必须清晰可见。
