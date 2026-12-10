"""CloudMesh SkillOpt benchmark adapter.

This package connects the CloudMesh ITSM ticket-classification task to
Microsoft SkillOpt. It is intentionally split into two layers:

* **Pure core** (``schema``, ``evaluator``, ``dataloader``, ``tool_gateway``,
  ``trajectory``) has **no** SkillOpt import. It can be tested and reused in
  CI where ``skillopt`` is not installed.
* **SkillOpt integration** (``adapter``, ``rollout``) imports SkillOpt lazily.
  A missing ``skillopt`` raises a clear error only when the adapter is built,
  never at import time of the package.

Why the split matters: the scoring and split-isolation rules are the parts
that must be provably correct. Making them depend on a heavy optional package
would mean they are only exercised in the one environment that happens to
install it.
"""

from __future__ import annotations

__all__ = [
    "CloudMeshSplitDataLoader",
    "TicketEvaluator",
    "MockToolGateway",
    "TrajectoryExporter",
    "TicketItem",
    "Prediction",
    "EvaluationResult",
]

__version__ = "0.1.0"


def __getattr__(name: str):
    """Lazy re-exports so importing the package stays cheap and dependency-free."""
    if name in {"CloudMeshSplitDataLoader", "TicketItem"}:
        from . import dataloader, schema

        return getattr(dataloader, name, None) or getattr(schema, name)
    if name in {"TicketEvaluator", "Prediction", "EvaluationResult"}:
        from . import evaluator

        return getattr(evaluator, name)
    if name == "MockToolGateway":
        from . import tool_gateway

        return tool_gateway.MockToolGateway
    if name == "TrajectoryExporter":
        from . import trajectory

        return trajectory.TrajectoryExporter
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")
