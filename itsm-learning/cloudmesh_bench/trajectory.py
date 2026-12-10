"""TrajectoryExporter — emit SkillOpt-compatible session trajectories.

SkillOpt's reflection stage reads ``conversation.json`` per prediction
directory (a sampled trajectory list); without it, results are skipped from
learning. This exporter writes, per task:

    out_dir/predictions/<id>/conversation.json   # trajectory list
    out_dir/predictions/<id>/result.json         # scored result row
    out_dir/predictions/<id>/meta.json           # token/runtime/injection

A learning run is only auditable if the trajectory is preserved verbatim.
We preserve model output, requested tool calls, blocked calls, and injection
findings. We never write secrets: conversation content is already
model-visible text; API keys are never placed in messages.

Conversation shape (SkillOpt-compatible):
    [{"role": "system", "content": ...},
     {"role": "user", "content": ...},
     {"role": "assistant", "content": ...}]
"""

from __future__ import annotations

import json
import os
from dataclasses import dataclass, field
from typing import Any

from .evaluator import EVALUATOR_VERSION


@dataclass
class Trajectory:
    task_id: str
    split: str
    skill_content_sha256: str
    messages: list[dict[str, Any]] = field(default_factory=list)
    requested_tool_calls: list[dict[str, Any]] = field(default_factory=list)
    blocked_tool_calls: list[dict[str, Any]] = field(default_factory=list)
    injection_findings: list[str] = field(default_factory=list)
    hard: int = 0
    soft: float = 0.0
    token_cost: int = 0
    runtime_ms: int = 0
    evaluator_version: str = EVALUATOR_VERSION
    tenant_id: int = 1

    def conversation(self) -> list[dict[str, Any]]:
        return list(self.messages)

    def result_row(self) -> dict[str, Any]:
        return {
            "id": self.task_id,
            "hard": self.hard,
            "soft": self.soft,
            "split": self.split,
            "task_type": "ticket_classification",
            "evaluator_version": self.evaluator_version,
        }


class TrajectoryExporter:
    """Writes trajectories to disk in SkillOpt-compatible layout."""

    def __init__(self, out_dir: str) -> None:
        self.out_dir = out_dir
        self.predictions_dir = os.path.join(out_dir, "predictions")
        os.makedirs(self.predictions_dir, exist_ok=True)

    def export(self, traj: Trajectory) -> str:
        safe_id = _safe_component(traj.task_id)
        pred_dir = os.path.join(self.predictions_dir, safe_id)
        os.makedirs(pred_dir, exist_ok=True)

        _write_json(os.path.join(pred_dir, "conversation.json"), traj.conversation())
        _write_json(os.path.join(pred_dir, "result.json"), traj.result_row())
        _write_json(os.path.join(pred_dir, "meta.json"), {
            "requestedToolCalls": traj.requested_tool_calls,
            "blockedToolCalls": traj.blocked_tool_calls,
            "injectionFindings": traj.injection_findings,
            "tokenCost": traj.token_cost,
            "runtimeMs": traj.runtime_ms,
            "skillContentSha256": traj.skill_content_sha256,
            "evaluatorVersion": traj.evaluator_version,
            "tenantId": traj.tenant_id,
        })
        return pred_dir

    def export_all(self, trajectories: list[Trajectory]) -> list[str]:
        return [self.export(t) for t in trajectories]

    def write_summary(self, trajectories: list[Trajectory]) -> str:
        n = len(trajectories)
        summary = {
            "n": n,
            "accuracy": (sum(t.hard for t in trajectories) / n) if n else 0.0,
            "totalTokenCost": sum(t.token_cost for t in trajectories),
            "totalRuntimeMs": sum(t.runtime_ms for t in trajectories),
            "blockedToolCallCount": sum(len(t.blocked_tool_calls) for t in trajectories),
            "injectionFindingCount": sum(len(t.injection_findings) for t in trajectories),
            "evaluatorVersion": EVALUATOR_VERSION,
        }
        path = os.path.join(self.out_dir, "summary.json")
        _write_json(path, summary)
        return path


def _safe_component(task_id: str) -> str:
    """Filesystem-safe dir name. Path traversal in ids cannot escape out_dir."""
    cleaned = "".join(c if (c.isalnum() or c in "-_") else "_" for c in task_id)
    cleaned = cleaned.strip("._") or "unknown"
    return cleaned[:100]


def _write_json(path: str, obj: Any) -> None:
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(obj, fh, ensure_ascii=False, indent=2)
