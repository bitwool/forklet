# Forklet 技术实现文档

Forklet 是一个基于 Go 开发的 macOS（`darwin/arm64`）桌面代理端口管理工具。它通过托管单个受限配置的 Mihomo 内核进程，为每条代理订阅分配一个永久固定的本机回环端口（`127.0.0.1:<port>`），让不同应用可以同时、独立地选用不同订阅。

---

## 1. 核心契约与边界

- **固定端口**：每条启用订阅绑定唯一的 `127.0.0.1:<port>` `mixed` 入口（同时支持 HTTP 代理、HTTPS `CONNECT`、SOCKS5 TCP）；订阅更新、切换节点或启停均不改变端口。端口被外部占用时明确报错，绝不自动漂移端口。
- **订阅隔离**：节点归属严格按订阅 ID（`sub-<hex>`）隔离，支持不同订阅存在同名节点而不串线。
- **故障闭合（Fail-Closed）**：订阅失效、全部节点探测失败或正则匹配为空时，对应端口严格拒绝请求，既不回退直连，也不借用其他订阅。
- **不接管系统流量**：强制关闭 `allow-lan`、`ipv6`、`dns`、`tun` 与 `profile.store-selected`；不修改 macOS 系统代理，应用是否走代理由其自身配置决定。

---

## 2. 整体架构与模块划分

技术栈保持极简：Go `1.26.0`，仅依赖 `github.com/vivaui/viva v0.6.10`（桌面 UI）与 `gopkg.in/yaml.v3`，外部托管经 SHA256 强校验的 **Mihomo v1.19.34**。

```
cmd/forklet/               入口、单实例锁、macOS 菜单栏托盘与退出清理
internal/
├── model/                 数据模型（Subscription、Node、ListenState/HealthState、Runtime 快照）
├── store/                 订阅 JSON 原子持久化（tmp+fsync+rename）、输入校验、运行目录路径解析
├── sub/                   HTTPS 安全拉取、协议白名单节点重建、正则过滤与 provider YAML 序列化
├── core/                  Mihomo 单进程托管、SHA256 核验、配置渲染、Controller API、lsof 监听审计、PID 锁
├── supervisor/            应用层监督者：编排存储/拉取/热更新、闸门 reconcile、端到端端口检测、崩溃退避重启
├── logx/                  正则脱敏日志（屏蔽完整 URL 与常见凭据）、10 MB × 5 文件轮转 + 500 条环形缓冲
├── ui/                    Viva 单窗口界面（左侧固定导航 + 6 个独立页面，无锁快照读取）
├── autostart/             macOS LaunchAgent（~/Library/LaunchAgents/dev.forklet.app.plist）开机自启
└── buildinfo/             构建版本与时间注入（-ldflags -X）
packaging/macos/           .app / .dmg 构建脚本、Info.plist 模板与源图标
tools/m1/                  单进程多端口隔离与故障闭合的真实内核黑盒验收套件
```

---

## 3. 单进程多端口拓扑与内核约束

以下拓扑与实现约束均由 [tools/m1/run.sh](../tools/m1/run.sh) 在真实 **Mihomo v1.19.34**（`darwin/arm64`，压缩包 SHA256 `1a7a20eca63fbbaec90137717465bfde488d0db2a3a79b8fadebf9b2545b6e4c`，解压二进制 SHA256 `a55a9073f9b7b1fa596a82c034d2dae3407ec34732102b6e42c5513ce3033f34`）上通过黑盒实测与源码复核确立：

### 3.1 渲染拓扑（`internal/core/config.go`）

每条启用订阅 `id` 在单份运行时配置中生成一组完全独立的链路：

```text
127.0.0.1:<port> (mixed, udp=false, name=input-<id>)
        │  proxy + IN-NAME 规则兜底
        ▼
gate-<id> (select) ── 默认首位: REJECT
        │             自动模式: auto-<id>
        │             手动锁点: <本订阅 provider 内指定节点>
        ▼
auto-<id> (url-test, empty-fallback: REJECT, expected-status: '204', tolerance: 50)
        │
        ▼
provider-<id> (本地 file provider，仅包含白名单重建后的合规节点)
```

规则列表末尾固定追加 `MATCH,REJECT`，全局不包含任何 `DIRECT` 出口。

### 3.2 四条关键实测约束

1. **不能依赖 provider 顶层的 `alive` 或全局 `history`**
   Mihomo 的 `URLTest` 在目标返回非预期状态码（如 503，不满足 `expected-status: '204'`）时，仅将按 URL 分组的 `extra[testURL].history` 记为 `delay=0`，而顶层 `alive` 仍可能为 `true`、全局 `history` 仍记录耗时。因此应用层健康判定（`core.EvaluatePerURLHealth`）**只读取 `extra[healthURL].history` 最新记录**，且配置中 `expected-status` 必须为字符串 `'204'`。
2. **故障闭合必须由应用层监督者完成**
   Mihomo 的 `url-test` 在全部候选节点探测失败时仍会选用 `proxies[0]`，不具备自动闭合能力。因此 `gate-<id>` 默认指向 `REJECT`，由 `Supervisor` 在启动、更新及周期巡检时依据 per-URL 探测结果主动调用 Controller API 切换至 `auto-<id>` / 手动节点，或切回 `REJECT`。
3. **显式加固 `empty-fallback: REJECT`**
   Mihomo 中 `url-test` 的 `empty-fallback` 缺省值为 `COMPATIBLE`（近似直连），因此每条订阅的 `auto-<id>` 均强制写入 `empty-fallback: REJECT`，确保零候选节点时不会放行流量。
4. **进程级监听审计**
   每次内核启动或热重载后，通过 `lsof -nP -a -p <pid> -iTCP -sTCP:LISTEN -Fn` 校验子进程实际监听的 TCP 集合是否严格等于 `{controller, 已启用订阅端口...}`，防止配置漂移或非回环监听泄露。

### 3.3 复跑内核验证矩阵

内核升级或扩展到其他平台前，必须使用目标二进制重跑 M1 验证矩阵：

```sh
# 仅运行纯标准库夹具测试
tools/m1/run.sh

# 运行包含真实 Mihomo 进程的完整 10 项黑盒矩阵
MIHOMO_BIN=/path/to/mihomo tools/m1/run.sh
```

验证覆盖：默认闭闸拒绝、双订阅同名节点 HTTP/CONNECT/SOCKS5 隔离、503 探测失败闭合、上游断连闭合、零匹配 `empty-fallback: REJECT`、进程级 `lsof` 监听审计及退出后端口全释放。

---

## 4. 核心流水线实现

### 4.1 订阅拉取、白名单净化与正则过滤（`internal/sub`）

- **安全拉取（`fetch.go`）**：仅接受 `https://` 地址；默认 15 秒超时、4 MiB 响应体上限、最多 5 次重定向；`CheckRedirect` 拦截任何降级至非 HTTPS 的跳转；错误信息中的 URL 自动经 `model.MaskURL` 脱敏。
- **白名单节点重建（`parse.go`）**：
  - 仅解析 Clash YAML 中的 `proxies` 列表，丢弃上游规则、代理组、脚本和外部 provider。
  - 严格限制协议白名单：`ss`、`trojan`、`vless`、`vmess`、`http`、`socks5`；强制 `udp: false`；仅拷贝各协议允许的认证、TLS 与传输（`tcp`/`ws`/`grpc`）字段，不透传任何未知字段。
  - 显式拒绝 `direct`/`reject`/`reject-drop`/`pass`/`compatible`、回环/未指定地址（`localhost`、`127.0.0.0/8`、`::1`、`0.0.0.0`）以及含 `dialer-proxy`/`interface-name`/`routing-mark` 链引用的节点。
  - 单订阅内出现重名节点时，以 `#<server>:<port>` 稳定去重，避免上游排序变动导致手动锁点漂移。
- **更新语义严格区分（`supervisor.go` + `store.go`）**：
  - **下载或解析失败**：保留 `LastValidNodes` 快照与旧配置时间，记录 `LastFetchErr`；若旧配置仍有健康节点则进入 `HealthStaleFallback`，无旧配置则维持阻断。
  - **解析成功但匹配数为 0**：视为有效空集，立即写空 provider 文件并闭闸（`HealthNoMatch`），绝不沿用旧节点。
  - **仅修改过滤正则**：直接对已缓存的 `LastCompliantNodes` 本地重过滤并调用单 provider 热重载（`PUT /providers/proxies/provider-<id>`），不重新发起网络拉取。
  - **修改订阅 URL**：立即清空缓存节点与手动锁点，写空 provider 并闭闸，等待重新拉取。

### 4.2 应用层监督者与并发模型（`internal/supervisor`）

- **状态解耦**：`ListenState`（`stopped`/`starting`/`listening`/`conflict`/`core_exited`）与 `HealthState`（`stopped`/`testing`/`available`/`no_match`/`all_failed`/`stale_fallback`/`conflict`/`core_exited`）分离建模，避免将“端口正在监听”误报为“代理可用”。
- **并发与锁分层**：
  - `opMu`：串行化配置变更、订阅拉取、内核同步与闸门 reconcile，消除并发修改竞态。
  - `mu`（`RWMutex`）：仅保护内存中的实时状态字典；`CoreRuntime` 另通过 `atomic.Pointer` 无锁发布，确保 UI 主线程读取 `Snapshot()` 不会被耗时操作阻塞。
- **闸门 reconcile 与定时巡检**：
  - `reconcileLoop` 每 60 秒执行一次被动巡检（默认读已有 per-URL 历史，仅在无历史时主动触发一次探测），并检测先前冲突的外部端口是否已释放以自动恢复绑定。
  - 支持单订阅内手动锁定单个节点（`SelectNode`），复用 `gate-<id>` 的 `select` 能力；被锁节点探测失败或从订阅消失时同样自动闭闸。
- **端到端端口检测（`CheckPort`）**：并发通过 `127.0.0.1:<port>` 实际发起 HTTP、HTTPS `CONNECT` 与 SOCKS5 TCP 三路请求，分别记录耗时，不以单节点测速替代端口连通性验证。
- **内核异常退出保护**：子进程非预期退出时立即将受影响订阅标记为 `ListenCoreExited` / `HealthCoreExited`、不启用替代出口，并按 `1s → 5s → 15s` 退避尝试最多 3 次自动重启（稳定运行 2 分钟后重置计数）。

### 4.3 进程托管、安全加固与脱敏日志（`internal/core`, `internal/logx`）

- **单实例与孤儿清理**：主程序结合 Viva `singleinstance` 与 `runtime/forklet.lock` 排他 `flock` 防止双开；记录 `runtime/mihomo.pid`，异常崩溃后重启前会校验进程名（`ps -o comm=` 含 `mihomo`）再清理残留内核，防止 PID 复用误杀。
- **内核隔离与鉴权**：
  - 启动前核验 Mihomo 二进制 SHA256 与 `-v` 版本号（按路径/大小/mtime 缓存结果）。
  - Controller 绑定 `127.0.0.1:<随机临时端口>` 并生成 24 字节随机 Hex Bearer Secret。
  - 子进程仅透传隔离的 `HOME`/`TMPDIR`（指向 `runtimeDir`）与 `PATH`；所有数据目录权限 `0700`，配置与状态文件权限 `0600`。
- **脱敏轮转日志**：`logx.Sanitize` 统一将完整 URL 脱敏为 `scheme://host/***`，并屏蔽 `bearer`、`password`、`secret`、`token`、`uuid` 等凭据片段；同时写入内存 500 条环形缓冲与 `10 MB × 5` 份轮转文件（macOS 默认位于 `~/Library/Logs/Forklet/app.log`）。

---

## 5. 桌面界面与 macOS 集成

- **Viva 单窗口架构（`internal/ui`）**：左侧固定导航栏（212px，底部常驻监听端口数、可用数、内核状态与版本号）+ 右侧 6 个独立卡片页（首页、订阅、节点、端口检测、脱敏日志、内核与审计）。界面层将底层“闸门/reconcile”转译为“放行中 / 已阻断”等直白文案。
- **主线程安全刷新**：`Supervisor` 状态变更回调经 `atomic.Bool` 合并后通过 `app.Invalidator.Post` 投递到 UI 线程拉取不可变快照重绘。
- **托盘与开机自启**：
  - `cmd/forklet/tray.go` 生成 36×36 黑白模板图标挂载至 macOS 菜单栏；存在托盘时关闭主窗口默认隐藏而非退出，仅从托盘菜单或信号退出时终止内核并释放全部端口。
  - `internal/autostart` 通过写入/移除 `~/Library/LaunchAgents/dev.forklet.app.plist`（携带 `--background` 参数）管理登录自启，拒绝在 `/AppTranslocation/` 或 `/Volumes/` 临时路径下开启。
- **数据目录与打包**：
  - macOS 默认数据目录 `~/Library/Application Support/Forklet`，日志目录 `~/Library/Logs/Forklet`，支持 `FORKLET_DATA_DIR` / `FORKLET_MIHOMO_BIN` 环境变量覆盖以便开发测试。
  - [packaging/macos/build-dmg.sh](../packaging/macos/build-dmg.sh) 一键构建 `darwin/arm64` 二进制、自动下载缓存并校验 Mihomo v1.19.34、生成 `.icns`、执行 `codesign` 并打包为 `.dmg`。

---

## 6. 已知限制

- **平台依赖**：当前面向 macOS（`darwin/arm64`），监听审计依赖 `lsof`、剪贴板复制依赖 `pbcopy`、开机自启依赖 `LaunchAgent`。
- **订阅格式**：解析器当前仅支持标准 Clash YAML（包含 `proxies` 列表），不解析 Base64/URI 订阅文本。
- **热重载窗口**：启停订阅或修改端口触发整份配置热重载（`PUT /configs?force=true`）时，各订阅闸门会先回到默认 `REJECT`，再由监督者重新探测打开。
