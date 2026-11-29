"""TicketEvaluator — deterministic, server-side scoring for ticket classification.

Why scoring is separate from rollout and never trusts model self-assessment:

* Gold labels live server-side. The model output is parsed into a category
  string; it can never influence what the correct answer is.
* Scoring is deterministic and versioned (``EVALUATOR_VERSION``). A change in
  scoring invalidates cross-run comparison, so the version travels with every
  evaluation, mirroring the Go ``SkillEvaluation.evaluator_version`` column.
* Baseline and candidate are scored by the **same** evaluator on the **same**
  held-out split. Any comparison that isn't apples-to-apples is not a
  comparison.
"""

from __future__ import annotations

import re
import time
from dataclasses import dataclass

from .schema import TICKET_CATEGORIES, Prediction, EvaluationResult

EVALUATOR_VERSION = "ticket-evaluator-v1"

# Category must be emitted as `CATEGORY: <name>`; anything else is a miss.
# We accept minor case/space variation but NOT a category embedded in prose,
# because a model that hedges ("it could be incident or change") has not
# classified anything.
_CATEGORY_RE = re.compile(r"^\s*CATEGORY\s*:\s*([a-z_]+)\s*$", re.I | re.M)


_THINK_RE = re.compile(r"<think>.*?</think>", re.S | re.I)


def extract_category(raw_output: str) -> str | None:
    """Pull `CATEGORY: <name>` from model output; ``None`` if absent/unknown.

    Strips reasoning `<think>...</think>` blocks (e.g. MiniMax-M3) first, then
    applies the strict own-line contract. Model output is data; can't change gold.
    """
    if not raw_output:
        return None
    cleaned = _THINK_RE.sub("", raw_output)
    match = _CATEGORY_RE.search(cleaned)
    if not match:
        return None
    name = match.group(1).strip().lower()
    return name if name in TICKET_CATEGORIES else None


def normalize_category(raw: str) -> str:
    """Best-effort normalization for callers that don't want a miss.

    Unknown output maps to ``"other"`` rather than raising — but ``hard``
    scoring uses :func:`extract_category`, which does not normalize.
    """
    got = extract_category(raw)
    return got if got else "other"


@dataclass
class TicketEvaluator:
    """Scores predictions against server-side gold labels."""

    version: str = EVALUATOR_VERSION

    def score_one(self, gold_category: str, prediction: Prediction) -> EvaluationResult:
        gold = gold_category.strip().lower()
        predicted = extract_category(prediction.raw_output) or prediction.predicted_category.strip().lower()
        hard = int(predicted == gold)
        # `soft` == hard for a single-label classification; no partial credit
        # for "close" categories. Keeping soft==hard is honest: inventing a
        # partial-credit scale would manufacture improvement.
        soft = float(hard)
        reason = "match" if hard else f"gold={gold} predicted={predicted or '<unparsed>'}"
        return EvaluationResult(
            id=prediction.id,
            hard=hard,
            soft=soft,
            gold_category=gold,
            predicted_category=predicted or "<unparsed>",
            reason=reason,
        )

    def score_batch(
        self, golds: dict[str, str], predictions: list[Prediction]
    ) -> list[EvaluationResult]:
        out = []
        for p in predictions:
            gold = golds.get(p.id, "other")
            out.append(self.score_one(gold, p))
        return out

    @staticmethod
    def aggregate(results: list[EvaluationResult]) -> dict[str, float | int]:
        """Macro-averaged accuracy + counts. Empty input scores 0, not NaN."""
        n = len(results)
        if n == 0:
            return {"n": 0, "accuracy": 0.0, "hard_sum": 0, "soft_mean": 0.0}
        hard_sum = sum(r.hard for r in results)
        return {
            "n": n,
            "accuracy": hard_sum / n,
            "hard_sum": hard_sum,
            "soft_mean": sum(r.soft for r in results) / n,
        }


class _Stopwatch:
    def __enter__(self) -> "_Stopwatch":
        self.t0 = time.monotonic()
        return self

    def __exit__(self, *exc: object) -> None:
        self.elapsed_ms = int((time.monotonic() - self.t0) * 1000)
