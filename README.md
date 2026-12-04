# Forklet

**多订阅固定本机端口代理管理器（macOS / `darwin/arm64`）。**

Forklet 为每条代理订阅分配一个永久固定的本机回环端口（`127.0.0.1:<port>`），让不同应用（浏览器、终端、IDE、CLI 工具等）可以并行选用不同订阅——只需在应用里填一次本机代理地址，后续订阅更新、自动换点或启停均无需修改端口。

---

## 核心特性

- **固定混合入口**：每条启用订阅独占一个 `127.0.0.1:<port>` `mixed` 端口，同时接受 HTTP 代理、HTTPS `CONNECT` 与 SOCKS5 TCP；端口冲突时直接报错，绝不自动更换端口。
- **严格订阅隔离**：单 Mihomo 进程承载多条订阅，节点归属按订阅 ID 隔离，支持不同订阅存在同名节点而不串线。
- **故障闭合（Fail-Closed）**：无匹配节点、全部节点测速失败或内核异常退出时，对应端口严格拒绝请求，**不回退直连，不借用其他订阅**。
- **不接管系统流量**：强制关闭 `allow-lan`、`ipv6`、`dns`、`tun` 与系统代理修改；应用是否走代理由其自身配置决定。
- **订阅白名单净化**：强制 HTTPS 拉取（禁止降级重定向，限制超时与响应体大小）；仅提取 Clash YAML 中直接声明的远程节点，按协议白名单（`ss` / `trojan` / `vless` / `vmess` / `http` / `socks5`）重建字段，剔除 `DIRECT` / `REJECT` / 回环地址 / `dialer-proxy` 与未知字段。
- **原生轻量桌面端**：基于 [Viva v0.6.10](https://github.com/vivaui/viva/tree/v0.6.10) 构建单窗口界面与 macOS 菜单栏托盘，支持节点正则过滤、单节点手动锁定、三协议端到端端口检测、进程级 `lsof` 监听审计、脱敏轮转日志与 LaunchAgent 开机自启。

### 明确不做

不设置系统代理、不启用 TUN / 透明代理、不做规则编辑器或分应用分流、不做 UDP 转发与局域网共享、不做内核静默在线升级。

---

## 快速开始

### 环境要求

- macOS 13.0+（`darwin/arm64`）
- Go 1.26+（含 Xcode Command Line Tools，Viva 原生界面需要 CGO）
- [Mihomo v1.19.34](https://github.com/MetaCubeX/mihomo/releases/tag/v1.19.34)（打包脚本会自动下载、缓存并校验 SHA256）

### 方式一：打包为 `.app` 与 `.dmg`（推荐）

```sh
packaging/macos/build-dmg.sh
```

脚本会自动编译 `Forklet.app`，从官方 Release 下载并校验 Mihomo `v1.19.34` 内嵌进应用包，最终在 `dist/` 下生成 `Forklet-<version>-darwin-arm64.dmg`（及 `.sha256`）。更多构建与签名参数见 [packaging/macos/README.md](packaging/macos/README.md)。

### 方式二：源码直接运行（开发调试）

```sh
# 1. 下载并解压固定版本 Mihomo（放到仓库外）
gh release download v1.19.34 -R MetaCubeX/mihomo \
  -p 'mihomo-darwin-arm64-v1.19.34.gz' -D /tmp/forklet-core
gunzip /tmp/forklet-core/mihomo-darwin-arm64-v1.19.34.gz
chmod +x /tmp/forklet-core/mihomo-darwin-arm64-v1.19.34

# 2. 启动 Forklet（可选 FORKLET_DATA_DIR 隔离本地开发数据）
FORKLET_MIHOMO_BIN=/tmp/forklet-core/mihomo-darwin-arm64-v1.19.34 \
  go run ./cmd/forklet
```

默认数据与日志位置：
- 配置与运行时数据：`~/Library/Application Support/Forklet`
- 脱敏轮转日志：`~/Library/Logs/Forklet/app.log`（10 MB × 5 份）

---

## 使用流程

1. 在**订阅**页点击 **+ 新增订阅**，填写 Clash YAML 格式的 `https://` 订阅地址、固定本机端口（如 `7891`）及可选节点过滤正则；保存后会自动完成首次拉取与白名单解析。
2. 打开该订阅的启用开关，等待测速完成并进入「放行中」。
3. 在**端口检测**页验证该端口的 HTTP / HTTPS `CONNECT` / SOCKS5 端到端连通性。
4. 复制 `127.0.0.1:<port>` 填入目标应用的代理设置即可。

---

## 测试与内核验证

```sh
# 运行全部单元测试
go test ./...

# 仅运行纯标准库测试夹具
tools/m1/run.sh

# 启动真实 Mihomo 内核执行隔离与故障闭合黑盒矩阵（升级内核或跨平台时必跑）
MIHOMO_BIN=/tmp/forklet-core/mihomo-darwin-arm64-v1.19.34 tools/m1/run.sh
```

---

## 项目结构与文档

- [docs/architecture.md](docs/architecture.md)：整体架构、Mihomo 单进程多端口拓扑约束、白名单净化流水线与并发模型说明。
- [packaging/macos/README.md](packaging/macos/README.md)：macOS `.app` 与 `.dmg` 打包及签名说明。
- [tools/m1/README.md](tools/m1/README.md)：真实内核多端口隔离与故障闭合黑盒测试说明。

---

## 致谢与许可证

- 本项目源码基于 [MIT License](LICENSE) 开源。
- 内核托管依赖 [MetaCubeX/mihomo](https://github.com/MetaCubeX/mihomo)（固定验证版本 `v1.19.34`，GPL-3.0）。若分发包含内嵌 Mihomo 二进制的 `.dmg` 安装包，请遵守其上游许可证要求并保留对应版本与源码出处说明。
- 桌面界面基于 [vivaui/viva](https://github.com/vivaui/viva)（`v0.6.10`）。
