"""CloudMesh Learning Worker (Python).

Pulls learning jobs from the Go control plane (`handlers/learning`), runs the
SkillOpt-compatible evaluation in an isolated process, and reports results back.

Security boundaries (must hold; see docs/architecture/agent-learning-plane.md):

* The worker is an **untrusted executor**. It can claim work and report results,
  but it cannot publish a skill. Publishing requires a separate human-approval
  call with `ai:approve`, enforced in Go. A poisoned skill produced by training
  cannot escalate itself.
* Tenant isolation is end-to-end. The worker reads `tenantId` from the claimed
  job and only loads raw tickets for that tenant. The Go `LearningDataset`
  stores only **fingerprints**; raw ticket text never enters the control-plane
  DB. The worker re-verifies fingerprints against the manifest before training.
* Budget is enforced server-side. The worker reports *cumulative* consumption;
  Go re-judges over-budget and can mark the job failed. The worker also checks
  `cancelRequested` on every heartbeat and stops at a step boundary.
* No secrets are logged. Provider keys come from env, are never written to the
  trajectory, never put in messages, never sent to Go.
* Tool calls during rollout go through `MockToolGateway` (empty allowlist for
  classification); injected skill/ticket text cannot grant tools.

Transport: thin stdlib `urllib` HTTP client (no new dependency). Auth token is
read from env `LEARNING_TOKEN` and sent as `Authorization: Bearer`.
"""

from __future__ import annotations

import json
import os
import sys
import time
import urllib.request
import urllib.error
from dataclasses import dataclass
from typing import Any, Callable

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from cloudmesh_bench.schema import TicketItem  # noqa: E402
from cloudmesh_bench.dataloader import CloudMeshSplitDataLoader, fingerprint_item, assert_no_leakage  # noqa: E402
from cloudmesh_bench.rollout import CloudMeshRollout, ModelReply  # noqa: E402
from cloudmesh_bench.tool_gateway import MockToolGateway  # noqa: E402
from cloudmesh_bench.evaluator import TicketEvaluator  # noqa: E402
from cloudmesh_bench.trajectory import TrajectoryExporter  # noqa: E402

# --------------------------------------------------------------------------
# Control-plane HTTP client
# --------------------------------------------------------------------------

@dataclass
class CPConfig:
    base_url: str
    token: str = ""
    tenant_id: int = 1
    worker_id: str = "learning-worker-1"
    lease_seconds: int = 300

    @classmethod
    def from_env(cls) -> "CPConfig":
        return cls(
            base_url=os.environ.get("LEARNING_BASE_URL", "http://127.0.0.1:8090/api/v1").rstrip("/"),
            token=os.environ.get("LEARNING_TOKEN", ""),
            tenant_id=int(os.environ.get("LEARNING_TENANT_ID", "1")),
            worker_id=os.environ.get("LEARNING_WORKER_ID", f"worker-{os.getpid()}"),
            lease_seconds=int(os.environ.get("LEARNING_LEASE_SECONDS", "300")),
        )


class ControlPlaneError(RuntimeError):
    pass


class ControlPlane:
    def __init__(self, cfg: CPConfig) -> None:
        self.cfg = cfg

    def _req(self, method: str, path: str, body: dict | None = None) -> Any:
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(
            f"{self.cfg.base_url}{path}", data=data, method=method,
            headers={"Content-Type": "application/json", "Authorization": f"Bearer {self.cfg.token}"},
        )
        try:
            with urllib.request.urlopen(req, timeout=60) as r:
                payload = json.load(r)
        except urllib.error.HTTPError as e:
            # 409 = state conflict (e.g. cancelled / over budget / lease lost).
            raise ControlPlaneError(f"{method} {path} -> {e.code} {e.read()[:300].decode('utf-8','replace')}")
        except Exception as e:
            raise ControlPlaneError(f"{method} {path} -> {type(e).__name__}: {e}")
        if isinstance(payload, dict) and payload.get("code", 0) != 0:
            raise ControlPlaneError(f"{method} {path} -> app error {payload.get('message')}")
        return payload.get("data") if isinstance(payload, dict) else payload

    def claim(self) -> dict | None:
        return self._req("POST", "/learning/jobs/claim",
                         {"workerId": self.cfg.worker_id, "leaseSeconds": self.cfg.lease_seconds})

    def get_skill_version(self, vid: int) -> dict:
        return self._req("GET", f"/learning/skill-versions/{vid}")

    def get_dataset(self, did: int) -> dict:
        return self._req("GET", f"/learning/datasets/{did}")

    def heartbeat(self, job_id: int, tokens: int, runtime_s: int, cost_micros: int) -> dict:
        return self._req("POST", f"/learning/jobs/{job_id}/heartbeat", {
            "workerId": self.cfg.worker_id,
            "consumedTokens": tokens, "consumedRuntimeSeconds": runtime_s,
            "consumedCostMicros": cost_micros, "leaseSeconds": self.cfg.lease_seconds,
        })

    def complete(self, job_id: int, req: dict) -> dict:
        return self._req("POST", f"/learning/jobs/{job_id}/complete", {"workerId": self.cfg.worker_id, **req})

    def fail(self, job_id: int, error_class: str, message: str) -> None:
        try:
            self._req("POST", f"/learning/jobs/{job_id}/fail",
                      {"workerId": self.cfg.worker_id, "errorClass": error_class, "errorMessage": message[:800]})
        except ControlPlaneError:
            pass  # already terminal; nothing to do


# --------------------------------------------------------------------------
# Raw ticket sourcing (tenant-isolated; raw text never stored in control plane)
# --------------------------------------------------------------------------

def load_raw_items(source_path: str, tenant_id: int) -> list[TicketItem]:
    """Load raw tickets for ONE tenant from a JSON file.

    In production this would query the tenant-scoped ITSM ticket API with the
    worker's own authorization. Either way, only `tenant_id`'s data is read.
    """
    rows = json.load(open(source_path, encoding="utf-8"))
    items = []
    for r in rows:
        if int(r.get("tenant_id", tenant_id)) != tenant_id:
            continue  # never cross tenants
        items.append(TicketItem.from_mapping(r, default_split=r.get("split", "train")))
    return items


def verify_manifest(items: list[TicketItem], manifest: dict[str, list[str]]) -> None:
    """Re-verify our reconstructed items match the control-plane fingerprints.

    If the worker's view of the data doesn't match what was approved, refuse to
    train — a mismatch means either drift or an attempt to poison the dataset.
    """
    ours = {"train": [], "val": [], "test": []}
    for i in items:
        ours.setdefault(i.split, []).append(fingerprint_item(i))
    for k in ours:
        ours[k].sort()
    expected = {k: sorted(manifest.get(k, [])) for k in ("train", "val", "test")}
    if ours != expected:
        raise ControlPlaneError(
            "raw items do not match control-plane splitManifest fingerprints; refusing to train"
        )
    assert_no_leakage(expected)


# --------------------------------------------------------------------------
# Candidate generation + diff
# --------------------------------------------------------------------------

TrainFn = Callable[[str, list[TicketItem]], str]


def identity_train(baseline_skill: str, train_items: list[TicketItem]) -> str:
    """Default no-op trainer. Real SkillOpt wiring replaces this.

    Returning the baseline unchanged is honest: no improvement is claimed.
    """
    return baseline_skill


def make_unified_diff(baseline: str, candidate: str, label: str = "skill") -> str:
    import difflib
    return "".join(difflib.unified_diff(
        baseline.splitlines(keepends=True), candidate.splitlines(keepends=True),
        fromfile=f"{label}.baseline", tofile=f"{label}.candidate",
    ))


# --------------------------------------------------------------------------
# One job
# --------------------------------------------------------------------------

def run_job(
    cp: ControlPlane,
    job: dict,
    items: list[TicketItem],
    model_fn,
    train_fn: TrainFn = identity_train,
    out_root: str | None = None,
) -> dict:
    job_id = job["id"]
    tenant_id = job["tenantId"]
    started = time.time()
    total_tokens = 0

    base_version = cp.get_skill_version(job["baseSkillVersionId"])
    baseline_skill = base_version["content"]

    loader = CloudMeshSplitDataLoader(items, tenant_id=tenant_id)
    train_items = loader.get_split("train")
    val_items = loader.get_split("val")
    test_items = loader.get_split("test")

    rollout = CloudMeshRollout(model_fn=model_fn, evaluator=TicketEvaluator(), tool_gateway=MockToolGateway(allowed_tools=set()))

    def score(skill: str, batch: list[TicketItem]) -> tuple[float, int, list]:
        rows, trajs = rollout.run_batch(skill, batch)
        n = len(rows)
        acc = (sum(r["hard"] for r in rows) / n) if n else 0.0
        toks = sum(t.token_cost for t in trajs)
        return acc, toks, trajs

    # ---- produce candidate (in isolation; cannot publish) ----
    candidate_skill = train_fn(baseline_skill, train_items)

    # ---- independent baseline vs candidate on SAME held-out splits ----
    evaluations = []
    for split, batch in (("val", val_items), ("test", test_items)):
        base_acc, bt, _ = score(baseline_skill, batch)
        total_tokens += bt
        cand_acc, ct, trajs = score(candidate_skill, batch)
        total_tokens += ct
        n = len(batch)
        passed = cand_acc > base_acc
        evaluations.append({
            "split": split, "sampleCount": n,
            "baselineScore": base_acc, "candidateScore": cand_acc,
            "passed": passed, "tokenCost": bt + ct,
            "evaluatorVersion": "ticket-evaluator-v1",
        })
        # persist trajectory for audit
        if out_root:
            exp = TrajectoryExporter(os.path.join(out_root, f"job-{job_id}", split))
            exp.export_all(trajs); exp.write_summary(trajs)

        runtime_s = int(time.time() - started)
        cp.heartbeat(job_id, total_tokens, runtime_s, 0)  # raises on cancel/over-budget

    val = next((e for e in evaluations if e["split"] == "val"), None)
    test = next((e for e in evaluations if e["split"] == "test"), None)
    gate_passed = bool(val and test and val["passed"] and test["passed"] and test["candidateScore"] > test["baselineScore"])

    diff = make_unified_diff(baseline_skill, candidate_skill)
    base_score = val["baselineScore"] if val else 0.0
    cand_score = val["candidateScore"] if val else 0.0
    result = cp.complete(job_id, {
        "candidateContent": candidate_skill,
        "diff": diff,
        "baselineScore": base_score,
        "candidateScore": cand_score,
        "gatePassed": gate_passed,
        "gateReason": "strict improvement on val+test" if gate_passed else "no strict improvement; see evaluations",
        "evaluations": evaluations,
    })
    return result


def main() -> int:
    cfg = CPConfig.from_env()
    cp = ControlPlane(cfg)
    source = os.environ.get("LEARNING_ITEMS_FILE", "")
    out_root = os.environ.get("LEARNING_OUT_DIR", os.path.join(os.path.dirname(os.path.abspath(__file__)), "out"))
    model_name = os.environ.get("OLLAMA_MODEL", "qwen2.5-0.5b-local:latest")
    base_url = os.environ.get("OPENAI_COMPATIBLE_BASE_URL", "http://127.0.0.1:11434/v1")

    def model_fn(messages):
        data = json.dumps({"model": model_name, "messages": messages, "max_tokens": 16, "temperature": 0}).encode()
        req = urllib.request.Request(f"{base_url}/chat/completions", data=data,
                                     headers={"Content-Type": "application/json", "Authorization": "Bearer ollama"})
        with urllib.request.urlopen(req, timeout=300) as r:
            d = json.load(r)
        u = d.get("usage", {})
        return ModelReply(text=d["choices"][0]["message"]["content"], token_cost=u.get("total_tokens") or 0)

    job = cp.claim()
    if not job:
        print("no claimable job"); return 0

    try:
        items = load_raw_items(source, job["tenantId"])
        dataset = cp.get_dataset(job["datasetId"])
        verify_manifest(items, dataset.get("splitManifest", {}))
        result = run_job(cp, job, items, model_fn, out_root=out_root)
        print("job", job["id"], "->", result.get("status"), "gate", result.get("gatePassed"))
        return 0
    except ControlPlaneError as e:
        msg = str(e)
        # cancellation / budget are controlled stops, not crashes
        klass = "cancelled" if "cancelled" in msg.lower() else ("budget_exceeded" if "预算" in msg or "budget" in msg.lower() else "control_plane_error")
        cp.fail(job["id"], klass, msg)
        print("job", job["id"], "failed", klass); return 1
    except Exception as e:  # noqa: BLE001 — worker must not swallow; report + nonzero
        cp.fail(job["id"], type(e).__name__, str(e))
        print("job", job["id"], "exception", type(e).__name__, str(e)[:200]); return 2


if __name__ == "__main__":
    raise SystemExit(main())
