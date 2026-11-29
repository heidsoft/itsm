# Agent Learning Plane (Phase 1)

> Status: **Phase 1 minimal closed loop.** Go = control plane; Python Worker =
> SkillOpt executor. No production skill is released without human approval.
> This document is the architecture contract; see
> [docs/research/skillopt-integration.md](../research/skillopt-integration.md)
> for upstream integration facts and
> [docs/testing/skillopt-poc-report.md](../testing/skillopt-poc-report.md)
> for what was actually run.

## 1. Goal

Make an Agent Skill a **trainable parameter** in a safe, auditable, rollback-
capable loop — without rewriting the Agent Runtime, without automatically
changing production security policy, and without releasing any production
skill without human approval.

```
CloudMesh task data
      ↓
Train/Val/Test split isolation  (train vs val vs test, no leakage)
      ↓
SkillOpt rollout                (isolated Python Worker; no tool authority)
      ↓
SkillCandidate + Diff + evidence
      ↓
independent baseline-vs-candidate evaluation   (same split, same evaluator)
      ↓
human approval                  (ai:approve + two-person rule)
      ↓
immutable SkillVersion (publish)
      ↓
audit + rollback                (re-publish old version; nothing is mutated)
```

## 2. Layering — Guidance-Harness-Skill preserved

We **extend**, not replace, the existing **Guidance → Harness → Skill**
architecture:

| Existing | Role | Learning-plane extension |
|:--|:--|:--|
| Guidance | rules/instructions injected into prompts | a `SkillVersion.content` is guidance text; it is **data**, never code |
| Harness | agent runtime + tool gateway + approval | unchanged; candidate skills cannot widen tool permissions or bypass approval |
| Skill | registered skill (`skill_definitions`, `SkillRegistry`) | immutable `SkillVersion` + human-approved publish path |

The Agent Runtime is **not** rewritten. The learning plane is a new,
optional module `handlers/learning` that reads/writes only its own tables
plus `audit_log`, and publishes through the same `SkillVersion` content shape
the registry already consumes.

## 3. Control plane vs executor

**Go (control plane, source of truth).** Tenant isolation, immutable versions,
dataset leakage validation, job idempotency, budget enforcement, lease/
cancel/recovery, candidate diff + evaluation persistence, publish gating,
audit. Handler layer is thin; all rules in `Service`.

**Python Worker (executor, untrusted).** Runs the SkillOpt algorithm in an
isolated environment/process. It can **claim** work, report **progress**, and
**propose** a candidate. It **cannot** publish, cannot widen tools, cannot
read another tenant, cannot bypass budget or approval. See
`itsm-learning/worker/learning_worker.py`.

## 4. Why Go owns safety, Python owns the algorithm

SkillOpt is a Python-ecosystem package. Reimplementing its rollout/reflect/
update in Go would create a second, divergent implementation. But safety
properties (who may publish, tenant scope, budget, audit) must not depend on
an external process behaving. So the Python side produces *data*
(candidate + evaluations); Go re-checks every safety invariant before any
state change. A poisoned or buggy Worker cannot escalate itself.

## 5. Data model — reuse first, add only what's missing

We **reuse** existing `AuditLog`, `SkillRegistry`/`skill_definitions`, ticket
data, approval permission `ai:approve`. We add **exactly five** ent tables;
nothing duplicates an existing concept.

| Table | Reused from | What's genuinely new |
|:--|:--|:--|
| `skill_versions` | `skill_definitions` (current effective skill) | **immutable** versioned snapshot + parent lineage + sha256 checksum; baseline and candidate coexist |
| `learning_datasets` | eval harness `triage.jsonl` | tenant-scoped, versioned, **train/val/test split manifest + leakage check** |
| `learning_jobs` | async command/outbox patterns | **idempotent** training job + **budget** (token/runtime/cost) + **lease/cancel/recovery** state machine |
| `skill_candidates` | — | proposed skill + **unified diff** + gate result + human-approval fields + published-version link |
| `skill_evaluations` | `ai/eval` harness | persisted **baseline-vs-candidate** per split + metrics + evaluator version + token/runtime |

No duplicate approval engine: publishing reuses `ai:approve`; the candidate
approval fields record *who* approved, not a new approval workflow. No new
distributed middleware: async work uses DB-claimed leases, not a message bus.

## 6. Immutability & rollback

- `SkillVersion` rows are **never updated**. There is no `UpdateSkillVersion`.
- Changing content creates a **new** version; `parentVersionID` records lineage.
- `checksum` = sha256(content); reads **verify** it and fail closed on mismatch
  (proven in test `TestSkillVersionChecksumTamperDetected`).
- `SkillCandidate` references `baseVersionID`; publish creates a **new**
  `SkillVersion` whose checksum equals the reviewed candidate's checksum
  (test `TestBaselineVsCandidateAndGate`). Publishing is not mutation.
- **Rollback** = publish an earlier version again, or simply re-point consumers
  at it. Nothing was destroyed. The publish event is audited.

## 7. Tenant isolation (fail-closed)

- `tenantID` is taken **only** from authenticated middleware, never from body/
  query/header.
- Every query is filtered `tenant_id = X`. Cross-tenant reads return **404**
  (not "exists but forbidden").
- A referenced `parentVersionID`, `datasetID`, `baseSkillVersionID` must belong
  to the same tenant.
- Dataset fingerprints never contain raw ticket text; raw text stays in the
  tenant's ITSM data and is re-verified by the Worker.
- Background claim scans are tenant-scoped; no cross-tenant sweep.

## 8. Budget & safe execution

Per job: `budgetMaxTokens`, `budgetMaxRuntimeSeconds`, `budgetMaxCostMicros`
with **hard caps** (requests above cap are rejected, not clamped). Worker
reports **cumulative** consumption (idempotent, take-max); Go re-judges
over-budget on every heartbeat and marks `failed`. **No fire-and-forget**;
the Worker cannot raise its own budget. Learning jobs run in an **isolated**
environment/process with no production credentials beyond a scoped,
read-only learning token.

## 9. Cancellation & recovery

- `cancelRequested` = cooperative cancel; Worker stops at a step boundary.
- `leaseOwner` + `leaseExpiresAt`; expired leases are re-claimable.
- `attempts`/`maxAttempts`; exhausted → `failed`, not infinite retry.
- `errorClass` (stable enum) + sanitized `errorMessage` (no secrets / no raw
  provider payload / no ticket text).
- Candidate + evaluations written in **one transaction**; job success and
  candidate creation cannot diverge.

## 10. Security: injection, poisoning, unauthorized tools

- Skill + ticket are **data** in clearly delimited prompt blocks; they cannot
  override system rules, add tools, or change scoring. SkillOpt's default
  `reflect` reads trajectories, not instructions.
- `scan_injection` flags suspicious patterns for **audit only**; it never
  grants capability. Structure (allowlist + server-side gold + checksum +
  approval) is the real guarantee, not the heuristic.
- **Tool calls** in rollout go through `MockToolGateway` with an allowlist
  (empty for classification); blocked calls are recorded, never executed;
  nothing is `eval`/`exec`'d; per-episode tool budget. A poisoned skill
  cannot exfiltrate or call unauthorized tools.
- Gold labels are **server-side**; model output can't influence correctness.
- A candidate can only reach `published` via a separate `ai:approve` call;
  **two-person rule** (approver ≠ creator); gate + independent test required;
  checksum re-verified. Candidate cannot self-publish.

## 11. API (tenant-scoped; camelCase; `{code,message,data}`)

Permissions reuse existing `ai:read` / `ai:write` / `ai:approve`.

```
GET    /api/v1/learning/skill-versions            ai:read
POST   /api/v1/learning/skill-versions            ai:write
GET    /api/v1/learning/skill-versions/:id        ai:read
GET    /api/v1/learning/datasets                  ai:read
POST   /api/v1/learning/datasets                  ai:write
GET    /api/v1/learning/datasets/:id              ai:read
GET    /api/v1/learning/jobs                      ai:read
POST   /api/v1/learning/jobs                      ai:write   (idempotent; X-Idempotent-Replay)
GET    /api/v1/learning/jobs/:id                  ai:read
POST   /api/v1/learning/jobs/claim                ai:write   (Worker)
POST   /api/v1/learning/jobs/:id/heartbeat        ai:write   (Worker; budget/cancel)
POST   /api/v1/learning/jobs/:id/complete         ai:write   (Worker; candidate+evals, tx)
POST   /api/v1/learning/jobs/:id/fail             ai:write   (Worker)
POST   /api/v1/learning/jobs/:id/cancel           ai:write
GET    /api/v1/learning/candidates                ai:read
GET    /api/v1/learning/candidates/:id            ai:read    (+diff +evaluations +publishBlockers)
POST   /api/v1/learning/candidates/:id/reject     ai:approve
POST   /api/v1/learning/candidates/:id/publish    ai:approve (two-person + gate + test)
```

List responses use `{ items, total, page, pageSize, totalPages }`.

## 12. SkillOpt integration (see research doc)

`CloudMeshEnvAdapter` implements SkillOpt `EnvAdapter` (4 abstract methods:
`build_train_env`, `build_eval_env`, `rollout`, `get_task_types`) and uses
SkillOpt's default `reflect`. `CloudMeshSplitDataLoader` extends
`SplitDataLoader`. `CloudMeshRollout` emits SkillOpt-compatible
`conversation.json`. Scenario: **ticket classification**.

## 13. Persistence / migration

Five ent schemas; tables created by `client.Schema.Create` under
`ITSM_AUTO_MIGRATE=true`. SQL migration `20261129_learning_plane_constraints`
(+`_down`) adds CHECK constraints + partial indexes; idempotent; down only
drops what it added; **does not drop tables** (ent owns tables). No change to
existing tables. No destructive data migration.

## 14. Docs sync obligations

Per AGENTS.md: update `CHANGELOG.md [Unreleased]`, `docs/api-reference.md`,
keep `handlers/learning` wired (router + bootstrap), regenerate ent
(`make entgen`). No production deployment in this phase.
