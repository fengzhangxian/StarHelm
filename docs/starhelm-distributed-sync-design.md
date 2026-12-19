# StarHelm 分布式多端同步方案详细设计

> 版本：v1.10（最终封版） · 日期：2026-12-19 · 架构基线：StarHelm 桌面端（纯 Go + SQLite）、StarHelm Connect 与 StarHelm Mobile

## 1. 背景与设计目标

当用户在多台台式机（如公司主力机、家里主机、备用工作站）上使用 StarHelm 时，单机 SQLite 架构存在两个核心痛点：

1. **多机状态割裂与重复触发**：本地快录任务、任务整理状态、交付总结、代码评审草稿、自动化规则与对话上下文仅存在单机；多台电脑同时拉取钉钉、云效或滴答清单时，容易产生重复任务卡片、重复触发 AI 评审或重复回写外部评论。
2. **任务与本地智能体强耦合**：星舵的任务绑定了本机代码路径、Git Worktree、活跃的智能体进程（Claude / Codex / Orca 等）和实时终端流，不能简单拷贝整个数据库文件，也无法把正在运行的本地进程直接迁移到另一台电脑。

本方案采用 **本地优先（Local-First）+ 无主分布式操作日志（Masterless OpLog）+ 加密哑信箱（Dumb Mailbox）+ Connect 实时直控** 的双通道架构，确立五条核心边界：

1. **无主平等、本地优先**：每台电脑地位完全平等，继续读写本地 SQLite，断网或单机故障不影响本地使用，任意一台电脑重装或退役不丢数据。
2. **任务账本与本机执行彻底解耦**：逻辑任务与共享业务数据全网收敛；本机路径、活跃进程、完整终端流留在本机，通过执行归属与投影实现跨机协同。
3. **免账号多用户强隔离**：沿用自证身份与端到端加密（E2EE），通过独立空间 `spaceId`、成员公钥白名单与独立加密主密钥实现多用户零知识隔离，预留 `accountId` 未来账号扩展位。
4. **零外部污染的跨机代码接力**：默认通过加密工作区增量包（含已跟踪 `git diff` 与受控新建未跟踪文本文件）经信箱交接未提交改动，不触发公司 Git 远端 CI/CD 流水线，不留下垃圾分支；Git WIP 分支仅作为按仓库显式开启的可选能力。
5. **复用现有底座**：保持 100% 纯 Go（零 CGO）与单二进制交付，跨机实时终端、Checkpoint 审批与追问直接复用现有的 StarHelm Connect 通道。

---

## 2. 总体架构与双通道设计

系统将多端协同拆为**状态同步通道（异步、可离线）**与**实时操控通道（在线、低延迟）**两条解耦链路：

```mermaid
flowchart TB
    subgraph PC_A["台式机 A（本地 SQLite + 本地智能体）"]
        A_UI["桌面端 UI"]
        A_SYNC["分布式同步引擎（HLC + OpLog + 租约）"]
        A_CONN["Connect Remote Bridge"]
        A_AGENT["本地工位（Claude / Codex / Orca）"]
        A_UI --> A_SYNC
        A_UI --> A_AGENT
        A_CONN --> A_AGENT
    end

    subgraph PC_B["台式机 B（本地 SQLite + 本地智能体）"]
        B_UI["桌面端 UI"]
        B_SYNC["分布式同步引擎（HLC + OpLog + 租约）"]
        B_CONN["Connect Peer Client"]
        B_AGENT["本地工位"]
        B_UI --> B_SYNC
        B_UI --> B_CONN
        B_UI --> B_AGENT
    end

    BOX["加密哑信箱（starhelm-relay 盲信箱 / WebDAV / 可扩展 S3-OSS，按 spaceId 与 hostId 分区只追加）"]
    MOB["StarHelm Mobile（移动端）"]

    A_SYNC -- "推送加密 OpLog / 快照 / 租约 / 工作区增量包" --> BOX
    B_SYNC -- "拉取合并其他主机 OpLog 与快照" --> BOX
    A_SYNC -. "同内网在线时直连热同步（加速）" .- B_SYNC
    B_CONN == "实时终端 / Checkpoint 审批 / 追问 / 在线交接（LAN > Tailscale > Relay）" ==> A_CONN
    MOB -. "连接任意在线主机（推送严格归属执行机与 Intake 持锁机）" .- A_CONN
```

| 通道 / 组件 | 承担职责 | 明确不承担 |
|---|---|---|
| **本地分布式同步引擎** | 生成混合逻辑时钟（HLC）与字段级操作日志；同事务落盘与防回声合并；读写加密信箱；维护任务、代码评审、自动化与来源拉取租约；执行快照压缩与孤儿附件清理 | 不直接同步活跃进程与高频原始终端流；不要求所有电脑同时在线 |
| **加密哑信箱（`SyncMailbox`）** | 按 `spaceId` 多用户隔离与 `hostId` 单写者隔离的只追加密文存储、租约条件写（CAS）与内容寻址大块存储；首期支持扩展版 `starhelm-relay` 盲信箱与 WebDAV | 不解析业务内容；不接触明文密钥与明文任务；不承担任务调度 |
| **Connect 实时操控通道** | 复用现有 Ed25519 / X25519 + AES-256-GCM 隧道，按 `mobile` 与 `desktop_peer` 分级白名单与独立配额提供跨机实时终端、审批、追问、停止与在线交接指令 | 不做离线任务持久化；不替代异步账本同步 |

---

## 3. 全量数据覆盖、三层拆分与外键统一

对照 `internal/store/sqlite.go` 现有的 15 张数据表与 `internal/domain/models.go` 的领域模型，明确每一类数据的同步归属与合并语义，不留同步盲区。

### 3.1 现有全量数据同步矩阵

| 现有表 / 数据类别 | 同步层级 | 同步策略与合并语义 |
|---|---|---|
| `tasks`（逻辑账本字段） | **A. 逻辑任务账本** | **全网加密同步**：标量字段按字段级 LWW（HLC 决胜）；强耦合状态字段打包为原子复合块 `lifecycle_bundle` 整体 LWW；标签、评论、子任务、来源通知按只增集合 + 墓碑删除合并 |
| `deleted_task_tombstones` & `sync_tombstones` | **A. 逻辑任务账本** | **全网加密同步**（只增集合）：统一按 `(entity_type, sync_key)` 记录删除墓碑，既防止外部任务刷新复活，也防止本地快录任务、对话或自动化被离线主机复活 |
| `writeback_ledger` | **A. 逻辑任务账本** | **全网加密同步**（只增集合 + 重开删除墓碑）：统一幂等键 `<syncKey>:<actionType>:<turnOrContentHash>`，防止多机重复写回云效/钉钉；任务手动重开触发 `DeleteWritebackKeysForTask` 时同步墓碑允许新一轮回写 |
| `code_review_items` | **A. 逻辑任务账本** | **全网加密同步**：以 `cr:<repoKey>:<localId>` 为确定性 `sync_key`；评审草稿、勾选条目、提交结论跨机同步；AI 评审执行前抢占 MR 级租约 |
| `automations` & `automation_runs` | **A. 逻辑任务账本** | **全网加密同步**：规则定义同步；触发执行需按 `(ruleId, scheduleSlot)` 抢占租约或绑定指定 `runOnHostId`，杜绝多机重复触发 |
| `chat_sessions` & `chat_messages` | **A. 逻辑任务账本** | **全网加密同步**：会话元信息字段级 LWW，消息列表按 `messageId` 只增合并（含墓碑删除） |
| `task_attachments`、`chat_messages` 图片与 `SourceMedia` 缓存 | **A. 逻辑任务账本** | **元信息同步 + 内容懒加载**：任务附件、对话截图与钉钉/云效已下载的易过期来源图片统一按 SHA-256 压缩加密存入 `blobs/`（单图 ≤ 2MB，单文件 ≤ 4MB，遵守 30 天分龄策略），换电脑点开不裂图 |
| `kv_settings`（共享业务配置与协同游标） | **A. 逻辑任务账本** | **按白名单键分级合并**：1）字段级/整块 LWW：`app_settings` 中的拆单角色与规则（`SplitRoles`、`SplitMemberProfiles`、`SplitGlobalRules`、`SplitProjectRules`）、提示词模板、钉钉监听/忽略规则与别名、代码评审规则、自定义智能体非敏感定义（`CustomAgents` 剥离 API Key）、`dingtalk_voice_profile_v1`、`releaseStepDurationsKVKey`；2）单调递增游标（`max` 合并）：`dtFallbackCursorKVKey`、`dtFallbackCursorAtMeKVKey`（确保 A 关机后 B 接棒钉钉 Intake 时直接从 A 的最新游标续扫，不重复回溯 24 小时历史消息）；3）条目级只增+墓碑合并：`dtProcessedMsgIDsKVKey`（滑动窗口去重）、`quality_lessons_v1`、`dingtalk_voice_samples_v1`、`dingtalk_voice_excluded_v1`、`releaseVersionArchivesKVKey`（发版历史归档）、`splitJobsPersistKey`（按 `parentSyncKey` 索引的 AI 拆单草稿） |
| `kv_settings`（第三方平台凭据） | **受控可选项** | **默认不同步**（云效 PAT、滴答 Token、钉钉 Secret、Cloud AI / Polish / CustomAgent API Key）；设置中提供需二次确认的「随端到端加密同步凭据」独立开关，开启后以独立加密子键同步 |
| `task_runs`（新增执行投影表） | **B. 跨机执行投影** | **单向发布（单写多读）**：每条 `runId` 仅由创建它的 `ownerHostId` 更新，记录执行机、阶段、工位、逻辑仓库 ID、分支、提交 SHA、变更文件清单、最新加密工作区增量包引用、当前 Checkpoint 摘要与心跳时间 |
| `task_local_runtime`（从 `tasks` 拆出）、`task_screens`、`task_steps`、`task_checkpoints`（本地运行态）、`kv_settings`（本机项）、`connect_*` | **C. 本机专属运行态** | **绝不同步**：包括本地绝对路径（`RepoPath`、`WorkspacePath`、`Repos`、`DWSPath`、`T3DBPath`）、进程与会话句柄（`ActiveRunID`、`SessionID`、`OrcaPaneKey`、`OrcaWorktreeID`）、全量终端流与原始输出步骤、本机 CLI 配置 `StationOverrides`、本机 `MCPServers`、桌面外观与挂件坐标 |

### 3.2 关键一致性约束（防撕裂、防外键断裂、防打爆日志）

1. **高频计时字段同步黑名单**：`ElapsedSec`、`LastOutputAt`、`CheckpointWaitSec` 等每秒或高频跳动的计时字段**严禁写入 `sync_ops`**，由各客户端根据 `startedAt` 与心跳时间本地实时计算展示，避免触发网盘限流与日志风暴。
2. **任务生命周期原子复合块（防状态撕裂）**：任务 11 种状态及其联动字段不能拆开各自做 LWW。将 `{status, shelvedFrom, shelvedUntil, endedFrom, endedAt, manuallyReopened, manuallyArchived, completedAt}` 打包为不可分割的 `lifecycle_bundle` 整体同步；同时，`running` 与 `needs_me` 展示态优先由**心跳有效（90 秒内）的 `task_runs` 投影动态合成**，原执行机异常断电超时后界面自动降级为“原主机离线（最后阶段：xxx）”，不会全网永久卡死在运行态。
3. **跨实体引用强制统一使用 `sync_key`（防外键断裂）**：
   - 确定性 `sync_key` 规则：
     - 云效：`yunxiao:<sourceOrgId>:<externalId>`
     - 滴答清单：`dida365:<externalId>`
     - 钉钉转滴答：`dingtalk:<canonicalAnchor>`（若因网络分区生成多条滴答 ID，复用 `IsCrossDeviceDingTalkDuplicate` 以较早 ObjectID 为规范键，其余写入 `task_aliases` 静默归并）
     - 代码评审：`cr:<repoKey>:<localId>`
     - 本地快录 / 自动化 / 对话：`local:<uuidv7>` / `auto:<uuidv7>` / `chat:<uuidv7>`
   - 所有跨实体引用字段（`ParentBatchID`、`DependsOnTaskID`、`Subtasks[].TaskID`、`SplitChildren`、`task_checkpoints.task_id`、`task_attachments.task_id`、`automation_runs.task_id`）在序列化进 OpLog 时**统一转换为目标的 `sync_key`**，落库时按本地 `sync_key <-> local_id` 映射解析还原。

### 3.3 SQLite 增量表结构

在现有 WAL 模式 SQLite 中执行幂等存量列迁移与增量建表（纯 Go `modernc.org/sqlite`；SQLite `ALTER TABLE ADD COLUMN` 不支持 `IF NOT EXISTS`，由 Go 迁移函数先查 `PRAGMA table_info(...)` 确认缺列后再执行，且回填 `sync_key` 若遇历史重复钉钉锚点先归并入 `task_aliases` 再建唯一索引，确保老库升级 100% 不报错）：

```sql
-- 0. 既有业务表补充 sync_key 列与唯一索引（Go 迁移层先查 PRAGMA table_info 再按需执行）
ALTER TABLE tasks ADD COLUMN sync_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_sync_key ON tasks(sync_key) WHERE sync_key != '';
ALTER TABLE code_review_items ADD COLUMN sync_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_code_reviews_sync_key ON code_review_items(sync_key) WHERE sync_key != '';
ALTER TABLE automations ADD COLUMN sync_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_automations_sync_key ON automations(sync_key) WHERE sync_key != '';
ALTER TABLE chat_sessions ADD COLUMN sync_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_chat_sessions_sync_key ON chat_sessions(sync_key) WHERE sync_key != '';

-- 1. 通用跨实体删除墓碑（覆盖外部任务与本地快录/对话/自动化删除防复活）
CREATE TABLE IF NOT EXISTS sync_tombstones (
    entity_type TEXT NOT NULL,
    sync_key TEXT NOT NULL,
    deleted_hlc TEXT NOT NULL,
    deleted_at TEXT NOT NULL,
    PRIMARY KEY (entity_type, sync_key)
);

-- 2. 本机同步空间元信息（绑定 spaceId，防本机换空间串库）
CREATE TABLE IF NOT EXISTS sync_space_meta (
    id TEXT PRIMARY KEY,                 -- 固定 'self'
    space_id TEXT NOT NULL,
    group_epoch INTEGER NOT NULL DEFAULT 1,
    mailbox_kind TEXT NOT NULL,          -- relay | webdav | s3
    sync_credentials INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);

-- 3. 本机专属运行态（从 tasks 拆离，不参与同步）
CREATE TABLE IF NOT EXISTS task_local_runtime (
    task_id TEXT PRIMARY KEY,
    repo_path TEXT NOT NULL DEFAULT '',
    workspace_path TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    orca_pane_key TEXT NOT NULL DEFAULT '',
    orca_worktree_id TEXT NOT NULL DEFAULT '',
    local_worktree_dirty INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL,
    FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
);

-- 4. 跨机执行投影（每条 runId 仅由 owner_host_id 写入）
CREATE TABLE IF NOT EXISTS task_runs (
    run_id TEXT PRIMARY KEY,
    sync_key TEXT NOT NULL,
    owner_host_id TEXT NOT NULL,
    owner_host_name TEXT NOT NULL,
    status TEXT NOT NULL,
    phase TEXT NOT NULL DEFAULT '',
    station_id TEXT NOT NULL DEFAULT '',
    repo_canonical_id TEXT NOT NULL DEFAULT '',
    branch_name TEXT NOT NULL DEFAULT '',
    base_commit_sha TEXT NOT NULL DEFAULT '',
    delta_blob_sha256 TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL,
    heartbeat_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_runs_sync_key ON task_runs(sync_key, updated_at DESC);

-- 5. 分布式增量操作日志（本地写同事务落盘，批量加密上传）
CREATE TABLE IF NOT EXISTS sync_ops (
    op_id TEXT PRIMARY KEY,              -- <hlc>_<hostId>_<seq>
    hlc TEXT NOT NULL,                   -- 固定宽度字典序：<16位hex毫秒>-<4位hex计数>-<hostId>
    host_id TEXT NOT NULL,
    entity_type TEXT NOT NULL,           -- task | run | writeback | tombstone | alias | code_review | automation | chat | setting
    entity_key TEXT NOT NULL,            -- 始终为确定性 sync_key
    field TEXT NOT NULL,                 -- 如 title | lifecycle_bundle | tags:item:urgent
    op_kind TEXT NOT NULL,               -- set | add | remove
    value_json TEXT NOT NULL,
    uploaded INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sync_ops_pending ON sync_ops(uploaded, hlc);
CREATE INDEX IF NOT EXISTS idx_sync_ops_entity ON sync_ops(entity_type, entity_key, field);

-- 6. 字段级因果水位（决定收到的远端 Op 是否覆盖本地）
CREATE TABLE IF NOT EXISTS sync_field_clocks (
    entity_type TEXT NOT NULL,
    entity_key TEXT NOT NULL,
    field TEXT NOT NULL,
    hlc TEXT NOT NULL,
    PRIMARY KEY (entity_type, entity_key, field)
);

-- 7. 跨机规范键别名映射（用于去重归并）
CREATE TABLE IF NOT EXISTS task_aliases (
    alias_key TEXT PRIMARY KEY,
    canonical_key TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    hlc TEXT NOT NULL
);

-- 8. 远端主机同步游标与逻辑仓库本机映射
CREATE TABLE IF NOT EXISTS sync_cursors (
    host_id TEXT PRIMARY KEY,
    host_name TEXT NOT NULL DEFAULT '',
    last_chunk TEXT NOT NULL DEFAULT '',
    last_snapshot TEXT NOT NULL DEFAULT '',
    last_seen_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS local_repo_mappings (
    repo_canonical_id TEXT PRIMARY KEY,  -- 归一化后的 git remote origin SHA-256
    repo_name TEXT NOT NULL,
    local_path TEXT NOT NULL,
    wip_branch_mode TEXT NOT NULL DEFAULT 'off', -- off | manual_on_handoff | auto_on_pause
    updated_at TEXT NOT NULL
);
```

---

## 4. 分布式同步引擎、多用户隔离与加密信箱协议

### 4.1 混合逻辑时钟（HLC）、同事务写入与防回声风暴

1. **HLC 确定性收敛**：编码为 `<physicalMs_hex16>-<logicalCounter_hex4>-<hostId>`。本地写取 `max(localWallMs, lastHLC.physicalMs)`；收到远端 Op 时仅当 `remote.hlc > sync_field_clocks.hlc` 才更新物化表并推进水位；远端物理时间超前本机超过 5 分钟时拒绝污染本地物理时间上限并记录告警。
2. **单事务原子落盘与防回声风暴（Echo Loop）**：
   - 所有存储写方法强制携带 `WriteOrigin`（`OriginLocal` vs `OriginRemoteSync`）。
   - `OriginLocal` 必须在**同一个 SQLite 写事务**内同时完成业务表更新、`sync_ops` 追加与 `sync_field_clocks` 刷新，杜绝崩溃导致“本地改了但漏记日志”。
   - `OriginRemoteSync` 仅更新物化表与 `sync_field_clocks`，**严禁再生成新的 `sync_ops`**，彻底消除多机来回转发的同步死循环。

### 4.2 四层多用户隔离与免注册入组

为在无传统账号体系的前提下支持多人共用同一个 `starhelm-relay` 盲信箱或共享存储，设计四层纵深隔离（同时在 `group.json` 与设备表中预留 `accountId` 扩展位）：

| 隔离层级 | 实现机制 | 防护目标 |
|---|---|---|
| **1. 自证空间命名隔离** | 首次建组生成 256-bit 根种子（编码为 24 词恢复口令，平时不落盘仅由用户离线备份），经 HKDF 确定性派生根签名密钥对 `SpaceEd25519Keypair` 与灾备封装密钥对 `SpaceRecoveryX25519Keypair`，再派生唯一空间 ID `spaceId = base32(SHA-256(SpacePubKey))[:20]`，物理路径严格分区至 `/spaces/<spaceId>/...` | 无需注册账号，杜绝不同用户空间撞名与抢注；日常设备不保存根私钥，同时仅凭 24 词口令即可在任意 `epoch` 下完成全量灾备恢复 |
| **2. 写入权限与角色隔离** | 个人 WebDAV/OSS 由账号本身隔离；共用 `starhelm-relay` 时，每次请求需携带 `hostPubKey` 对 `method + path + sha256(body) + ts + nonce` 的 Ed25519 签名。成员区分 `desktop_admin` 与 `mobile_client`：非成员直接 `403`；写 `hosts/<targetHostId>/...` 强制 `signerHostId == targetHostId`；仅 `desktop_admin` 可改写 `group.json` 与 `leases/`；按 `spaceId` 独立限额（如默认 500MB）与限流 | 防止其他用户或同组异常节点越权删除、覆写他人目录；防止手机丢失导致桌面端被恶意踢出 |
| **3. 密码学零知识隔离** | 每个 `epoch` 使用独立随机生成的 256-bit 数据主密钥 `EpochMasterKey`（同时用剩余成员公钥与 `SpaceRecoveryX25519PubKey` 各自加密封装存入 `group.json`），经 HKDF-SHA256 绑定 `spaceId \|\| epoch` 派生专用子密钥（`ops_key`、`blob_key`、`lease_key`、`meta_key`、`cred_key`）；AES-256-GCM 关联认证数据强制绑定 `AAD = spaceId \|\| epoch \|\| hostId \|\| objectKey`。局域网直连同样仅对同 `spaceId` 白名单公钥生效 | 支持设备吊销后彻底轮换数据密钥而不破坏 24 词口令灾备；存储端与中继管理员无法解密任何数据；跨空间错拷密文在验签/解密阶段直接丢弃；同公司 Wi-Fi 下的不同用户电脑互不可见 |
| **4. 本机防串库隔离** | 本地 SQLite 的 `sync_space_meta` 持久化绑定 `spaceId`。当切换或加入另一个不同 `spaceId` 的同步组时，禁止直接合并，强制切换至独立数据目录（`Data/spaces/<spaceId>/starhelm.sqlite`）并保留旧空间本地副本 | 防止同一台电脑换人使用或切换工作/个人空间时发生数据混写 |

**免注册入组、灾难恢复与 `group.json` 防篡改**：
- **新电脑入组**：在已有桌面端点击「添加新电脑」生成一次性配对二维码，内含 `spaceId`、当前 `EpochMasterKey`、`SpaceRecoveryX25519PubKey`、信箱配置与临时配对证明；新电脑扫码后将自身 `hostPubKey` 与配对证明交回原桌面端，由原桌面端（已认证 `desktop_admin`）签发新 `epoch` 的 `group.json` 完成入组授权，全程严格满足 Relay 边缘鉴权约束。
- **24 词口令全损灾备（兼容多次密钥轮换）**：当所有旧电脑均不可用时，在新电脑输入信箱地址与 24 词恢复口令，客户端从根种子确定性重新派生 `SpaceEd25519Keypair`、`SpaceRecoveryX25519Keypair` 与 `spaceId`，读取最新 `group.json` 并用 `SpaceRecoveryX25519PrivKey` 解封装当前 `epoch` 的 `EpochMasterKey`，再用根签名私钥签发新 `epoch` 的 `group.json` 注册本机为 `desktop_admin`，即可拉取并解密全部历史快照。
- **`group.json` 签名链防降级**：`group.json` 携带单调递增 `epoch`、各成员与灾备公钥对应的 `wrappedEpochKeys` 及现有 `desktop_admin`（或根签名私钥）的 Ed25519 签名，写入必须通过 `PutIfMatch(ETag)`；客户端仅接受 `epoch` 递增且验签通过的变更，防止并发覆写与回滚攻击。

### 4.3 按空间与主机隔离的只追加加密目录

每台电脑只向自己专属目录写入不可变增量包，彻底消灭多机改写同一文件导致的网盘冲突；所有租约文件名统一经 `HMAC-SHA256(meta_key, logicalLeaseName)[:24]` 生成无语义标识，防止存储端通过已知任务号做字典枚举：

```text
/spaces/<spaceId>/
  group.json                           # 签名保护的成员公钥列表（含 desktop_admin / mobile_client 角色）、epoch、accountId 预留位
  hosts/<hostId>/
    profile.enc                        # 加密主机名、在线心跳、Connect 路由提示、已映射逻辑仓库列表
    ops/00000001_00000050.enc          # 不可变加密增量包（JSONL -> gzip -> AES-256-GCM）
    snapshots/snap_<hlc>.enc           # 周期性状态压缩快照（新电脑冷启动秒级同步）
  leases/
    <hmac24>.lease.enc                 # 加密租约（统一覆盖任务派发/代码评审/自动化时间槽/来源 Intake，零明文元信息；Relay 侧按 X-Lease-TTL-Sec 回收超期僵尸文件）
  blobs/<sha256>.enc                   # 加密工作区增量包与共享截图/小附件（内容寻址去重，单块 ≤ 4MB）
```

### 4.4 `SyncMailbox` 抽象与首期后端选型

底层存储统一抽象为 6 个方法，与同步引擎彻底解耦：

```go
type SyncMailbox interface {
    List(ctx context.Context, prefix string) ([]MailboxObject, error)
    Get(ctx context.Context, key string) (data []byte, etag string, err error)
    Put(ctx context.Context, key string, data []byte) (etag string, err error)
    // expectedETag == "" 表示仅当对象不存在时创建（If-None-Match: *）
    PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (newETag string, err error)
    Delete(ctx context.Context, key string, expectedETag string) error
    SupportsCAS() bool
}
```

| 信箱后端 | 支持阶段 | 同步延迟 | 原生 CAS 原子锁 | 特点说明 |
|---|---|---|---|---|
| **扩展 `starhelm-relay` 盲信箱** | **P1 首发** | **< 200ms**（WS 推送唤醒） | 原生支持（服务端文件/SQLite CAS） | 可选插件开关（配置 `RELAY_SYNC_DATA_DIR` 启用持久化目录与空间配额；未配置时仍保持 100% 纯内存无状态，不破坏原有轻中继部署） |
| **WebDAV（坚果云 / 自建 NAS / Alist）** | **P1 首发** | 3 ~ 10 秒 | 多数支持，不支持时自动启用降级两段确认 | 个人零自建服务器首选，配合自适应轮询与 `429` 退避防限流 |
| **对象存储（S3 / OSS / R2 / MinIO）** | **后续扩展** | 1 ~ 3 秒 | 原生强支持（`If-None-Match` / `If-Match`） | 实现同一 `SyncMailbox` 接口即可平滑接入 |

### 4.5 Relay 轻量运维管理台与空间准入控制

面向公网自建 `starhelm-relay` 盲信箱场景，直接内嵌一套零外部依赖的轻量运维管理台（Go `embed` 单页静态 HTML + `/admin/api/*` 接口），严守 **“只管资源与准入、绝不触碰明文业务数据”** 边界：

- **默认关闭与安全隔离**：仅在配置 `RELAY_ADMIN_TOKEN` 时启用；建议通过 `RELAY_ADMIN_ADDR=127.0.0.1:8081` 仅监听本机回环（配合 SSH 隧道或反代二次鉴权访问），不引入额外数据库或独立前端进程。
- **零知识可视化视图**：管理台仅展示脱敏运维元数据，不具备也不可能解密任何任务、代码、评论或截图：
  - **全局概览**：总空间数（用户数）、当前实时在线设备数（桌面端 / 移动端）、总磁盘占用、近 24 小时请求量与限流/错误计数。
  - **用户空间列表**：按 `spaceId` 展示管理员本地备注名（仅存服务端运维元数据文件，不影响同步协议）、成员设备数与在线态、磁盘已用/配额进度条、对象统计（Op 分片 / 快照 / Blob / 活跃租约）、最后活跃时间与近 24 小时请求数。
- **四项克制运维操作**：
  1. **空间备注**：为随机生成的 `spaceId` 添加可读备注（如“主力机空间”“同事 A”），便于日常识别。
  2. **空间准入控制（防公网白嫖）**：支持切换三种注册模式——`invite_only`（推荐默认，仅凭一次性邀请码 `inviteToken` 才允许新 `spaceId` 首次建空间，建空间接口按 IP 限流 5 次/分）、`open`（开放自助建空间）、`closed`（暂停新空间注册）；后台可一键签发/作废带有效期与默认配额的一次性邀请码。**既有空间新增设备（扫码入组）与 24 词口令灾备恢复豁免邀请码**，避免管理员不在场时阻塞灾备。
  3. **单空间配额调整与防死锁豁免**：覆盖默认 500MB 配额（如管理员自用空间调至 2GB，外部空间限制为 200MB）。Relay 对 `DELETE`、小体积租约更新及快照压缩操作（预留 10% 弹性窗口）豁免配额拦截，防止空间写满后陷入“无法压缩也无法删除”的死锁；客户端收到 `507 quota_exceeded` 时先自动执行一次紧急快照压缩与孤儿清理，仍超额则暂停自动上传并在 UI 明确提示，本地继续离线可用。
  4. **应急冻结与僵尸清理**：针对异常刷流量的空间一键临时冻结写入（返回 `403 space_frozen`），客户端收到后立即停止后台重试并切为提示态（提供手动重试按钮），避免僵尸客户端持续刷服；对长期无活跃且确认废弃的空间支持一键清理回收磁盘。

---

## 5. 分布式方案的 6 大缺点与针对性解决方案

### 5.1 缺点一：离线与错峰开关机导致纯 P2P 断层

- **解法：加密哑信箱持久化 + 内网直连热同步加速**
  - 本地改动经 2 秒防抖窗口打包成不可变分片写入信箱；A 关机后 B 上线按 `sync_cursors` 拉取增量分片即可补齐。
  - 当多台电脑同时处于同一局域网或 Tailscale 在线时，经 Connect 通道直接推送内存热 Op（百毫秒级同步），并异步落入信箱持久化；外网临时中断时内网双机仍可互通。

### 5.2 缺点二：无主模型无法天然阻止双机并发派发（AI 撞车）

- **解法：UI 归属拦截 + 加密信箱 CAS 原子租约 + 离线双开冲突熔断**

```mermaid
sequenceDiagram
    participant B as 台式机 B（发起派发）
    participant BOX as 加密信箱（leases/）
    participant A as 台式机 A（竞争方/原执行机）

    B->>BOX: 1. 读取 leases/<hmac24>.lease.enc
    alt 存在有效租约且归属 A（未过期）
        BOX-->>B: 返回 A 的租约（解密确认 owner=A 且未过期）
        B->>B: 拦截重复派发，主按钮切为「远程查看 A」，接管收进次级确认
    else 无租约或租约已过期
        B->>BOX: 2. PutIfMatch 原子抢占（TTL 90s，Header 带 X-Lease-TTL-Sec）
        alt 写入成功（200 / 201）
            BOX-->>B: 抢锁成功，返回 newETag
            B->>B: 启动本地智能体，每 30s 续约并发布 task_runs
        else 条件写冲突（412 Precondition Failed）
            BOX-->>B: 已被 A 抢先占用
            B->>B: 立即中止启动并拉取 A 的执行投影
        end
    end
```

- **离线双开冲突熔断**：若两台电脑在断网期间各自离线派发了同一任务，联网合并 `task_runs` 发现同一 `sync_key` 存在两个活跃 Run 时，按确定性规则（**HLC 更早者保留运行，较晚者自动置为 `paused` 且锁定其 Git Push 与外部回写权限**）熔断并弹出冲突决策卡片，禁止两侧同时推送代码或回写外部系统。

### 5.3 缺点三：多机同开导致重复建卡、重复调度与重复外部写入

经对星舵全部后台循环（`RunBackgroundLoops`、`codereview.RunLoop`、`dingtalk_worker`）及所有外部平台创建/写入路径逐一审计，制定**全场景多机防重矩阵**（所有租约键均经 `HMAC-SHA256(meta_key, logicalName)[:24]` 映射至 `leases/<hmac24>.lease.enc`）：

| 场景分类 | 对应代码入口 | 多机同开防重机制 |
|---|---|---|
| **1. 云效/滴答只读轮询与评论同步** | `SyncSourceByID`、`CheckYunxiaoComments` | 幂等只读拉取不阻塞；靠确定性 `sync_key` 唯一索引 + 全局 `sync_tombstones` + 字段级 HLC 水位防重复建卡与状态回退 |
| **2. 钉钉实时流与兜底 Intake** | `dingtalk_worker`（实时流 / 兜底轮询 / 自动转滴答） | 竞争单主租约 `worker:dingtalk_intake`（TTL 60s，20s 续约，支持指定优先常开机）；未持锁机不启动主动建卡；全网同步 `dtFallbackCursorKVKey` / `dtFallbackCursorAtMeKVKey`（`max` 合并）与 `dtProcessedMsgIDsKVKey`（已处理消息集合），保障接棒机不重复回溯 24 小时旧消息；分区兜底沿用 `IsCrossDeviceDingTalkDuplicate` + `task_aliases` 归并 |
| **3. 钉钉说话风格自动学习** | `maybeAutoLearnDingTalkVoice` | 并入 `worker:dingtalk_voice` 单主租约（默认复用 `dingtalk_intake` 持锁机），防止双机重复消耗 AI Token 与覆写 `dingtalk_voice_profile_v1` |
| **4. 排队任务自动晋升与排空** | `PromoteQueue`、`drainIdleQueuedTasks` | `StatusQueued` 任务绑定 `targetHostId`（默认发起排队的电脑，可手动指定）；仅 `targetHostId == self` 的主机可拉起排队任务，启动前仍须抢占 `task:<syncKey>` 租约 |
| **5. 定时派发与定时唤醒** | `tickTaskSchedules`（`ScheduledDispatchAt` / `ShelvedUntil`） | 定时派发绑定 `targetHostId` 并抢占 `task:<syncKey>` 原子租约；定时唤醒属纯状态变更，由 `lifecycle_bundle` 按 HLC 幂等收敛 |
| **6. 前置完成自动触发依赖任务** | `TriggerDependentTasks` | 仅前置任务的 `ownerHostId`（`OriginLocal` 完成侧）触发，`OriginRemoteSync` 同步落盘的 `done` 严禁二次触发；`ExtraNotes` 合并幂等去重，后继派发走 `task:<syncKey>` 租约 |
| **7. 看门狗超时暂停与外部桌面巡检** | `watchdogTick`、`reconcileDesktopPass` | **严格仅扫描 `ownerHostId == self` 的本机活跃任务**，绝不误改或误杀他机正在运行的任务 |
| **8. 定时与事件驱动自动化** | `tickAutomations`、`RunAutomationNow` | 定时规则按 `auto:<ruleSyncKey>:<scheduleSlot>` 抢锁（或绑定 `runOnHostId`）；事件驱动自动化仅在 `OriginLocal` 且持有来源/执行租约主机触发，回调写入 `writeback_ledger`（`auto_event:<ruleSyncKey>:<eventKey>`） |
| **9. 到期提醒推送** | `tickDueReminders` | 本地桌面弹窗按本机在线态展示；发往手机推送或外部 Webhook 仅允许持 `worker:reminders` 单主租约主机触发，并按 `due_remind:<syncKey>:<dueWindow>` 记入 `writeback_ledger` |
| **10. 自动归档过期历史** | `AutoArchiveStaleHistory` | 确定性阈值规则 + `lifecycle_bundle` 原子块收敛，多机执行结果完全一致不生重 |
| **11. 云效 MR 自动 AI 评审** | `codereview.RunLoop`、`TriggerManualReview` | 按提交版本粒度抢占租约 `cr:<repoKey>:<localId>:<patchSetId>`；评审卡片按确定性 `sync_key = cr:<repoKey>:<localId>` 去重，新推送提交可正常触发新一轮评审 |
| **12. 提交代码评审意见到云效** | `codereview.SubmitToYunxiao`（`CreateComment` / `SubmitReview`） | 提交前抢占短期提交锁 `cr_submit:<repoKey>:<localId>:<patchSetId>` + 写入全局 `writeback_ledger`（键 `cr_submit:<repoKey>:<localId>:<patchSetId>:<opinionHash>`）+ 提交前远端评论二次查重 |
| **13. 云效需求 AI 拆单草稿与建子任务** | `split_queue`、`ApplyTaskSplitWithMerged`、`RetrySplitChildYunxiao` | 启动 AI 拆单草稿生成前抢占 `split_job:<parentSyncKey>` 租约并同步 `splitJobsPersistKey` 草稿；应用拆单建云效子单时将现有纯本机内存锁升级为跨机租约 `split:<parentSyncKey>`（TTL 120s）+ 全局 `writeback_ledger`（键 `split_child:<parentSyncKey>:<role>:<titleHash>`）+ 建单前拉取云效父单现有子单按标题查重复用 |
| **14. 创建云效 MR 与发版流水线/收编** | `AdoptReleaseCollab`、`CreateReleaseDeployTask`、`create_change_request`、`create_pipeline_run` | 建 MR 前先查远端同 `sourceBranch -> targetBranch` 开启中 MR 存在即复用，并记 `writeback_ledger`；收编与部署任务采用确定性 `sync_key`（`release_collab:...` / `release_deploy:...`）；触发部署流水线抢占 `release_run:<manifestId>:<pipelineId>:<commitSha>` + 记 `writeback_ledger` |
| **15. 外部建单、评论与状态回写** | `CreateRemoteTask`、`AddComment`、`CloseTask` | 统一写入全网同步的 `writeback_ledger`（键 `<syncKey>:<actionType>:<turnOrContentHash>`），并在外部建单/发评论前保留远端读查重兜底 |
| **16. 多任务批量合单** | `SaveBatchMerge`、`AppendSubtasksTx` | 合单前校验所有被合并子任务无活跃执行租约；Batch 任务的 `sync_key` 由排序后的子任务 `sync_key` 列表哈希派生，若并发出现重叠合单则按较早 HLC 的 Batch 胜出、较晚重复 Batch 自动拆解回退 |

### 5.4 缺点四：本地路径不同、未提交代码无法安全接力

- **解法：逻辑仓库映射 + 默认加密工作区增量包接力 + 按仓库可选 Git WIP 分支**

```mermaid
flowchart LR
    START["用户在电脑 B 点击「接管到本机」"] --> MAP{"本机是否已映射 repoCanonicalId？"}
    MAP -- "否" --> PICK["自动匹配本地 Git Remote 或弹窗选择本地目录"]
    PICK --> ONLINE
    MAP -- "是" --> ONLINE{"原执行机 A 当前是否在线？"}

    ONLINE -- "在线（经 Connect 直连）" --> A_PAUSE["通知 A 优雅暂停当前轮次，基于远端公共锚点生成加密工作区增量包并写入 HandoffContext 后释放租约"]
    A_PAUSE --> B_PULL["B 抢占租约、git fetch 后基于公共锚点新建独立 Worktree、应用增量包并注入 HandoffContext 续跑"]

    ONLINE -- "离线" --> HAS_SNAP{"账本是否存在最新加密增量包或远程提交？"}
    HAS_SNAP -- "存在" --> B_PULL
    HAS_SNAP -- "A 有未同步本地改动" --> WARN["明确提示 A 存在未同步本地改动，可选等 A 上线或基于远程最新提交新开接力"]
```

- **默认采用加密工作区增量包（零 CI 污染，完整保留新建文件与本地未推提交）**：本地智能体每轮结束进入 `review / needs_me / paused` 或执行在线交接时，自动以远端公共基线 `baseCommitSha = git merge-base HEAD @{upstream}`（无上游跟踪分支时回退 `HEAD`）为锚点打包两类改动：
  1. 相对于 `baseCommitSha` 的已跟踪文件完整 `git diff`（即便原机本地存在尚未 push 的临时 commit，也能被完整囊括，确保目标机 `git fetch` 后一定找得到基线提交）；
  2. 符合 `.gitignore` 的**新建未跟踪文本文件**（自动过滤 `.env*`、密钥证书、二进制产物及单文件 > 5MB 的大文件，避免 AI 新建的源码文件在接力时丢失）。
  两者打包压缩加密后存入 `blobs/<sha256>.enc`（内部相对路径统一归一化为 POSIX `/` 分隔符并兼容 CRLF/LF，支持 Windows 与 macOS/Linux 跨系统接力），连同结构化 `HandoffContext`（已完成项、未完成项、关键文件、待决问题）写入 `task_runs`。目标电脑 B 接管时默认自动执行 `git fetch` 并新建独立 Git Worktree 还原，绝不覆盖或弄脏 B 电脑主工作区已有的未提交改动。全程不碰公司 Git 远端，不触发流水线构建与群消息刷屏，且受端到端加密保护。
- **可选 Git WIP 分支**：仅当用户针对特定仓库显式开启 `wip_branch_mode`（`manual_on_handoff` 或 `auto_on_pause`）且存在多个未推送本地 commit 时，才推送临时分支并在任务完成/归档时自动清理远端临时分支。

### 5.5 缺点五：操作日志、附件膨胀与网盘限流

- **解法：滚动快照压缩 + 孤儿清理 + 自适应轮询限流**
  1. **滚动快照与日志裁剪（Compaction）**：每台主机每累计 500 条 Op 或满 7 天自动生成加密状态快照 `snapshots/snap_<hlc>.enc`，并清理超过 30 天且已被快照覆盖的旧 Op 分片；新电脑冷启动只需拉取最新快照与少量尾部增量。
  2. **孤儿 Blob 垃圾回收**：每 7 天由持有清理租约的主机执行标记-清除，仅物理删除超过 30 天且不再被任何成员最新快照与活跃 `task_runs` 引用的旧工作区增量包和附件块。
  3. **自适应轮询与限流退避**：针对 WebDAV（如坚果云）限流特点，客户端内置 `429` 指数退避、2 ~ 5 秒写防抖合并及分层轮询频率（前台活跃 5s / 后台空闲 30s / 锁屏 120s / Connect 热同步在线时自动拉长信箱轮询）。

### 5.6 缺点六：跨机实时交互延迟高 & 移动端多机重复推送

- **解法：Connect 分级角色扩展 + 推送归属单一化**
  1. **Connect 桌面互信（`PairedPeer`）**：将 `internal/domain/connect.go` 中的 `PairedMobileDevice` 泛化为 `PairedPeer`，区分 `role: "mobile"` 与 `role: "desktop_peer"`，拆分并发配额与 RPC 白名单：同 `spaceId` 下已签名的台式机自动互信免二次扫码，为 `desktop_peer` 额外放行 `peer.handoffPrepare`、`peer.pushHotOps`、`peer.fetchWorkspaceDelta`，依然禁止高危桌面配置覆写与退出类 RPC。
  2. **移动端单源推送约束**：多台同步主机同时在线时，**仅任务当前 `ownerHostId` 允许发送执行类推送（Checkpoint / 待验收 / 失败），仅持有 `source_intake` 租约的主机允许发送新任务到达推送**，杜绝手机收到重复通知。手机连接任意一台在线电脑均可看到全网一致的任务列表，查看正在另一台在线电脑上运行的任务时自动按 `hostId` 切换直连。

---

## 6. 移动端多机协同方案

启用分布式同步后，移动端（`mobile/`）从“按单台电脑手动切换”升级为 **“按空间统一视图 + 后台智能路由 + 离线兜底”**，无需在手机端引入重型全量同步引擎即可获得无缝的多机统一体验，同时完全兼容未开启同步的单机旧模式。

### 6.1 一次扫码发现同空间全部电脑

- **空间级自动互信**：手机扫描同步组内任意一台电脑的配对二维码，完成 `PairedPeer` 注册并获取该空间的 `spaceId` 与签名后的 `group.json` 成员列表后，自动将同空间下的其余台式机纳入本地主机列表（免逐台重复扫码）。
- **单机模式向后兼容**：未开启分布式同步的独立台式机继续以原有 `PairedHostRecord` 独立条目存在，用户可在 `HostSwitcherSheet` 中在“同步空间”与“独立主机”之间自由切换。

### 6.2 统一空间视图与操作自动路由

同一同步空间下的多台电脑共享一致的任务账本，移动端默认合并为一个统一视图，顶栏展示空间在线态（如 `我的空间 · 1/2 台在线`），点击展开各台式机在线状态、链路类型与负载详情；所有操作按性质在传输层自动路由：

```mermaid
flowchart TB
    ACT["移动端发起操作"] --> KIND{"操作类型"}

    KIND -- "账本读写（列表/快录/改属性/备注/归档/MR草稿）" --> ANY["自动发往空间内任意在线主机（优先 LAN > Tailscale > Relay）"]
    ANY --> SYNC["目标主机写入本地 SQLite 并经分布式引擎同步全网"]

    KIND -- "派发任务（DispatchSheet）" --> PICK["选择目标执行电脑（默认自动推荐在线最空闲主机）"]
    PICK --> SEND_DISP["直发目标主机抢占租约并启动工位"]

    KIND -- "实时操控（看终端/审批 Checkpoint/追问/停止）" --> OWNER{"任务 ownerHostId 是否在线？"}
    OWNER -- "在线" --> ROUTE["后台自动路由直连 ownerHostId，无需用户手动切换主机"]
    OWNER -- "离线" --> FALLBACK["展示同步账本最新进展与摘要，提供一键交给在线主机接管（Handoff）"]
```

### 6.3 全部电脑离线时的两档渐进兜底与安全边界

| 阶段 | 全部电脑关机时的移动端能力 | 权限与密钥边界 |
|---|---|---|
| **P2（基础档）** | 保留本地最新缓存只读秒开；支持离线**快录任务、添加备注与标记状态**并暂存本地 `pendingOutbox` 队列（携带 `clientRequestId` 幂等键），待空间内任意一台电脑开机连通后自动补发同步 | 手机不持有 `EpochMasterKey` 与 WebDAV 凭据，仅经 Connect 隧道与电脑通信，攻击面最小 |
| **P3（完整档）** | 手机作为 `mobile_client` 角色接入同一 `spaceId`（独立 `mobileDeviceId`），全电脑关机时直接从 `starhelm-relay` 盲信箱或 WebDAV 拉取最新加密快照与尾部增量，并将快录与轻量状态变更写入专属目录 `hosts/<mobileDeviceId>/ops/`，任意电脑开机后自动合并 | 需用户在设置中显式开启「全离线直连信箱」后，才经 E2EE 通道将当前 `EpochMasterKey`（与可选 WebDAV 凭据）写入手机安全区（Keychain / Keystore）；Relay 边缘强制 `mobile_client` 禁止改写 `group.json` 与 `leases/`，手机严禁跑工位、拉取外部来源或抢占执行租约 |

### 6.4 单源推送、通知直达与桌面小组件

1. **单源推送防重复**：推送载荷扩展为 `{ spaceId, hostId, syncKey, targetType, targetId }`。仅任务当前 `ownerHostId` 允许发送执行类推送（Checkpoint / 待验收 / 失败），仅持有 `source_intake` 租约的主机允许发送新任务到达推送，彻底消除多机同时在线时的双倍通知。
2. **点按通知容错直达**：用户点击通知后优先直连 `hostId` 打开目标任务或审批抽屉；若 `hostId` 已离线，自动降级连向同空间其他在线电脑（或 P3 阶段直读信箱最新快照）展示该任务的最新状态与结果。
3. **手机桌面小组件故障切换**：`mobile/src/widget/widgetBackgroundSync.ts` 后台刷新按空间在线主机列表自动轮询切换（主机 A 关机自动改查主机 B，全关机回退信箱快照或本地缓存），避免切换主力电脑后小组件长期显示离线或空白。

---

## 7. 边界容错与早期版本存量平滑升级

### 7.1 边界异常容错

| 场景 | 处理策略 |
|---|---|
| **WebDAV 服务端不支持 CAS（`If-Match` / `If-None-Match`）** | 当 `SupportsCAS() == false` 时，抢锁降级为“写入带唯一 `claimId` 的加密租约文件 → 等待 1.5 秒静默窗口 → 回读校验 `claimId` 与最小 HLC”两段确认机制，并由离线冲突熔断作为兜底 |
| **执行机异常断电 / 蓝屏** | 任务租约 TTL 90 秒、来源拉取租约 TTL 60 秒；超时后租约自动过期，他机可立即接管或接棒，无永久死锁 |
| **设备丢失或退役吊销** | 任意 `desktop_admin` 成员（或 24 词根私钥）生成全新随机 `EpochMasterKey`，为剩余合法成员与 `SpaceRecoveryX25519PubKey` 封装密钥并签发新 `epoch` 的 `group.json` 移除目标公钥，用新密钥重加密最新快照并**物理删除信箱中旧密钥加密的历史分片与旧快照**，同时通知 Connect 边缘立即断开其连接 |
| **系统时钟严重偏移（> 5 分钟）** | HLC 限制物理时钟最大前跳阈值并提示用户校准；Connect 与 Relay 沿用既有的 `401 / clock_skew` 自动偏移校正 |
| **多台电脑客户端版本不一致（前向兼容）** | 增量包与快照携带 `protocolVersion`：次版本升级新增的未知 `entity_type` 或 `field` 由旧版客户端宽容忽略并保留原始记录、正常推进游标，不阻断同步；仅主版本不兼容时暂停同步并提示升级 |
| **切换/迁移同步信箱（如 WebDAV ↔ Relay）** | 任意 `desktop_admin` 在新信箱复用原 `spaceId` 写入当前 `group.json` 与最新合并快照，并在旧信箱（若可达）写入签名的 `mailbox_migrated` 指针；其余电脑与手机上线发现指针后引导一键确认切换，无需重建空间或重新扫码 |
| **便携版/整目录拷贝到另一台电脑（`hostId` 克隆冲突）** | `sync_space_meta` 记录本机系统标识单向哈希（Windows `MachineGuid` / macOS `IOPlatformUUID` / Linux `machine-id`）；启动检测到目录被克隆至新机器时，暂停同步并引导为新机派生独立 `hostId` 走入组流程，杜绝两台电脑共用同一 `hostId` 互相覆盖分片 |
| **软件退出与系统休眠唤醒** | 退出前触发最多 2 秒的 `FlushPendingOps` 尽快刷出防抖队列，未及上传的 Op 保留在本地 `sync_ops(uploaded=0)` 下次开机自动续传；休眠唤醒（沿用现有 >90s 时钟跳变检测）立即触发一次增量拉取、推送与租约校验 |

### 7.2 早期版本存量数据迁移与双存量机首次合体

针对已在多台台式机长期使用早期版本、各自积累大量本地存量数据的平滑升级路径，遵循 **“先备份、零破坏、按真实历史时间试算合体、旧附件分龄按需上传”** 原则：

```mermaid
flowchart TB
    UP["1. 升级新版首次启动"] --> BAK1["SQLite 自动热备份（backups/starhelm-pre-sync-*.sqlite，保留最近 3 份）"]
    BAK1 --> MIG["静默补全 sync_key、拆出 task_local_runtime（旧列暂保留兼容，同步默认关闭）"]
    MIG --> PC_A["2. 主力机 A 点「创建同步空间」：按历史 updated_at 生成基线快照并上传"]
    PC_A --> PC_B["3. 另一存量机 B 点「加入已有空间」"]
    PC_B --> CHECK{"B 本地是否存在存量数据？"}
    CHECK -- "空库" --> DIRECT["直接拉取空间快照完成初始化"]
    CHECK -- "有存量数据" --> BAK2["自动为 B 生成 pre-join 备份并在内存执行 Dry-Run 试算合并"]
    BAK2 --> CHOICE{"弹出「首次合并预览」由用户确认"}
    CHOICE -- "智能合并（推荐）" --> MERGE["外部任务按 sync_key 去重并按历史 updated_at 决胜；各自本地任务全量并集保留；自动归并重复钉钉任务"]
    CHOICE -- "以空间为准覆盖本机" --> RESET["清空 B 业务表并加载空间快照（旧库保留在 backups/ 可随时回滚）"]
```

1. **单机零风险热备份与无感迁移**：
   - 新版首次执行 DDL 变更前，通过 SQLite `VACUUM INTO` 自动生成一致性备份（`backups/starhelm-pre-sync-<ver>-<date>.sqlite`），任何异常可一键还原；
   - 迁移脚本自动回填 `tasks`、`code_review_items`、`automations`、`chat_sessions` 的 `sync_key`（本地快录任务沿用原 ID 生成 `local:<existingId>`），并把旧字段中的本机路径与会话句柄拷贝至 `task_local_runtime`；同步开关默认关闭，未开启前行为与旧版 100% 一致。
2. **首次导出快照的 4 项存量处理规则**：
   - **真实历史基准 HLC**：存量记录导出为初始基线快照时，基准 HLC 必须继承各记录真实的历史 `updated_at`（严禁使用点击开启同步的当前时间），确保后加入的存量电脑不会用旧状态覆盖先加入电脑的新状态。
   - **旧外键自动转译**：导出前自动将 `ParentBatchID`、`DependsOnTaskID`、`Subtasks[].TaskID`、`SplitChildren`、`automation_runs.task_id` 中的历史本地 `task.id` 统一转译为规范 `sync_key`。
   - **历史附件分龄懒上传**：首次建空间仅上传**最近 30 天内、未归档任务**的共享附件；更早的历史附件只同步元数据（标记「存于原电脑本地」），避免几百 MB 陈年附件拖慢首同步或撑爆 500MB 配额；后续在另一台电脑点开查看且原机在线时经 Connect 按需拉取。
   - **历史回写与运行态处理**：存量 `writeback_ledger` 全量纳入初始快照防止合体后重复评论；历史遗留的卡死 `running / needs_me` 记录按无活跃进程降级为 `paused` / `review`，不抢占全局执行租约。
3. **双存量机合体的 Dry-Run 预览与老版手机过渡**：
   - 存量机 B 加入已有空间时，先自动备份再于内存执行试算合并，弹窗展示具体数字（共同匹配去重数、两边各自保留的本地任务数、历史重复钉钉归并数、状态冲突数），让用户在「智能合并（默认推荐）」与「以空间为准重置本机」之间明确选择；B 本机的仓库路径、工位 CLI 路径与第三方凭据（Token）保持原样不动。
   - **老版本已配对手机无缝收拢**：手机升级新版 App 后连上已开启同步的任意电脑，检测到此前分别配对的多台电脑已同属一个 `spaceId` 时，自动将其收拢为统一空间视图，无需删掉重扫；未升级的旧版手机仍可继续以原有单机模式正常连接。

---

## 8. 工程布局与分期交付

### 8.1 模块布局

| 模块 | 仓库位置 | 职责 |
|---|---|---|
| **同步引擎与密码学** | `internal/sync/` | HLC、字段级 CRDT 合并、`lifecycle_bundle` 原子块、OpLog 打包与快照压缩、空间密钥与 E2EE、租约与冲突熔断 |
| **信箱传输适配层** | `internal/sync/mailbox/` | `SyncMailbox` 接口、`starhelm-relay` 盲信箱客户端、WebDAV 适配器（含 CAS 降级与 `429` 退避），预留 S3/OSS 扩展 |
| **Relay 盲信箱与轻量管理台** | `internal/relay/sync_store.go`、`internal/relay/admin.go`、`internal/relay/admin_ui/` | `/v1/sync/spaces/{spaceId}/...` 边缘公钥验签、`hostId` 写隔离、CAS 条件写、单空间配额、WS 唤醒；可选内嵌轻量运维管理台（空间备注、准入邀请码、配额调节与应急冻结） |
| **存储层改造** | `internal/store/sqlite.go`、`internal/store/sync.go` | 拆离 `task_local_runtime` 与 `task_runs`、增量表迁移、同事务 `OriginLocal / OriginRemoteSync` 写入钩子、历史 `updated_at` 基准导出 |
| **来源、评审与自动化协同** | `internal/sources/`、`internal/codereview/`、`internal/scheduler/` | 确定性 `sync_key` 与外键转换、Intake/评审/自动化单主租约、`writeback_ledger` 全局幂等、加密工作区增量包生成与应用、Handoff 编排 |
| **Connect 桌面互信与推送约束** | `internal/domain/connect.go`、`internal/connect/` | `PairedPeer` 分级配额与白名单、同空间公钥自动互信、内网热 Op 推送、移动端单源推送约束 |
| **桌面端设置与交互** | `ui/` | 「设置 → 多端同步」面板（空间初始化与邀请码填写、扫码入组/恢复口令、Relay 与 WebDAV 信箱配置及信箱平滑迁移、凭据同步二次确认开关、逻辑仓库映射与 WIP 开关）、卡片执行主机徽标与「接管到本机」抽屉 |
| **移动端空间视图与智能路由** | `mobile/src/transport/`、`mobile/src/storage/`、`mobile/src/components/`、`mobile/src/widget/` | 扫 1 台自动发现同空间主机、统一空间视图与按 `ownerHostId` 自动路由、`DispatchSheet` 执行机选择、离线 `pendingOutbox` 队列、P3 轻量信箱直连与小组件故障切换 |

### 8.2 分期交付与验收标准

| 阶段 | 交付内容 | 核心验收标准 |
|---|---|---|
| **P1：全量账本同步 + 多用户隔离 + 存量平滑迁移 + 防重地基** | 升级前自动 SQLite 热备份、`sync_key` 回填、双存量机 Dry-Run 合并预览与历史附件 30 天分龄策略；`task_local_runtime` / `task_runs` 拆层与 `sync_key` 外键统一；HLC + 同事务 OpLog + 防回声合并；覆盖全部 15 张表与 10 类共享 `kv_settings` 键（含钉钉游标与已处理消息集、发版归档、拆单草稿、质量教训；凭据默认不同步）；上线 `starhelm-relay` 盲信箱（含四层多用户隔离、单空间配额与内嵌轻量运维管理台/准入邀请码）与 WebDAV 适配器；落地第 5.3 节全量 16 类防重 | 早期版本单机库升级前自动生成可用备份且默认不开同步行为零变化；两台存量电脑首次合体先出 Dry-Run 预览并按历史 `updated_at` 正确收敛、陈年附件不撑爆信箱；错峰开关机后任务、评审、发版归档与拆单草稿完全一致；主机 A 关机后 B 接棒钉钉 Intake 直接从 A 游标续扫不重扫 24 小时旧消息；双机同开 24 小时无重复钉钉建卡、无重复评审触发/提交、无重复拆单建子单、无重复建 MR 或发版触发、无误抢他机排队任务、无重复合单、无重复评论回写；不同 `spaceId` 跨空间读写均返回 `403` 且存储端全密文；`invite_only` 模式下无邀请码无法新建空间，管理台可正常备注、调额与冻结；高频计时器不触发 OpLog 写入 |
| **P2：派发防撞车 + 桌面端 Connect 互控 + 移动端空间视图** | 任务派发 CAS 原子租约与离线双开熔断；`PairedPeer` 分级白名单与同空间自动互信；桌面端 B 直连查看与审批桌面端 A 的运行中任务；移动端单源推送、空间统一视图、按 `ownerHostId` 后台自动路由、派发选机与离线 `pendingOutbox` 快录队列、小组件故障切换 | 双机并发派发同一任务仅 1 台启动，另一台自动切为远程查看；断网双开重连后自动暂停后发方；B 可流畅查看 A 的 100ms 合并终端并审批 Checkpoint；手机扫 1 台即识别空间全部电脑、操作自动路由且通知不双推、全关机快录在电脑开机后自动补发 |
| **P3：加密工作区增量接力 + 压缩热同步 + 移动端信箱直连** | 逻辑仓库自动映射；默认加密工作区增量包（含受控新建未跟踪文本文件）跨机接力与一键「接管到本机（Handoff）」；按仓库可选 Git WIP 分支与自动清理；滚动快照压缩、孤儿 Blob 垃圾回收与局域网直连热同步；移动端全关机直连加密信箱读取最新快照与追加轻量 Op | A 跑完一轮（含新建文件）后关机，B 点接管可完整还原工作区并注入 `HandoffContext` 续跑且不触发远程 CI；全部电脑关机时手机仍可拉取最新任务总结并提交快录、电脑开机自动收敛；累计 5000 条 Op 后新电脑冷启动同步耗时 < 5 秒；吊销设备后旧密钥分片彻底清除 |
