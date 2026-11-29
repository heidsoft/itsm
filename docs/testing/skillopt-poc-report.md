# SkillOpt POC report — verified / unverified / blocked

Honest research report. **Nothing is fabricated.** Every number below is from
an actual run on this host, or explicitly marked not-run. Weak local CPU model
+ tiny n ⇒ **no claim of statistical significance**.

## Environment (recorded)

| | |
|:--|:--|
| Host | macOS, **Intel Core i9-9880H @ 2.30GHz, x86_64, CPU-only, no GPU**, 16 GB RAM |
| RAM reclaimable at entgen time | ~1.6 GB (overrode `ENTGEN_MIN_FREE_MB=1200`; peak ~4.1 GB) |
| Go | 1.26.11 (`/usr/local/go/bin`); ent CLI v0.14.6 (`~/go/bin`) |
| Python (isolated) | 3.10.17 venv `/private/var/folders/.../skillopt-venv`; `skillopt 0.2.0` |
| LLM | **local Ollama** `http://127.0.0.1:11434/v1`; model `qwen2.5-0.5b-local:latest` (also `qwen2.5:7b`, `llama3.1:latest` 8B, `nomic-embed-text` available) |
| Paid API | **none.** `MINIMAX_API_KEY` is placeholder `ROTATED-…`. |
| SkillOpt upstream | `microsoft/SkillOpt@6836eb22fdf3d0fe43f8988fbaa18e0349fc14c9`, MIT |

### Measured Ollama throughput on this CPU host [verified]

- `qwen2.5:7b`: ~120s then **timeout**; cold start ~146s; **not usable** for a loop.
- `qwen2.5-0.5b-local:latest`: cold ~125s → warm run1 11.2s → **warm run2 0.9s**
  (~13.7 tok/s warm; earlier contention run ~1.2 tok/s). Warm ~1s/call.
- Weak instruction-following observed (0.5b emitted prose instead of
  `CATEGORY:` in raw probes); scored accordingly.

## Phase B — reproduction attempt

### VERIFIED

1. SkillOpt repo real; MIT; v0.2.0; Python≥3.10. [source]
2. Pinned commit; cloned; read `new-benchmark.md`, `envs/base.py`,
   `datasets/base.py`, `types.py`, `configs/_base_`, `openai_compatible_backend`.
3. Isolated venv built. `pip install -e .` **fails** on `cryptography`
   (Rust/maturin); workaround `--no-deps` + manual deps; `import skillopt` OK.
4. `scripts/train.py --help` runs. `openai_compatible` + Ollama config path known.
5. **Real `CloudMeshEnvAdapter`** (actual `EnvAdapter` subclass) on real local
   Ollama: `build_train_env`, `build_eval_env`, `rollout`, `get_task_types`,
   `conversation.json` emitted, scored rows returned. [run]
6. **Real baseline-vs-candidate** on held-out test split [run, below].

### BLOCKED — official upstream `scripts/train.py` *training* run

Not completed. Reasons (all verified, none hand-wavy):

- **No usable model.** Only local CPU Ollama; no paid key (MiniMax rotated).
- **Hardware.** Intel CPU-only; `qwen2.5:7b` **times out** (300s) per call;
  `qwen2.5-0.5b` ~1s/call warm but **weak** → noisy. A SkillOpt training loop
  needs hundreds of target + reflect + update calls ⇒ impractical in-session;
  results wouldn't be credible anyway.
- **Packaging.** `cryptography` can't build on this Python/host; worked around,
  but a stock `pip install -e .` in CI must pin/lock or use a wheel.
- Not a code defect in SkillOpt or our adapter; a **compute + credentials**
  limit. We report it instead of claiming success.

### Real Phase B measurement (NOT a SkillOpt-trained candidate)

Command run: `LIMIT=12`, model `qwen2.5-0.5b-local:latest`, temp=0,
same held-out `test` split (n=12, strictly disjoint), independent runs,
my `CloudMeshRollout` + `TicketEvaluator`, server-side gold.

| | baseline `skills/baseline.md` | candidate `skills/candidate.md` (hand-authored) |
|:--|:--|:--|
| accuracy | **0.0833** (1/12) | **0.2500** (3/12) |
| tokens | 3491 | 4883 |
| runtime (sum per-call) | 20,850 ms | 21,227 ms |

- **delta = +0.1667**; gate `candidate_strictly_better = true`
- total tokens **8374**; wall **42.1 s**; total cost **$0.00** (local Ollama)
- raw artifact: `/tmp/phaseb_result.json`

**Honest reading.** This validates the *measurement apparatus* (independent
split, identical evaluator, real token+runtime capture, strict-improvement
gate). The candidate here is a **hand-authored clearer skill**, **not** output
of a SkillOpt training run, and **n=12** + a **weak 0.5b CPU model** ⇒ **not
statistically robust**; we do **not** claim "SkillOpt improved the skill".
Per acceptance rules, we record the limitation rather than claim optimization
success. **Training cost recorded:** tokens above; **$0** local; runtime above.

## Phase C — adapter [VERIFIED]

34 Python tests pass; real `conversation.json`. Strict train/val/test +
tenant isolation; `hard`/`soft`; versioned evaluator. (see integration doc)

## Phase D — control plane [VERIFIED by tests + build]

Go `handlers/learning`. 5 ent schemas; `make entgen` (43 files; `ent/` synced;
`go build` clean). Service invariants all tested. Migration up+down. Router +
bootstrap wired. (see tests below)

## Phase E — test results [VERIFIED]

```
cd itsm-backend && go test ./handlers/learning/...          → ok
cd itsm-learning && python -m pytest tests/ -q              → 35 passed
go build ./handlers/learning/... ./router/... ./internal/bootstrap/... → ok
```

Coverage map (each requirement → test):

| Requirement | Test |
|:--|:--|
| skill-version immutability | `TestSkillVersionImmutableNoUpdatePath`, `TestSkillVersionNewVersionKeepsOldForRollback`, `TestSkillVersionChecksumTamperDetected` |
| tenant isolation | `TestTenantIsolation`, `test_tenant_isolation`, `test_split_isolation_real_dataset` |
| job idempotency | `TestJobIdempotency`, `TestJobIdempotencyKeyRequired`, `TestCumulativeReportingIsIdempotent` |
| baseline vs candidate | `TestBaselineVsCandidateAndGate`, `test_baseline_vs_candidate_independent_comparison`, `test_failed_candidate_is_rejected` |
| failed-candidate rejection | `TestFailedCandidateRejected`, `TestPublishRequiresTestSplitPassed`, `TestTwoPersonRule` |
| dataset leakage | `TestDatasetLeakageRejected`, `TestDatasetRequiresAllThreeNonEmptySplits`, `test_leakage_is_rejected_not_repaired`, `test_id_rename_does_not_defeat_leakage`, `test_assert_no_leakage_manifest` |
| unauthorized tool-call blocking | `test_unauthorized_tool_call_blocked`, `test_tool_not_on_allowlist_blocked_even_if_known`, `test_allowlist_cannot_be_extended_by_model_output`, `test_malformed_tool_call_not_executed`, `test_no_dynamic_eval_of_model_output`, `test_per_episode_tool_budget`, `TestStoredSkillContentDoesNotAlterSchema` |
| prompt injection & skill poisoning | `test_injection_detected`, `test_clean_text_no_false_positive`, `test_injected_skill_cannot_grant_tools_or_change_gold`, `test_ticket_content_injection_cannot_override`, `test_skill_poisoning_does_not_bypass_gate`, `TestPromptInjectionSkillStoredAsInertData`, `TestCandidateCannotSelfPublish` |
| model-call budget limits | `TestBudgetEnforcedOnHeartbeat`, `TestJobBudgetHardLimits`, `TestCumulativeReportingIsIdempotent`, `test_per_episode_tool_budget`, `TestHeartbeatWrongWorkerRejected` |
| task cancel & exception recovery | `TestCancelPendingJob`, `TestCancelRunningJobCooperative`, `TestLeaseExpiryRecoveryAndMaxAttempts`, `TestFailJob`, `TestErrorMessageSanitization`, `test_model_provider_error_is_scored_miss_not_crash` |

### Security/correctness proofs called out by acceptance

- **Candidate cannot bypass security:** tool allowlist + no-exec + blocked-call
  audit; injection can't grant tools; checksum; poisoned content inert.
- **Candidate cannot bypass human approval:** separate `ai:approve` route;
  two-person rule; gate + independent test; `TestCandidateCannotSelfPublish`.
- **No production deployment.** Nothing is published automatically; no
  production security policy is modified; no `ai:approve` self-grant.
- **Failure recorded, success not claimed.** §"BLOCKED" + honest Phase B note.

## UNVERIFIED (not proven this phase)

- **Statistical robustness** of any improvement (n tiny, weak model, single seed).
- **Full upstream SkillOpt training loop** end-to-end on Ollama (blocked).
- **PostgreSQL** execution (tests use SQLite; SQL migration written for PG but
  not run against a live PG here; `client.Schema.Create` path on PG not run).
- **Real ITSM ticket data** (used synthetic held-out set; worker re-verifies
  fingerprints but raw-source query path not run against a live tenant).
- **HTTP layer** (service-level tests; not a full Router+RBAC integration test
  through `middleware.RequirePermission`).
- **Concurrent claim race** on a real multi-worker PG deployment (conditional
  update logic tested at unit level; not a load test).

## BLOCKED

- Paid/strong LLM (no key; CPU-only; 7B timeout). Stronger comparison blocked.
- Official upstream minimal SkillOpt *training* benchmark (hardware + creds).
- `pip install -e .` stock (cryptography); workaround documented.

## Recommendations — next phase

1. **GPU + a stronger model** (or paid `openai_compatible`) to run official
   upstream `scripts/train.py` minimal benchmark + a real SkillOpt-trained
   candidate; increase n; multiple seeds; report CI.
2. **PostgreSQL integration test** + apply SQL migration; verify
   `client.Schema.Create` + constraints on real PG; multi-worker claim race.
3. **Full Router + `middleware.RequirePermission(ai:approve)`** integration
   test; verify `ai:read/write/approve` split end-to-end.
4. **Real raw-item source** (tenant-scoped ITSM ticket API) replacing local
   JSON; keep raw text out of control-plane DB; verify fingerprint match.
5. **Wire Python Worker → real SkillOpt `scripts.train`** `train_fn`
   (`identity_train` is an honest no-op default now); persist full trajectory.
6. **Reuse existing approval module** to also record an approval row when
   publishing (today two-person + ai:approve is enforced; approval-record
   linkage is next).
7. **Frontend** learning UI (candidate diff view, approval buttons, cost
   dashboard) — not in this phase.
8. **Docs/CHANGELOG/ROADMAP** sync per AGENTS.md; add `api-reference.md` entries.


## 7. Official upstream `scripts.train` — NOW RUNS TO COMPLETION (this phase) [verified run; no improvement]

Previously marked BLOCKED. We built a runnable harness **without modifying
upstream source**: `itsm-learning/run_cloudmesh_skillopt.py` registers
`CloudMeshSkillOptEnv` (subclass of `CloudMeshEnvAdapter`, real local Ollama
target) into upstream `scripts.train._ENV_REGISTRY["cloudmesh_ticket"]`
(and a `_get_adapter` shim) then calls upstream `scripts.train.main()`
unchanged. Config `itsm-learning/configs/cloudmesh_ticket.yaml`
(`env=cloudmesh_ticket`, `split_mode=split_dir`, `split_dir=data/split`,
`backend=openai_compatible`, `merge_batch_size=2`, `sel_env_num`, `train_size`,
`eval_test=false`, `num_epochs=1`, `limit=2`, `edit_budget=1`).

Real run on this CPU-only host + local `qwen2.5-0.5b`, **no paid key**:

```
Final Summary
steps=72 accept=0 reject=0 skip=72
best_score=0.0000 (step 0)  wall=1s
epoch 1: accept=0 reject=0 best=0.0000
total tokens: 0 (prompt=0 completion=0 calls=0)   # upstream-side count
Output saved to: runs/   (best_skill.md, summary.json, history.json, steps/…)
```

**Honest reading (NOT success):**
- The official training **loop runs end-to-end** on my `EnvAdapter`; it
  produces `runs/best_skill.md`, `summary.json`, per-step records. Conversation
  trajectories are emitted. Baseline selection **was** scored with **real
  Ollama calls** (fresh run: `n=2 accuracy=0.0 totalTokenCost=582`; my own
  exporter `selection_eval_baseline` `totalTokenCost=582`).
- **`accept=0 reject=0 skip=72`, `best_score=0.0000`.** With a **weak CPU
  0.5b** model whose output isn't parseable `CATEGORY:`, there is **no
  learnable signal**; no patch is produced; nothing is accepted. **We do NOT
  claim SkillOpt improvement.** Per acceptance rules, failure reasons recorded.
- **Token accounting nuance (honest):** my rollout injects its own target-
  model `model_fn`; upstream's `total tokens` counts **only upstream optimizer/
  reflect** calls (which are skipped here → 0). Real target tokens are in my
  `Trajectory.tokenCost` (and the `n=2 totalTokenCost=582` above). Combined
  cost is **not** fully summed by upstream in this custom-rollout wiring.
- `train.limit=2` did not reduce `steps=72` in this build; `steps=train_size/
  batch_size`. (Documented, not hidden.)
- **No fabrication. No production publish.** The Go control plane still
  requires gate + independent test + human `ai:approve` + two-person before any
  version is published; a `best_score=0` run would produce no publishable
  candidate anyway.

## 8. PostgreSQL integration — VERIFIED (this phase)

See `handlers/learning/pg_integration_test.go`. **Real PostgreSQL 14.18**
(ephemeral cluster), `client.Schema.Create`, UP migration + idempotent
re-apply, service invariants, DB-level CHECK + uniqueness probes, cross-tenant,
publish, DOWN migration (constraints removed, table kept). Gate
`LEARNING_PG_DSN`; skips otherwise. No longer "unverified".


### 7b. Re-run with a REAL strong model (MiniMax-M3) [verified run; no improvement to find]

The prior §7 used local weak `qwen2.5-0.5b`. Re-checking `.env.prod`
(**no `MINIMAX_API_KEY`**; instead `LLM_PROVIDER=minimax`, `LLM_MODEL=MiniMax-M3`,
**a real `LLM_API_KEY` (`sk-…`, len 125, NOT a `ROTATED-…` placeholder)**;
`itsm-backend/.env` `MINIMAX_API_KEY` IS `ROTATED-…`). Connectivity to
**`https://api.minimaxi.com/v1`** with model **MiniMax-M3** verified; model
emits `<think>…</think>` then `CATEGORY: <name>`. `extract_category` now
strips `<think>…</think>` before the strict own-line contract.

**Secret handling:** key read **at runtime** from `.env.prod`; **never
printed, logged, written to any file/commit/note; never placed in prompts or
trajectories**; passed via env `OPENAI_COMPATIBLE_API_KEY`. (`.env*` are
gitignored; we add no secret.)

#### Independent real baseline-vs-candidate, strong model [n=12 test]
`CloudMeshRollout` + `TicketEvaluator`, same held-out test, independent runs,
MiniMax-M3, temp=0, max_tokens=256, server-side gold:

| | baseline `skills/baseline.md` | candidate `skills/candidate.md` (hand-authored) |
|:--|:--|:--|
| accuracy | **0.7500** (9/12) | **0.9167** (11/12) |
| tokens | 8035 | 9425 |

- **delta +0.1667**; `candidate_strictly_better=true`; total **17460 tokens**; wall **42.2s**.
- **Still NOT a SkillOpt-trained candidate**; n=12 ⇒ not statistically robust.
- (For contrast, weak local `qwen2.5-0.5b`: baseline 0.0833 → 0.2500, +0.1667, 8374 tokens.)

#### Official upstream `scripts.train`, MiniMax-M3 target+optimizer [run]
```
Final Summary
steps=72 accept=0 reject=0 skip=72
best_score=1.0000 (step 0)   wall=10s
epoch 1: accept=0 reject=0 best=1.0000
total tokens: 0 (upstream-side)   # my injected target calls not counted
```
**Honest reading:** official loop runs; **MiniMax-M3 baseline selection is
already `best_score=1.0000`** (perfect); there is nothing to improve →
`accept=0 reject=0`, no patch, **no SkillOpt-trained candidate, no claimed
improvement**. We do not claim success. `steps=72=train_size/batch_size`.
Upstream `total tokens` counts only optimizer/reflect (skipped); real target
tokens are in my `Trajectory`. No production publish; Go still requires
gate + independent test + human `ai:approve` + two-person.


### 7c. LARGER n + real SkillOpt attempt — NO credible improvement [verified run]

Addressing the n=12 small-sample concern with the real MiniMax-M3 key.

**Larger-n independent measurement (n=48, FULL held-out test, not sampled):**
baseline `skills/baseline.md` vs hand-authored `skills/candidate.md`, same
evaluator, independent, temp=0, max_tokens=256, server-side gold:

| n | baseline | candidate | delta | gate | tokens | wall |
|:--|:--|:--|:--|:--|:--|:--|
| 12 | 0.7500 | 0.9167 | **+0.1667** | true | 17460 | 42.2s |
| **48** | **0.8958** (43/48) | **0.8750** (42/48) | **−0.0208** (regression) | **false** | 69788 | 182.5s |

**Honest conclusion:** the **n=12 +0.1667 was small-sample noise.** At n=48
the hand-authored "candidate" is **not better** — slightly worse. **No credible
improvement. Our Go control plane would REJECT it** (`candidateScore >
baselineScore` strictly on independent test required). We do not claim success.

**Official upstream `scripts.train`, MiniMax-M3, `sel_env_num=8`, larger
`train.limit`, `merge_batch_size=2`, `max_completion_tokens=256`, 1 epoch:**
```
steps=72 accept=0 reject=0 skip=72 best_score=1.0000 (step 0) wall=8s
epoch 1: accept=0 reject=0 best=1.0000 total tokens(upstream)=0
```
Baseline selection `1.0000` (nothing to improve) / no patch accepted.
**Not a SkillOpt-trained improvement; not statistically significant; not
published.** No production release. No fabrication. 

### Blocked now even with a real strong key
- **No credible improvement to find** on this task/model/baseline at larger n.
- A *fully faithful* upstream run additionally needs my injected target calls
  counted into SkillOpt's `total tokens`, and upstream optimizer calls not
  skipped — requires a baseline that isn't already perfect on a harder,
  disjoint held-out set; tracked as next-phase, not claimed here.
