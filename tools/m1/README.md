# M1 技术验证工具

回答一个问题：**一个 Mihomo 进程能否同时承载两个订阅各自的固定端口，并在某条订阅故障时拒绝请求，而不直连、不串到另一条订阅。**

## 内容

| 路径 | 作用 |
| --- | --- |
| `config/core.yaml.tmpl` | 单进程内核配置模板：两个 `mixed` listener 分别绑定 `gate-a`/`gate-b`，各自的 `url-test` 组只用本订阅 provider，`empty-fallback: REJECT`，组内无 `DIRECT`。 |
| `fixture/` | 纯标准库测试夹具：两个只接受 CONNECT、只映射白名单地址的假上游（A/B），同一个目标地址经不同路由返回 `A`/`B`/`DIRECT` 三种出口标识；`SetHealthy(false)` 只让 `/health` 变 503，数据链路保持可用，用于区分"探测失败"与"链路失败"。 |
| `mihomo_test.go` | 启动真实内核的黑盒矩阵：健康路径、探测失败、链路断开、过滤零匹配；用 `lsof` 审计进程实际 TCP 监听（只允许 A、B、controller 三个 loopback 地址），退出后复查端口释放。 |
| `run.sh` | 一键运行：格式检查、`go vet`、夹具单测，设置 `MIHOMO_BIN` 时追加内核矩阵。 |

## 运行

```sh
# 仅夹具自测（不需要内核）
tools/m1/run.sh

# 完整矩阵：先获取固定版本内核（放在仓库外，勿提交）
gh release download v1.19.34 -R MetaCubeX/mihomo \
  -p 'mihomo-darwin-arm64-v1.19.34.gz' -D /tmp/mihomo-m1
gunzip /tmp/mihomo-m1/mihomo-darwin-arm64-v1.19.34.gz
chmod +x /tmp/mihomo-m1/mihomo-darwin-arm64-v1.19.34
MIHOMO_BIN=/tmp/mihomo-m1/mihomo-darwin-arm64-v1.19.34 tools/m1/run.sh
```

## 已知限制

- 仅在 macOS（darwin/arm64）上验证过；其他平台需替换对应内核资产。
- 测试要求 `lsof` 在 `PATH` 中（macOS 自带）。
- 测试使用临时端口，不占用产品规划的 7891 起；端口分配策略属于 M2 应用层职责。
- 结论与架构约束见 [docs/architecture.md](../../docs/architecture.md)。
