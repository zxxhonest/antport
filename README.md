# <img src="./web/public/ant.svg" width="28" height="28" align="absmiddle" alt="AntPort" /> AntPort

> *We don't make devices. Our ants port them everywhere.*

AntPort 是一套基于 Go 语言构建的局域网软件定义外设总线（Software-Defined Peripheral Bus），采用 **控制集中（`antportd`）、数据直连（`ant-agent` ↔ `ant-agent` QUIC P2P）** 的两进程架构，配合 **Vue 3 前后端分离 Web 控制台**，实现跨 Linux / Windows / macOS 的低延迟键鼠共享、音频路由与多 AP 蓝牙漫游。

## 工程目录概览

- `cmd/antportd`：服务端入口（控制中枢 + REST/WebSocket 管理 API + CLI 子命令）
- `cmd/ant-agent`：统一终端入口（内置逻辑 Worker 物理外设接入与逻辑 Client 虚拟外设注入）
- `api/`：Protobuf 协议规范（`api/proto/antport/v1`）与前后端 OpenAPI 契约（`api/openapi`）
- `internal/hub/`：`antportd` 服务端核心领域模型、注册表、路由状态机、控制面与 Web API
- `internal/agent/`：`ant-agent` 运行时与跨平台 HID / Audio / Bluetooth 驱动适配
- `internal/p2p/`：Agent-to-Agent QUIC 双向 mTLS 直连传输层
- `internal/security/`：内置轻量 CA、入网 Token 与节点证书签发
- `pkg/protocol/`：24 字节零分配数据面二进制帧编解码与标准 USB HID Usage 键码表
- `web/`：Vue 3 + TypeScript + Vite 前后端分离控制台

## 快速编译

```bash
# 编译服务端与终端代理
make build

# 开发模式启动前端（独立 Vite 服务，自动代理 /api 与 /ws 到 antportd）
cd web && npm install && npm run dev

# 生产单二进制构建（可选内嵌 Vue 构建产物）
make build-hub-embedded
```
