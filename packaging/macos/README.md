# macOS `.app` 与 `.dmg` 打包指南

使用 macOS 原生工具链（`go build` + `codesign` + `hdiutil`）构建 `Forklet.app` 与压缩镜像 `Forklet-<version>-darwin-arm64.dmg`。

## 一键构建（自动下载、缓存并强校验 Mihomo v1.19.34）

```sh
packaging/macos/build-dmg.sh
```

- 首次运行会自动从官方 GitHub Release 下载 `mihomo-darwin-arm64-v1.19.34.gz` 到 `~/Library/Caches/Forklet/`，强校验 SHA256 后内嵌进 `Forklet.app/Contents/Resources/core/mihomo`；
- 后续构建直接命中本地缓存，无需重复下载；
- 最终用户安装 `.dmg` 后**无需单独下载内核**，开箱即用。

## 可选参数

```sh
# 指定已有内核文件
MIHOMO_BIN=/path/to/mihomo VERSION=0.1.0 packaging/macos/build-dmg.sh

# 正式 Developer ID 签名
APPLE_SIGN_IDENTITY="Developer ID Application: Your Name (TEAMID)" packaging/macos/build-dmg.sh
```
