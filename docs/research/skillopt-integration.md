# SkillOpt integration research

Research report, Phase B + C. Separates **verified** / **unverified** /
**blocked**. No fabricated results; raw artifacts referenced.

## 1. Upstream pin

- Repo: `microsoft/SkillOpt`
- Commit: `6836eb22fdf3d0fe43f8988fbaa18e0349fc14c9` (2026-11-28)
- Version: `0.2.0`
- **License: MIT** (reviewed `LICENSE`; permissive; no copyleft obligation on
  CloudMesh). [verified]
- Requires Python ≥3.10. [verified via `pyproject.toml`]

Clone (outside repo tree):
`/private/var/folders/.../skillopt-upstream`.

## 2. What SkillOpt is (verified by reading source)

SkillOpt = "agent skills as trainable parameters." It does **not** train model
weights. It iterates: rollout → reflect → propose edits → gate on held-out
val → update `best_skill.md`. Core package `skillopt`, entry
`scripts/train.py`, `scripts/eval_only.py`.

### Adapter contract (`skillopt/envs/base.py`, `docs/guide/new-benchmark.md`)

`EnvAdapter(ABC)`, **4 abstract methods** [verified]:

1. `build_train_env(batch_size, seed, **kw)`
2. `build_eval_env(env_num, split, seed, **kw)`
3. `rollout(env_manager, skill_content, out_dir, **kw) -> list[dict]`
   each dict has `id`, `hard` (0/1), `soft` (0–1)
4. `get_task_types() -> list[str]`

`reflect(...)` has a **default** using `run_minibatch_reflect`; not required.
`setup`, `get_dataloader`, `build_env_from_batch`, `attach_reference_context`
have defaults.

### Dataloader (`skillopt/datasets/base.py`)

`SplitDataLoader(BaseDataLoader)`, `split_mode` ∈ {`ratio`,`split_dir`},
`split_ratio` default `"2:1:7"`, standard layout `split_dir/{train,val,test}`.
`load_split_items(split_path)` abstract. [verified]

### Trajectory requirement

Reflection needs **`conversation.json` per prediction dir**; without it,
results are **skipped from learning**. [verified in source + `new-benchmark.md`]

### Model backend

`model.backend` ∈ {`azure_openai`, `openai`, `openai_compatible`, `minimax`, ...}.
`openai_compatible`: `OPENAI_COMPATIBLE_BASE_URL` / `_API_KEY` / `_MODEL`,
default base `https://api.openai.com/v1`. For Ollama:
`OPENAI_COMPATIBLE_BASE_URL=http://127.0.0.1:11434/v1`, any non-empty key.
[verified in `skillopt/model/openai_compatible_backend.py` + `configs/_base_`]
**`_base_` in YAML is a string path, not a list.** [verified]

### CLI (`scripts/train.py --help`, `configs/_base_/default.yaml`)

`--config`, `--train_env`, `--skill_init`, `--out_root`, `--name`, `--env`,
`--model`, `--baseline`, `--limit`, `--split_mode`, `--split_ratio`,
`--split_seed`, `--split_output_dir`, `--data_path`, `--split_dir`,
`train.{num_epochs,batch_size,accumulation,seed,limit}`,
`gradient.{minibatch_size,merge_batch_size,analyst_workers,failure_only,...}`,
`optimizer.{learning_rate,...,edit_budget,...}`,
`evaluation.{...}`, `env.*`. [verified `--help` runs]

## 3. Dependency & security review

- `pip install -e .` **fails** building `cryptography` (Rust/maturin) on this
  Intel CPU-only host. [verified]
  Workaround used: `pip install --no-deps -e .` + manual
  `openai pyyaml numpy openpyxl httpx`. `azure.identity` is **lazily imported**
  (not needed for `openai_compatible`). `import skillopt` → `0.2.0`. [verified]
- Isolated venv: `/private/var/folders/.../skillopt-venv`, Python 3.10.17
  (`/usr/local/bin/python3.10`; system Python 3.9.6 too old). [verified]
- No production CloudMesh secrets needed for the POC. MiniMax key in
  `itsm-backend/.env` is a **placeholder** (`ROTATED-…`), unusable. [verified]
- SkillOpt itself does no sandboxing; **our** security boundary is the
  `CloudMeshRollout`/`MockToolGateway` + Go control plane (see architecture).
  A poisoned skill cannot grant tools or bypass approval. [design + tested]

## 4. CloudMesh adapter (Phase C) — implemented

Scenario: **ticket classification**. Package `itsm-learning/cloudmesh_bench`.

| Required | Implemented | File |
|:--|:--|:--|
| `CloudMeshSplitDataLoader` | ✅ extends `SplitDataLoader`; strict train/val/test + tenant isolation; `load_split_items` | `dataloader.py` |
| `CloudMeshEnvAdapter` | ✅ `EnvAdapter`; 4 methods; split mapping | `adapter.py` |
| `CloudMeshRollout` | ✅ prompt build; model call; output parse; tool gate; scoring; trajectory | `rollout.py` |
| `TicketEvaluator` | ✅ deterministic `CATEGORY:` match; versioned; no partial credit; server-side gold | `evaluator.py` |
| `TrajectoryExporter` | ✅ `conversation.json` + `result.json` + `meta.json`; path-safe ids; summary; token/runtime/security | `trajectory.py` |
| `MockToolGateway` | ✅ allowlist (empty); no exec; per-episode budget; blocked log | `tool_gateway.py` |

Python Worker `itsm-learning/worker/learning_worker.py` integrates with Go.

## 5. Phase E security guarantees (tested)

Python (`tests/test_phase_e_security.py`, 34 tests) + Go
(`handlers/learning/service_phasee_test.go`). See POC report for commands.

- split isolation + id-rename can't defeat leakage; manifest→Go shape
- tenant isolation
- server-side gold; strict `CATEGORY:` parse; empty→0 not crash
- independent baseline-vs-candidate on same split
- failed candidate rejected; gate = strict improvement + test + 2-person
- injection patterns detected; poisoned skill/ticket can't grant tools/change gold
- unauthorized tool blocked; malformed tool call not executed; no `eval`; budget
- `conversation.json` emitted; path traversal safe; no secrets in trajectory

## 6. What SkillOpt training can and cannot prove here

See **POC report** for the honest experimental result. Summary of limits:

- Weak local CPU model ⇒ noisy/small gains; n small ⇒ not statistically robust.
- `CloudMeshRollout` real run verified; **full upstream `scripts/train.py`
  training loop** on this host is **blocked** (see §7). We do **not** claim
  SkillOpt-in-the-loop produced the improvement; our real baseline-vs-candidate
  used a **hand-authored** candidate to validate the *measurement*, not a
  SkillOpt-trained one.
