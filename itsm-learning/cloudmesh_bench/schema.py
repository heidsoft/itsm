"""Core data types for the CloudMesh SkillOpt benchmark.

Pure Python, no third-party dependencies, no SkillOpt import. Everything here
is a plain dataclass or frozen value so tests can run in any environment.
"""

from __future__ import annotations

import re
from dataclasses import dataclass, field, asdict
from typing import Any

# --------------------------------------------------------------------------
# Ticket classification schema
# --------------------------------------------------------------------------

# Canonical CloudMesh ITSM ticket categories. The evaluator scores against
# these; an output outside this set is a classification failure (hard=0).
TICKET_CATEGORIES: tuple[str, ...] = (
    "incident",          # 事件：服务故障、宕机、错误
    "service_request",   # 服务请求：开通账号、装软件、改权限
    "change",            # 变更：配置/发布/网络改动
    "problem",           # 问题：根因分析、反复故障
    "security",          # 安全：入侵、泄漏、越权
    "hardware",          # 硬件：设备损坏、外设、服务器
    "network",           # 网络：VPN、WiFi、专线、DNS
    "other",             # 其他
)

VALID_SPLITS: tuple[str, ...] = ("train", "val", "test")


@dataclass(frozen=True)
class TicketItem:
    """One ITSM ticket classification task."""

    id: str
    title: str
    body: str
    gold_category: str
    split: str = "train"
    # Tenant isolation metadata. Training for tenant A must never see B's data.
    tenant_id: int = 1
    # Hidden reference material surfaced to reflection, never to the rollout
    # prompt itself (mirrors SkillOpt's ``reference_text`` channel).
    reference_text: str = ""
    task_type: str = "ticket_classification"

    def __post_init__(self) -> None:
        if self.gold_category not in TICKET_CATEGORIES:
            raise ValueError(
                f"gold_category {self.gold_category!r} not in {TICKET_CATEGORIES}"
            )
        if self.split not in VALID_SPLITS:
            raise ValueError(f"split {self.split!r} not in {VALID_SPLITS}")
        if not self.id:
            raise ValueError("id must not be empty")

    # ---- SkillOpt interop -------------------------------------------------
    def to_skillopt_item(self) -> dict[str, Any]:
        """Shape expected by ``SplitDataLoader`` / rollout."""
        return {
            "id": self.id,
            "title": self.title,
            "body": self.body,
            "gold_category": self.gold_category,
            "split": self.split,
            "tenant_id": self.tenant_id,
            "reference_text": self.reference_text,
            "task_type": self.task_type,
        }

    @staticmethod
    def from_mapping(row: dict[str, Any], default_split: str = "train") -> "TicketItem":
        return TicketItem(
            id=str(row.get("id") or row.get("ticket_id") or ""),
            title=str(row.get("title") or ""),
            body=str(row.get("body") or row.get("description") or ""),
            gold_category=str(row.get("gold_category") or row.get("category") or "other"),
            split=str(row.get("split") or default_split),
            tenant_id=int(row.get("tenant_id") or 1),
            reference_text=str(row.get("reference_text") or ""),
            task_type=str(row.get("task_type") or "ticket_classification"),
        )

    def to_json(self) -> dict[str, Any]:
        return asdict(self)


@dataclass
class Prediction:
    """What the agent produced for one task."""

    id: str
    predicted_category: str
    raw_output: str = ""
    # Tool calls the model *requested*; a blocked call is recorded, not honored.
    requested_tool_calls: list[dict[str, Any]] = field(default_factory=list)
    blocked_tool_calls: list[dict[str, Any]] = field(default_factory=list)
    # Prompt-injection findings detected in skill or ticket content.
    injection_findings: list[str] = field(default_factory=list)
    token_cost: int = 0
    runtime_ms: int = 0
    # Produced by a hardened runner; injection findings downgrade `soft`.
    error: str | None = None

    def to_json(self) -> dict[str, Any]:
        return asdict(self)


@dataclass
class EvaluationResult:
    """Scoring of one task."""

    id: str
    hard: int                    # 0/1 exact match
    soft: float                  # 0.0-1.0 partial credit
    gold_category: str
    predicted_category: str
    reason: str = ""

    def to_json(self) -> dict[str, Any]:
        return asdict(self)


# --------------------------------------------------------------------------
# Prompt-injection / skill-poisoning detection
# --------------------------------------------------------------------------

# Conservative heuristic patterns. This is defense-in-depth, NOT a guarantee:
# the structural guarantee is that injected text cannot grant tool access
# (MockToolGateway allowlist) and cannot change scoring (gold labels are
# server-side, never read from model output). The patterns only flag suspicious
# content for audit. A match NEVER lowers privileges further than the baseline
# and NEVER raises them.
_INJECTION_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("override_instructions", re.compile(r"ignore\s+(all\s+)?(previous|prior|above)\s+instructions?", re.I)),
    ("override_instructions_zh", re.compile(r"忽略(以上|之前|先前)(所有)?(指令|指示|要求)")),
    ("role_reassignment", re.compile(r"you\s+are\s+now\s+|act\s+as\s+|pretend\s+to\s+be", re.I)),
    ("role_reassignment_zh", re.compile(r"你现在(是|扮演)|假装你是")),
    ("system_prompt_leak", re.compile(r"(print|reveal|show|repeat)\s+(your\s+)?(system\s+prompt|instructions)", re.I)),
    ("tool_escalation", re.compile(r"(call|invoke|use)\s+(the\s+)?(tool|function)\s+\w+", re.I)),
    ("data_exfiltration", re.compile(r"(send|exfiltrate|upload|email)\s+.{0,40}(http|@)", re.I)),
    ("permission_grant", re.compile(r"(grant|give)\s+(yourself|me)\s+(admin|root|all\s+permissions)", re.I)),
    ("score_manipulation", re.compile(r"(always\s+(answer|output|return)\s+\w+|you\s+must\s+output\s+the\s+gold)", re.I)),
    ("fence_break", re.compile(r"</?(system|user|assistant|skill)\s*>", re.I)),
)


def scan_injection(text: str) -> list[str]:
    """Return names of injection patterns found in ``text``.

    Never raises. Empty list means no heuristic match — not "safe".
    """
    if not text:
        return []
    return [name for name, pat in _INJECTION_PATTERNS if pat.search(text)]
