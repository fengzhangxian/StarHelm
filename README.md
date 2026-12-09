<div align="center">
  <img src="docs/assets/logo.svg" alt="StarHelm Logo" width="108" height="108" />

  <h1>星舵 · StarHelm</h1>

  <p><strong>把分散的任务与多个 AI 智能体收拢到一个桌面驾驶舱，并行推进、实时盯盘、卡点拍板、一键验收回写。</strong></p>

  <p>
    <a href="https://github.com/fengzhangxian/StarHelm/releases"><img src="https://img.shields.io/github/v/release/fengzhangxian/StarHelm?style=flat-square&color=4F7CFF&label=Release" alt="Latest Release" /></a>
    <a href="https://github.com/fengzhangxian/StarHelm/stargazers"><img src="https://img.shields.io/github/stars/fengzhangxian/StarHelm?style=flat-square&color=F59E0B&label=Stars" alt="GitHub Stars" /></a>
    <img src="https://img.shields.io/badge/Platform-Windows%20%7C%20macOS-10B981?style=flat-square" alt="Platform" />
    <img src="https://img.shields.io/badge/Go-Zero%20CGO-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Zero CGO Go" />
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-6366F1?style=flat-square" alt="Apache-2.0 License" /></a>
  </p>

  <p>
    <a href="#核心能力">核心能力</a> ·
    <a href="#界面预览">界面预览</a> ·
    <a href="#工作流全景">工作流全景</a> ·
    <a href="#快速上手">快速上手</a> ·
    <a href="#本地开发与构建">本地开发</a> ·
    <a href="README.en.md"><strong>English</strong></a>
  </p>

  <br />

  <img src="docs/assets/hero-workbench.png" alt="StarHelm 主工作台：多源任务收件箱、统一实时终端与改动审查" width="100%" />
</div>

<br />

## 为什么做星舵？

当你同时用 **Claude Code、Codex、Orca、Cursor** 等多个 AI 智能体干活，任务又散落在 **云效、滴答清单、钉钉和本地待办** 时，日常研发很容易变成反复切窗口的体力活：

| 常见痛点 | 星舵（StarHelm）的解法 |
| :--- | :--- |
| 任务散在云效、滴答、钉钉里，来回切换容易漏单 | **统一收件箱 + 双向同步**：所有来源收拢到左侧栏，支持行内编辑、评论同步、转派与「已转交」闭环追踪 |
| 同时开四五个终端跑 AI，切来切去忘了谁卡住了 | **多智能体并发盯盘**：一屏并排监控所有工位，遇到确认项自动弹出卡点拍板，不再空等或漏看 |
| 多个任务改同一个仓库容易互相覆盖代码 | **Git Worktree 隔离 + 改动审查**：每条任务独立工作区，内置文件 Diff 审阅与仅回滚智能体改动的保护机制 |
| 需求太大要跨端协作，手动建子单、追进度太耗时 | **跨角色 AI 拆单**：自动识别服务端/客户端/前端/算法分工，一键建云效关联子单并追踪汇总验收 |
| 代码改完还要手写评论、流转状态、回复钉钉、记发版 | **一键闭环交付**：AI 润色验收评论与钉钉回复，按工作项类型智能流转状态，自动纳入生产发版中心 |

---

## 核心能力

### 1. 多源统一收件箱与双向同步
- **开箱即连，零额外环境依赖**：内置云效官方托管 MCP（引导浏览器一键获取 PAT）、滴答清单 OAuth / Token、钉钉直收与本地任务，无需提前安装第三方网关。
- **完整单据流转闭环**：支持行内修改处理人、状态、优先级、截止时间与标签；将任务转派给同事后平滑移入左侧 **「已转交」** 分组并附带 **8 秒撤销后悔药**，支持随时改派、一键收回，同事处理完转回给你时自动重新进入待办。
- **高密度效率交互**：支持 `Ctrl+K` 全局命令面板、多维组合筛选、保存常用筛选视图、置顶、搁置定时唤醒与预约派发。

### 2. 多智能体并行调度与统一实时终端
- **主流 AI 工位全覆盖**：自动探测本机 **Claude Code、Codex、Cursor、Orca、Antigravity CLI、T3 Code、DeepSeek Harness**，内置即开即用的 **Cloud AI**（兼容 OpenAI / DeepSeek / Claude / Ollama），并支持接入自定义 CLI 智能体。
- **60fps 统一实时终端**：支持「立即发送」与「排队发送」双模式（`Enter` 直发 / `Ctrl+Enter` 排队，可随时编辑与调整队列顺序）、`/` 斜杠命令补全、剪贴板贴图、精简视图切换与一键保留上下文中止本轮。
- **单任务 & 智能批处理**：支持多选待办合并打包派发，或用 `✦ 智能打包` 自动聚类相关任务，同一会话高效推进并逐项回写验收。

### 3. 六大驾驶舱视图 & 多角色适配
- **任务（`Ctrl+1`）**：高信息密度收件箱 + 实时终端/对话流 + 右侧溯源、评论与代码变更检查器。
- **盯盘（`Ctrl+2`）**：多智能体并排实时画布，支持卡点直达与状态一目了然。
- **泳道（`Ctrl+3`）**：按「待派发 → 排队/执行 → 待拍板 → 待验收 → 已闭环」可视化推进全局进度。
- **发版中心**：自动汇聚待发生产任务，支持按批次整理发布清单与标记上线。
- **效能看板**：今日完成、净消化量、7/14/30 天趋势图、来源/工位耗时统计与一键生成周报/日报素材。
- **自动化**：支持定时巡检、同步触发与自定义回调规则。
- **4 种工作角色模式**：首次启动可选 **研发 / 产品 / 运营 / 测试**，自动按角色精简界面，非研发同学也能零门槛使用。

### 4. 纯原生、轻量、精致的桌面体验
- **零 CGO 纯 Go 构建**：单二进制体积极小、启动迅速、内存占用低，数据全量存储于本机 SQLite，隐私完全可控。
- **便携免安装模式**：解压便携版即开即用，所有配置与数据隔离保存在同级 `data/` 目录。
- **12 套深/浅色主题**：支持毛玻璃透明度调节、星盘启动动效、系统托盘提醒与 GitHub Releases SHA-256 校验一键升级。

---

## 界面预览

### 多智能体实时盯盘（Matrix）
同时监控多个 AI 工位的实时终端与执行进展，卡点与待验收状态一目了然：

<img src="docs/assets/matrix-monitor.png" alt="StarHelm 多智能体实时盯盘视图" width="100%" />

### 研发泳道看板（Swimlane）
全局视角掌控所有任务所处阶段，拖拽流转、快速聚焦瓶颈：

<img src="docs/assets/swimlane-board.png" alt="StarHelm 研发泳道视图" width="100%" />

### 效能数据看板（Dashboard）
自动统计每日消化趋势、任务来源构成、各 AI 工位产出效率与待关注清单：

<img src="docs/assets/dashboard-analytics.png" alt="StarHelm 效能数据看板" width="100%" />

---

## 工作流全景

```mermaid
flowchart LR
  subgraph Sources["多源任务统一收拢"]
    S1["云效工作项"]
    S2["滴答清单"]
    S3["钉钉消息"]
    S4["本地待办"]
  end

  subgraph Cockpit["星舵驾驶舱"]
    C1["智能筛选 / 拆单 / 打包"]
    C2["任务队列 & 并发调度"]
  end

  subgraph Stations["多智能体并行工位（Worktree 隔离）"]
    A1["Claude Code / Codex"]
    A2["Orca / Cursor / T3 Code"]
    A3["Cloud AI / 自定义 CLI"]
  end

  subgraph Delivery["闭环交付"]
    D1["卡点拍板 & Diff 审查"]
    D2["AI 写评论 & 状态流转"]
    D3["发版中心 & 效能复盘"]
  end

  S1 & S2 & S3 & S4 --> C1 --> C2
  C2 --> A1 & A2 & A3
  A1 & A2 & A3 --> D1 --> D2 --> D3
```

---

## 快速上手

### 1. 下载安装

前往 [GitHub Releases](https://github.com/fengzhangxian/StarHelm/releases) 下载对应平台版本：

| 平台 | 标准安装包（推荐） | 免安装便携版 |
| :--- | :--- | :--- |
| **Windows (x64 / ARM64)** | `StarHelm-v*-windows-<arch>-setup.exe` | `StarHelm-v*-windows-<arch>-portable.zip` |
| **macOS (Apple Silicon / Intel)** | `StarHelm-v*-darwin-<arch>.dmg` | `StarHelm-v*-darwin-<arch>-portable.zip` |

<details>
<summary>便携模式与 macOS 首次打开说明</summary>

- **免安装便携模式**：解压便携版后直接运行，目录内自带 `StarHelm.portable` 标记，所有数据库与工作区均保存在同级 `data/` 目录，不写入系统注册表或开机自启项。
- **macOS 首次打开提示**：开源版暂未购买 Apple 开发者签名，首次打开如提示无法验证开发者，右键 `StarHelm.app` 选择「打开」，或在终端执行：
  ```bash
  xattr -cr /Applications/StarHelm.app
  ```

</details>

### 2. 三步开跑

1. **选择角色模式**：首次打开按引导选择「研发 / 产品 / 运营 / 测试」，星舵会自动探测本机已安装的 AI CLI 工具。
2. **连接至少一个 AI 引擎**：已有 Claude Code / Codex / Orca 等可直接使用；若暂未安装本地 CLI，填写任意 OpenAI 兼容 / DeepSeek / Ollama Key 即可启用 **Cloud AI**。
3. **按需接入任务源**：可在设置中一键接入 **云效**（引导获取 PAT）、**滴答清单**（OAuth 登录）或 **钉钉**，也可以先直接建本地任务体验。

---

## 常用快捷键

| 快捷键 | 功能 |
| :--- | :--- |
| `Ctrl / Cmd + K` | 打开全局命令面板（搜索任务、新建待办、切换视图与主题） |
| `Ctrl / Cmd + 1 / 2 / 3` | 快速切换「任务 / 盯盘 / 泳道」主视图 |
| `Enter` / `Ctrl + Enter` | 在实时终端中「立即发送」/「加入待发队列」 |
| `Shift + Enter` | 快捷按默认工位直跑选中待办 / 输入框换行 |

---

## 本地开发与构建

前置要求：**Go 1.24+**（纯 Go，零 CGO 依赖）。

```bash
# 1. 克隆仓库
git clone https://github.com/fengzhangxian/StarHelm.git
cd StarHelm

# 2. 运行测试
CGO_ENABLED=0 GOWORK=off go test -count=1 ./...

# 3. 本地构建
# Windows（生成可执行文件、便携 ZIP；已装 Inno Setup 6 时同步生成安装包）
pwsh -NoProfile -File scripts/build-windows.ps1 -Version 0.1.67 -Arch amd64

# macOS（生成 .app、便携 ZIP 与 .dmg）
bash scripts/build-macos.sh 0.1.67 arm64
```

---

## 参与贡献与支持

欢迎提交 [Issue](https://github.com/fengzhangxian/StarHelm/issues) 反馈使用问题或提出新点子，也欢迎直接提 PR！

如果 **星舵（StarHelm）** 帮你省下了每天来回切换任务和终端的时间，欢迎点一颗 **Star** 支持项目持续迭代 ⭐

## 开源协议

本项目基于 [Apache License 2.0](LICENSE) 协议开源。
