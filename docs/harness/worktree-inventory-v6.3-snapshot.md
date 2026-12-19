> **历史快照（2026-12-19，V6.3 轮采集）**。本文记录的是当时的 worktree 资产状态，
> 不是当前状态。现时状态必须现查：`git worktree list` + `git worktree prune`。
> 归档理由：保留该轮的资产登记口径与四态分类定义作为可追溯证据。
> 当前治理规则见 [AGENTS.md](../../AGENTS.md) §5。

# Worktree 资产清单（V6.3 §10）

> 生成时间：2026-12-19 | 基准：`origin/main@8f6f90c11` | worktree 总数：81
> 采集方式：`git worktree list --porcelain` + 每树 `git status --porcelain` + `git rev-list --count origin/<branch>..HEAD` + `git log -1 --format=%ct`
> **未经授权不得清理**。本清单只做资产登记，不执行任何删除。

| 分类 | 数量 | 含义 |
|:---|---:|:---|
| ACTIVE | 44 | 近期活动且干净 |
| REVIEW_PENDING | 34 | 有未提交修改（他人 WIP，需保留） |
| LOCAL_UNPUSHED | 3 | 有未推送提交（成果待交接） |
| ORPHAN_CANDIDATE | 0 | ≥60 天无活动且干净（清理候选，需授权） |

## 明细

| 分类 | 分支 | HEAD | 未推送 | 未提交修改 | 最近活动 | 关联 PR | 路径 |
|:---|:---|---:|---:|---:|:---|:---|:---|
| LOCAL_UNPUSHED | `main` | `4bc70034` | 1 | 9 | 1d | — | `/Users/heidsoft/Downloads/research/itsm` |
| LOCAL_UNPUSHED | `fix/bpmn-task-object-auth-tenant-scope` | `60aea607` | 2 | 0 | 7d | #273(MERGED) | `/Users/heidsoft/Downloads/research/itsm-wt-bpmn-task-auth-20261211` |
| LOCAL_UNPUSHED | `docs/r109-audit-20261218` | `948930b2` | 3 | 0 | 0d | #326(OPEN) | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r109-audit` |
| REVIEW_PENDING | `fix/user-experience-bugs` | `511e07a5` | — | 2434 | 183d | — | `/Users/heidsoft/Downloads/research/itsm-fix-bugs` |
| REVIEW_PENDING | `DETACHED@a7342c20` | `a7342c20` | — | 1893 | 376d | — | `/Users/heidsoft/.cursor/worktrees/itsm/krx` |
| REVIEW_PENDING | `DETACHED@a7342c20` | `a7342c20` | — | 1893 | 376d | — | `/Users/heidsoft/.cursor/worktrees/itsm/qgd` |
| REVIEW_PENDING | `DETACHED@a7342c20` | `a7342c20` | — | 1893 | 376d | — | `/Users/heidsoft/.cursor/worktrees/itsm/ylz` |
| REVIEW_PENDING | `DETACHED@70618381` | `70618381` | — | 91 | 390d | — | `/Users/heidsoft/.cursor/worktrees/itsm/kdu` |
| REVIEW_PENDING | `DETACHED@9f4718db` | `9f4718db` | — | 77 | 20d | — | `/Users/heidsoft/.codex/worktrees/ind-003-device-sites/itsm` |
| REVIEW_PENDING | `fix/v5-r118-qa0359-ticket-workflow-race` | `8f6f90c1` | — | 17 | 2d | — | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r118-qa0359` |
| REVIEW_PENDING | `DETACHED@70618381` | `70618381` | — | 16 | 390d | — | `/Users/heidsoft/.cursor/worktrees/itsm/pcd` |
| REVIEW_PENDING | `DETACHED@70618381` | `70618381` | — | 16 | 390d | — | `/Users/heidsoft/.cursor/worktrees/itsm/rsf` |
| REVIEW_PENDING | `fix/marketplace-pending-config-state` | `2655e7e5` | — | 13 | 15d | — | `/Users/heidsoft/worktrees/itsm-pending-config` |
| REVIEW_PENDING | `codex/commercial-round-two-menu` | `de8d8cf5` | — | 12 | 28d | — | `/Users/heidsoft/.codex/worktrees/commercial-round-two-c/itsm` |
| REVIEW_PENDING | `fix/automation-rule-r15` | `f8442819` | — | 11 | 4d | — | `/Users/heidsoft/Downloads/research/itsm-wt-automation-r15` |
| REVIEW_PENDING | `fix/ticket-approval-state-machine-sod` | `ec6c5bb1` | — | 10 | 23d | — | `/Users/heidsoft/Downloads/research/itsm-ticket-approval-sod` |
| REVIEW_PENDING | `fix/escalation-matrix-tenant-context` | `e353aa6d` | — | 10 | 9d | — | `/Users/heidsoft/Downloads/research/itsm-wt-escalation-ctx-20261210` |
| REVIEW_PENDING | `DETACHED@85608661` | `85608661` | — | 9 | 6d | — | `/Users/heidsoft/Downloads/research/itsm-deploy-20261213` |
| REVIEW_PENDING | `fix/uiqa09-workflow-template-permission` | `ddcbf6ac` | — | 9 | 13d | — | `/Users/heidsoft/Downloads/research/itsm-uiqa09-template-permission` |
| REVIEW_PENDING | `codex/run-manifest-backlog-integrity` | `00c79bd7` | — | 8 | 21d | — | `/Users/heidsoft/.codex/worktrees/run-manifest-backlog-integrity/itsm` |
| REVIEW_PENDING | `codex/commercial-round-two-intake` | `de8d8cf5` | — | 6 | 28d | — | `/Users/heidsoft/.codex/worktrees/commercial-round-two-a/itsm` |
| REVIEW_PENDING | `docs/product-quality-governance-20261128` | `ec6c5bb1` | — | 6 | 23d | — | `/Users/heidsoft/Downloads/research/itsm-pqa-20261128` |
| REVIEW_PENDING | `fix/v5-r120-unique-constraint-409` | `8f6f90c1` | — | 6 | 2d | — | `/private/tmp/itsm-r120-qa0358` |
| REVIEW_PENDING | `codex/autonomous-loop` | `76c3a94f` | — | 5 | 105d | — | `/Users/heidsoft/Downloads/research/itsm-codex-loop` |
| REVIEW_PENDING | `fix/rls-gate-bootstrap-entry` | `df3c82c4` | — | 5 | 3d | — | `/Users/heidsoft/Downloads/research/itsm-wt-rls-gate` |
| REVIEW_PENDING | `fix/v5-r118-domain-consistency` | `8c815c18` | — | 5 | 0d | — | `/Users/heidsoft/Downloads/research/itsm/.worktrees/v51-domain-consistency` |
| REVIEW_PENDING | `codex/local-commercial-20261206` | `9ae181ff` | — | 4 | 13d | — | `/Users/heidsoft/.codex/worktrees/local-commercial-20261206/itsm` |
| REVIEW_PENDING | `DETACHED@85608661` | `85608661` | — | 4 | 6d | — | `/Users/heidsoft/.codex/worktrees/seven-views-openapi-20261212/itsm` |
| REVIEW_PENDING | `DETACHED@85608661` | `85608661` | — | 4 | 6d | — | `/Users/heidsoft/.local/share/opencode/worktree/753fd8/sunny-falcon` |
| REVIEW_PENDING | `DETACHED@ec6c5bb1` | `ec6c5bb1` | — | 3 | 23d | — | `/Users/heidsoft/.codex/worktrees/cloudmesh-cmdb-audit/itsm` |
| REVIEW_PENDING | `DETACHED@8f6f90c1` | `8f6f90c1` | — | 3 | 2d | — | `/Users/heidsoft/Downloads/research/itsm-wt-v63-ledger` |
| REVIEW_PENDING | `fix/v5-r119-repo-go-gate` | `7eb450f2` | — | 2 | 0d | #331(OPEN) | `/Users/heidsoft/Downloads/research/itsm-wt-r110` |
| REVIEW_PENDING | `fix/qa-prerender-queryclient-boundary` | `be1b261d` | — | 2 | 23d | — | `/Users/heidsoft/itsm-qa-fix-20261126` |
| REVIEW_PENDING | `audit/menu-route-consistency` | `f2661922` | — | 1 | 28d | — | `/Users/heidsoft/.codex/worktrees/menu-route-consistency/itsm` |
| REVIEW_PENDING | `fix/change-assignee-tenant-20261215` | `f986c8b3` | — | 1 | 3d | — | `/Users/heidsoft/Downloads/research/itsm-wt-change-assignee-20261215` |
| REVIEW_PENDING | `fix/msp-switch-tenant-delegation` | `6d81ba3c` | — | 1 | 7d | — | `/Users/heidsoft/Downloads/research/itsm-wt-msp-switch-tenant-20261211` |
| REVIEW_PENDING | `fix/wv1-version-semver` | `275e1cfe` | — | 1 | 13d | — | `/Users/heidsoft/Downloads/research/itsm-wv1-version-semver` |
| ACTIVE | `fix/audit-dec15-usability` | `5973adf9` | — | 0 | 3d | — | `/Users/heidsoft/.codex/worktrees/2971/itsm` |
| ACTIVE | `fix/audit-ui-actions-1216` | `121963de` | — | 0 | 3d | — | `/Users/heidsoft/.codex/worktrees/7bf4/itsm` |
| ACTIVE | `DETACHED@a9e4c1a1` | `a9e4c1a1` | — | 0 | 6d | — | `/Users/heidsoft/.codex/worktrees/itsm-automation-audit-20261213/itsm` |
| ACTIVE | `codex/preview-hardening-1217` | `eca52b07` | — | 0 | 1d | #325(OPEN) | `/Users/heidsoft/.codex/worktrees/itsm-flow-1216/itsm` |
| ACTIVE | `DETACHED@8d384846` | `8d384846` | — | 0 | 6d | — | `/Users/heidsoft/.codex/worktrees/journey-feedback-20261212/itsm` |
| ACTIVE | `codex/ux-integration-1212` | `d48ea823` | — | 0 | 6d | — | `/Users/heidsoft/.codex/worktrees/ux-integration-1212/itsm` |
| ACTIVE | `DETACHED@76c3602d` | `76c3602d` | — | 0 | 6d | — | `/Users/heidsoft/.local/share/opencode/worktree/753fd8/playful-star` |
| ACTIVE | `DETACHED@76c3602d` | `76c3602d` | — | 0 | 6d | — | `/Users/heidsoft/.local/share/opencode/worktree/753fd8/quick-wizard` |
| ACTIVE | `feat/ai-agent-hardening` | `eaa67870` | — | 0 | 20d | — | `/Users/heidsoft/Downloads/research/itsm-ai-hardening` |
| ACTIVE | `fix/connector-inbound-audit-http-fidelity` | `9e2594d5` | — | 0 | 26d | — | `/Users/heidsoft/Downloads/research/itsm-audit-http-fidelity` |
| ACTIVE | `fix/common-audit-logs-pagination` | `f7a72f85` | — | 0 | 26d | — | `/Users/heidsoft/Downloads/research/itsm-common-audit-pagination` |
| ACTIVE | `chore/sync-main-20261215` | `f8442819` | — | 0 | 4d | — | `/Users/heidsoft/Downloads/research/itsm-wt-agent-learning` |
| ACTIVE | `audit/tenant-isolation-20261211` | `0c946e26` | — | 0 | 8d | — | `/Users/heidsoft/Downloads/research/itsm-wt-audit-20261211` |
| ACTIVE | `fix/bpmn-task-actor-username-collision` | `0ee6822b` | — | 0 | 7d | #271(MERGED) | `/Users/heidsoft/Downloads/research/itsm-wt-bpmn-actor-username-20261211` |
| ACTIVE | `audit/bpmn-permission-engine-20261215` | `640779c9` | — | 0 | 3d | — | `/Users/heidsoft/Downloads/research/itsm-wt-bpmn-perm-audit-20261215` |
| ACTIVE | `test/bpmn-task-tenant-contract` | `ce0dd5cc` | — | 0 | 8d | — | `/Users/heidsoft/Downloads/research/itsm-wt-bpmn-task-tenant-20261211` |
| ACTIVE | `fix/email-intake-detail-ordering` | `8431a9cc` | — | 0 | 8d | — | `/Users/heidsoft/Downloads/research/itsm-wt-email-detail-order-20261211` |
| ACTIVE | `fix/email-repair-override-idempotency` | `746b2e7f` | — | 0 | 8d | — | `/Users/heidsoft/Downloads/research/itsm-wt-email-repair-idem-20261211` |
| ACTIVE | `test/escalation-matrix-pg-guard` | `af4b56e6` | — | 0 | 8d | — | `/Users/heidsoft/Downloads/research/itsm-wt-esc-pg-guard-20261210` |
| ACTIVE | `fix/learning-candidate-tenant-write` | `46512e33` | — | 0 | 6d | #274(MERGED) | `/Users/heidsoft/Downloads/research/itsm-wt-learning-tenant-write-20261211` |
| ACTIVE | `fix/ticket-lifecycle-dup-retirement` | `57a3d424` | — | 0 | 4d | — | `/Users/heidsoft/Downloads/research/itsm-wt-lifecycle-dup-20261214` |
| ACTIVE | `fix/notification-non-tx-retirement` | `5e4f4f81` | — | 0 | 5d | — | `/Users/heidsoft/Downloads/research/itsm-wt-notif-nontx-20261213` |
| ACTIVE | `fix/rca-dead-method-retirement` | `edaf31dc` | — | 0 | 6d | — | `/Users/heidsoft/Downloads/research/itsm-wt-rca-dead-code-20261212` |
| ACTIVE | `hardening/tenant-write-audit-20261209` | `382798b0` | — | 0 | 9d | — | `/Users/heidsoft/Downloads/research/itsm-wt-tenant-guard-20261209` |
| ACTIVE | `test/terminal-convergence-two-tenant-pg` | `92e8d61a` | — | 0 | 9d | — | `/Users/heidsoft/Downloads/research/itsm-wt-tenant-pg-20261210` |
| ACTIVE | `fix/ticket-terminal-state-convergence` | `e098ae73` | — | 0 | 9d | — | `/Users/heidsoft/Downloads/research/itsm-wt-terminal-converge-20261209` |
| ACTIVE | `fix/ticket-workflow-lifecycle-actor-scope` | `07821a65` | — | 0 | 8d | — | `/Users/heidsoft/Downloads/research/itsm-wt-ticket-lifecycle-scope-20261211` |
| ACTIVE | `fix/ticket-reopen-actor-scope` | `3ba77924` | — | 0 | 8d | — | `/Users/heidsoft/Downloads/research/itsm-wt-ticket-reopen-scope-20261211` |
| ACTIVE | `fix/v5.5-r124-incident-to-problem-lifecycle` | `aec1e4e8` | — | 0 | 0d | #337(OPEN) | `/Users/heidsoft/Downloads/research/itsm-wt-v55-audit` |
| ACTIVE | `fix/ticket-withdraw-workflow-converge` | `cbda0056` | — | 0 | 9d | — | `/Users/heidsoft/Downloads/research/itsm-wt-withdraw-converge-20261209` |
| ACTIVE | `fix/v4-r108-main-ci-red` | `5b23abb7` | — | 0 | 1d | #324(OPEN) | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r108` |
| ACTIVE | `fix/v4-r111-ticket-view-creator-tenant` | `91b7d21d` | — | 0 | 1d | #329(OPEN) | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r111-view-creator` |
| ACTIVE | `DETACHED@0b458ea7` | `0b458ea7` | — | 0 | 1d | — | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r112-pr320` |
| ACTIVE | `DETACHED@e53ace43` | `e53ace43` | — | 0 | 1d | — | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r112-pr322` |
| ACTIVE | `fix/v5-r117-instance-task-filter` | `c81f4e2b` | — | 0 | 0d | — | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r117-bpmn-instance-tasks` |
| ACTIVE | `fix/v5-r121-auth-infra-error` | `d07c0cec` | — | 0 | 0d | #332(OPEN) | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r121-auth-infra` |
| ACTIVE | `fix/v5.2-r122-delivery-unblock` | `2e7d5703` | — | 0 | 0d | #333(OPEN) | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r122-unblock` |
| ACTIVE | `fix/v5.2-r123-audit-20261219` | `ddaa30c1` | — | 0 | 0d | #334(OPEN) | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r123-audit` |
| ACTIVE | `docs/r125-audit-20261219` | `ac61b593` | — | 0 | 0d | #336(OPEN) | `/Users/heidsoft/Downloads/research/itsm/.worktrees/r125-audit-20261219` |
| ACTIVE | `fix/v53-enrichment-tenant-sweep` | `508986bc` | — | 0 | 0d | — | `/Users/heidsoft/Downloads/research/itsm/.worktrees/v53-enrichment-sweep` |
| ACTIVE | `chore/v5.7-changelog-fragments` | `036f33b2` | — | 0 | 0d | — | `/Users/heidsoft/Downloads/research/itsm/.worktrees/v57-changelog-fragments` |
| ACTIVE | `fix/v4-r109-comment-attachment-tenant` | `755b0a56` | — | 0 | 1d | #327(OPEN) | `/private/tmp/itsm-r109-qa0350` |
| ACTIVE | `fix/v5.2-r124-ticket-history-closed` | `f7f8b5fa` | — | 0 | 0d | #335(OPEN) | `/private/tmp/itsm-r124-ticket-history-closed` |
| ACTIVE | `fix/v5.3-r126-pir-reviewer` | `36e255cb` | — | 0 | 0d | #339(OPEN) | `/private/tmp/itsm-r126-pir-reviewer` |

## 处置建议（均需人工授权）

- **ORPHAN_CANDIDATE**：≥60 天无活动且工作树干净，清理不丢成果；仍需逐个确认「无他人引用」后由人工授权执行。
- **LOCAL_UNPUSHED**：有未推送提交 —— 按 V6.3 §5，这些提交**不构成可自由推送的成果**，需先有交接记录（原件 Agent / 接收 Agent / 已执行测试 / 允许执行的操作 / 人工授权状态）。
- **REVIEW_PENDING**：有未提交修改的树属他人 WIP，**不得清理**。

## 本轮新增/清理

- 新增：4 个（`itsm-wt-v55-audit` 业务修复、`itsm-wt-v62-adapter` 适配（已清理）、`itsm-wt-v63-ledger` 台账修复、`itsm-wt-main-clean` 归因复现（已清理））。
- 清理：2 个（`itsm-wt-v62-adapter`、`itsm-wt-main-clean`）—— 均为本轮自己创建且确认无未提交内容。
- **未清理任何他人 worktree**。
