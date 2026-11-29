# 星舵 · StarHelm

**星舵（StarHelm）** 是一款跨平台（Windows / macOS）原生多智能体研发与任务调度桌面客户端。它把分散在 **云效、滴答清单、钉钉与本地待办** 中的任务统一收拢到一个轻盈高效的驾驶舱里，驱动本地 **Claude Code、Codex、Orca、Antigravity、T3 Code** 等智能体并行推进、实时盯盘、卡点审批与结果验收。

[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/release/fengzhangxian/StarHelm)](https://github.com/fengzhangxian/StarHelm/releases)

## 核心特性

- **统一收件箱与多源双向同步**：接入云效工作项、滴答清单（OAuth / Token / MCP）与钉钉实时消息（dws），支持多维筛选、排序、评论同步与行内就地编辑。
- **多智能体工位调度**：自动探测本机 Claude Code、Antigravity、Orca Desktop、T3 Code 等工位，支持单任务/批量合并派发、独立 Git Worktree 隔离、运行中实时追问与参数热调整。
- **多面板架构与数据看板**：
  - **任务（`Ctrl+1`）**：紧凑侧栏 + 聚焦实况流与详情检查器。
  - **盯盘（`Ctrl+2`）**：多智能体并排实时监控与动态 SVG 连线。
  - **看板（`Ctrl+3`）**：今日完成、待办积压、逾期提醒、7/14/30 天趋势图、来源分布、工位耗时统计与一键复制日报摘要。
  - 预留左侧导航栏插件面板扩展接口（`window.starhelmPanels`）。
- **精致桌面体验**：内置 12 套深/浅色主题、毛玻璃透明效果、星舵专属星盘启动动画、系统托盘与自定义合成音效。
- **GitHub 自动更新**：设置内「关于与更新」支持从 GitHub Releases 自动检查版本、校验 SHA-256 并按当前系统与运行模式（安装版 / 便携版）一键升级。

## 下载与安装

前往 [GitHub Releases](https://github.com/fengzhangxian/StarHelm/releases) 下载适配系统的版本：

| 平台 | 标准安装包 | 免安装便携版 |
| :--- | :--- | :--- |
| **Windows (x64 / ARM64)** | `StarHelm-v*-windows-<arch>-setup.exe` | `StarHelm-v*-windows-<arch>-portable.zip` |
| **macOS (Apple Silicon / Intel)** | `StarHelm-v*-darwin-<arch>.dmg` | `StarHelm-v*-darwin-<arch>-portable.zip` |

- **免安装便携模式**：解压便携版后直接运行。目录中自带 `StarHelm.portable` 标记文件，所有数据库与任务工作区都会保存在同级 `data/` 目录下，不写入系统应用目录或开机自启项。
- **macOS 首次打开提示**：由于开源版本暂未购买 Apple 开发者签名，首次打开若被拦截，请右键 `StarHelm.app` 选择「打开」，或在终端执行 `xattr -cr StarHelm.app`。

## 本地开发与构建

前置依赖：Go 1.24+（零 CGO，纯 Go 构建）。

```bash
# 运行全部单元测试
CGO_ENABLED=0 GOWORK=off go test -count=1 ./...

# Windows 构建（生成二进制、便携版 ZIP；若本机安装了 Inno Setup 6 同时生成安装包）
pwsh -NoProfile -File scripts/build-windows.ps1 -Version 0.1.0 -Arch amd64

# macOS 构建（生成 .app、便携版 ZIP 与 .dmg 安装包）
bash scripts/build-macos.sh 0.1.0 arm64
```

## 开源协议

本项目基于 [Apache License 2.0](LICENSE) 协议开源。
