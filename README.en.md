<div align="center">
  <img src="docs/assets/logo.svg" alt="StarHelm Logo" width="108" height="108" />

  <h1>StarHelm (星舵)</h1>

  <p><strong>A native multi-agent engineering &amp; task orchestration cockpit — unify tasks from Yunxiao, TickTick/Dida365, DingTalk &amp; local todos, and orchestrate Claude Code, Codex, Orca &amp; Cloud AI in parallel.</strong></p>

  <p>
    <a href="https://github.com/fengzhangxian/StarHelm/releases"><img src="https://img.shields.io/github/v/release/fengzhangxian/StarHelm?style=flat-square&color=4F7CFF&label=Release" alt="Latest Release" /></a>
    <a href="https://github.com/fengzhangxian/StarHelm/stargazers"><img src="https://img.shields.io/github/stars/fengzhangxian/StarHelm?style=flat-square&color=F59E0B&label=Stars" alt="GitHub Stars" /></a>
    <img src="https://img.shields.io/badge/Platform-Windows%20%7C%20macOS-10B981?style=flat-square" alt="Platform" />
    <img src="https://img.shields.io/badge/Go-Zero%20CGO-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Zero CGO Go" />
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-6366F1?style=flat-square" alt="Apache-2.0 License" /></a>
  </p>

  <p>
    <a href="#key-features">Key Features</a> ·
    <a href="#screenshots">Screenshots</a> ·
    <a href="#how-it-works">How It Works</a> ·
    <a href="#quick-start">Quick Start</a> ·
    <a href="#build-from-source">Build from Source</a> ·
    <a href="README.md"><strong>简体中文</strong></a>
  </p>

  <br />

  <img src="docs/assets/hero-workbench.png" alt="StarHelm Main Workbench" width="100%" />
</div>

<br />

## Why StarHelm?

Running multiple AI coding agents (**Claude Code, Codex, Orca, Cursor**) while juggling tickets across **Yunxiao, TickTick/Dida365, DingTalk, and local notes** quickly turns into tab-switching chaos. StarHelm brings the entire loop into one lightweight native desktop app:

| Everyday Friction | How StarHelm Solves It |
| :--- | :--- |
| Tasks scattered across issue trackers, chats, and todo apps | **Unified Inbox with Two-Way Sync** — edit assignees, status, due dates, and comments inline with instant undo and a dedicated **Handed Off** tracker |
| Managing 4–5 agent terminals at once and missing prompts | **Live Multi-Agent Matrix** — monitor every running agent side-by-side with checkpoint approval dialogs when human input is needed |
| Concurrent agents clobbering each other's files | **Git Worktree Isolation & Surgical Rollback** — isolated worktrees per task, built-in diff review, and agent-only change rollback |
| Breaking down large requirements across teams | **Cross-Role AI Task Splitting** — decomposes requirements into clean subtasks, creates linked remote tickets, and tracks completion automatically |
| Manual status transitions, review notes, and release tracking | **Closed-Loop Delivery** — AI-drafted review comments, per-type workflow transitions (skipping no-op updates), and a built-in Release Center |

---

## Key Features

- **Multi-Source Unified Inbox**: Native two-way sync with **Alibaba Cloud Yunxiao** (official hosted MCP + guided PAT setup), **TickTick / Dida365** (OAuth / Token), **DingTalk**, and local tasks — zero external gateway dependencies required.
- **Multi-Agent Orchestration**: Auto-detects local **Claude Code, Codex, Cursor, Orca, Antigravity CLI, T3 Code, DeepSeek Harness**, ships with built-in **Cloud AI** (OpenAI-compatible / DeepSeek / Claude / Ollama), and supports custom CLI agents.
- **60fps Unified Real-Time Terminal**: Immediate (`Enter`) and queued (`Ctrl+Enter`) messaging, `/` slash command completion, clipboard image pasting, compact view toggle, and context-preserving turn cancellation.
- **Smart Batching & AI Decomposition**: Merge related tasks into a single agent session with `✦ Smart Pack`, or split large requirements across roles and auto-track child progress.
- **Six Focused Panels & Role Profiles**: Switch seamlessly across **Tasks**, **Live Matrix**, **Swimlane Kanban**, **Release Center**, **Analytics Dashboard**, and **Automations**, with tailored presets for **Developer / PM / Ops / QA** roles.
- **Lightweight, Local-First Desktop App**: Zero-CGO Go binary, local SQLite storage, portable ZIP mode, 12 dark/light themes, system tray notifications, and SHA-256 verified GitHub Releases auto-update.

---

## Screenshots

### Multi-Agent Live Matrix
Monitor multiple parallel AI agents side-by-side with real-time streaming output and checkpoint highlights:

<img src="docs/assets/matrix-monitor.png" alt="StarHelm Live Matrix Monitor" width="100%" />

### Swimlane Kanban Board
Track every task across Inbox, Running, Needs Decision, Review, and Completed stages at a glance:

<img src="docs/assets/swimlane-board.png" alt="StarHelm Swimlane Board" width="100%" />

### Analytics Dashboard
Visualize daily throughput, source breakdown, per-station efficiency, and focus items:

<img src="docs/assets/dashboard-analytics.png" alt="StarHelm Analytics Dashboard" width="100%" />

---

## How It Works

```mermaid
flowchart LR
  subgraph Sources["Task Sources"]
    S1["Yunxiao"]
    S2["Dida365 / TickTick"]
    S3["DingTalk"]
    S4["Local Tasks"]
  end

  subgraph Cockpit["StarHelm Cockpit"]
    C1["Triage / AI Split / Smart Pack"]
    C2["Queue & Concurrency Scheduler"]
  end

  subgraph Stations["Parallel Agent Stations (Git Worktrees)"]
    A1["Claude Code / Codex"]
    A2["Orca / Cursor / T3 Code"]
    A3["Cloud AI / Custom CLI"]
  end

  subgraph Delivery["Closed-Loop Delivery"]
    D1["Checkpoint & Diff Review"]
    D2["AI Comments & Remote Writeback"]
    D3["Release Center & Analytics"]
  end

  S1 & S2 & S3 & S4 --> C1 --> C2
  C2 --> A1 & A2 & A3
  A1 & A2 & A3 --> D1 --> D2 --> D3
```

---

## Quick Start

Download the latest build from [GitHub Releases](https://github.com/fengzhangxian/StarHelm/releases):

| Platform | Installer (Recommended) | Portable Archive |
| :--- | :--- | :--- |
| **Windows (x64 / ARM64)** | `StarHelm-v*-windows-<arch>-setup.exe` | `StarHelm-v*-windows-<arch>-portable.zip` |
| **macOS (Apple Silicon / Intel)** | `StarHelm-v*-darwin-<arch>.dmg` | `StarHelm-v*-darwin-<arch>-portable.zip` |

- **Portable Mode**: Unzip the portable build and run directly. All SQLite data and workspaces stay inside the adjacent `data/` directory.
- **macOS Gatekeeper**: Since open-source releases are unsigned, right-click `StarHelm.app` → **Open**, or run `xattr -cr /Applications/StarHelm.app`.

---

## Build from Source

Requires **Go 1.24+** (pure Go, `CGO_ENABLED=0`).

```bash
git clone https://github.com/fengzhangxian/StarHelm.git
cd StarHelm

# Run tests
CGO_ENABLED=0 GOWORK=off go test -count=1 ./...

# Build for Windows
pwsh -NoProfile -File scripts/build-windows.ps1 -Version 0.1.67 -Arch amd64

# Build for macOS
bash scripts/build-macos.sh 0.1.67 arm64
```

---

## Contributing & Support

Issues and pull requests are welcome! If StarHelm helps streamline your AI-assisted engineering workflow, consider giving the repo a **Star** ⭐

## License

Licensed under the [Apache License 2.0](LICENSE).
