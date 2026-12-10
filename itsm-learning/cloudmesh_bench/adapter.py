"""CloudMeshEnvAdapter — SkillOpt ``EnvAdapter`` for CloudMesh ticket classification.

Implements SkillOpt's 4 abstract methods:
  * build_train_env / build_eval_env  → return a strictly isolated item list
  * rollout                           → CloudMeshRollout over the batch
  * get_task_types                    → ["ticket_classification"]

``reflect`` is intentionally left to SkillOpt's shared ``run_minibatch_reflect``
default; our trajectories provide the ``conversation.json`` it reads. Overriding
it would create a second, divergent reflection path.

Import of SkillOpt is lazy: constructing the adapter requires skillopt, but
importing this module does not.
"""

from __future__ import annotations

import json
import os
from typing import Any, Callable

from .dataloader import CloudMeshSplitDataLoader
from .evaluator import TicketEvaluator
from .rollout import CloudMeshRollout, ModelFn
from .schema import TicketItem
from .tool_gateway import MockToolGateway
from .trajectory import TrajectoryExporter

try:  # pragma: no cover - optional dependency
    from skillopt.envs.base import EnvAdapter as _SkillOptEnvAdapter
except Exception:  # pragma: no cover
    _SkillOptEnvAdapter = object  # type: ignore[assignment,misc]


class CloudMeshEnvAdapter(_SkillOptEnvAdapter):  # type: ignore[misc,valid-type]
    """SkillOpt environment adapter backed by CloudMesh ITSM tickets."""

    def __init__(
        self,
        loader: CloudMeshSplitDataLoader,
        model_fn: ModelFn,
        *,
        allowed_tools: set[str] | None = None,
        tenant_id: int | None = None,
    ) -> None:
        self.loader = loader.for_tenant(tenant_id) if tenant_id else loader
        # attributes SkillOpt's default `reflect` reads
        self.analyst_workers = 1
        self.failure_only = False
        self.minibatch_size = 1
        self.edit_budget = 1
        self.max_completion_tokens = 4096
        self.rollout_engine = CloudMeshRollout(
            model_fn=model_fn,
            evaluator=TicketEvaluator(),
            tool_gateway=MockToolGateway(allowed_tools=allowed_tools or set()),
        )
        self._exporter_cls = TrajectoryExporter

    # ---- lifecycle --------------------------------------------------------
    def setup(self, cfg: dict) -> None:
        self._cfg = dict(cfg)

    def get_dataloader(self) -> CloudMeshSplitDataLoader:
        return self.loader

    def get_task_types(self) -> list[str]:
        return ["ticket_classification"]

    # ---- env construction (strict split isolation) -----------------------
    def build_train_env(self, batch_size: int, seed: int, **kwargs: Any) -> list[TicketItem]:
        items = self.loader.get_split("train")
        return _deterministic_sample(items, batch_size, seed)

    def build_eval_env(self, env_num: int, split: str, seed: int, **kwargs: Any) -> list[TicketItem]:
        # `split` maps SkillOpt names onto our isolated splits; only held-out
        # splits may be used for evaluation, and train is never mixed in.
        s = {"valid_seen": "val", "valid_unseen": "val", "val": "val", "test": "test"}.get(split, split)
        if s not in {"val", "test"}:
            raise ValueError(f"eval split must be val/test, got {split!r}")
        items = self.loader.get_split(s)
        return _deterministic_sample(items, env_num, seed)

    # ---- env from batch (use batch.payload when present) -----------------
    def build_env_from_batch(self, batch, **kwargs):
        # SkillOpt's default drops batch.payload; we prefer the already-sampled
        # items the dataloader put there, falling back to our own sampling.
        payload = getattr(batch, "payload", None)
        if payload:
            return [_item_from_mapping(x) if isinstance(x, dict) else x for x in payload]
        if batch.phase == "train":
            return self.build_train_env(batch_size=batch.batch_size, seed=batch.seed, **kwargs)
        return self.build_eval_env(env_num=batch.batch_size, split=batch.split, seed=batch.seed, **kwargs)

    # ---- rollout ----------------------------------------------------------
    def rollout(self, env_manager: list[TicketItem], skill_content: str, out_dir: str, **kwargs: Any) -> list[dict]:
        rows, trajs = self.rollout_engine.run_batch(skill_content, env_manager, out_dir)
        if out_dir:
            exporter = self._exporter_cls(out_dir)
            exporter.export_all(trajs)
            exporter.write_summary(trajs)
        return rows

    def attach_reference_context(self, results: list[dict], items: list[dict] | None) -> list[dict]:
        # Reuse SkillOpt behavior when present; otherwise no-op passthrough.
        parent = getattr(super(), "attach_reference_context", None)
        if callable(parent):  # pragma: no cover
            return parent(results, items)
        return list(results)


def _item_from_mapping(x: dict) -> TicketItem:
    return TicketItem.from_mapping(x, default_split=x.get("split", "train"))


def _deterministic_sample(items: list[TicketItem], n: int, seed: int) -> list[TicketItem]:
    if n <= 0 or not items:
        return []
    import random

    pool = list(items)
    random.Random(seed).shuffle(pool)
    # n larger than pool returns the whole pool once, never padded duplicates.
    return pool[:n] if n < len(pool) else pool
