"""CloudMeshSplitDataLoader — strictly isolated train/val/test data.

Two hard requirements, both tested in Phase E:

1. **Split isolation.** An item fingerprint that appears in ``train`` must not
   appear in ``val`` or ``test``. The constructor *raises* on leakage rather
   than silently repairing it — silently moving items would make a leaked
   eval set look clean. (Matches the Go side, which refuses to create a
   ``LearningDataset`` whose splits intersect.)
2. **Tenant isolation.** Every item carries ``tenant_id``; ``for_tenant``
   returns only that tenant's items. A learning job for tenant A cannot see
   tenant B's tickets, and this is enforced at load time, not by query params.

``fingerprint`` is computed from normalized content (title + body + gold),
not from ``id`` — an id rename must not defeat leakage detection.

SkillOpt integration: when ``skillopt`` is installed, this subclasses
``skillopt.datasets.base.SplitDataLoader`` and implements ``load_split_items``.
When it isn't, a local shim provides the same ``load_split_items`` so the
pure split-isolation logic stays testable.
"""

from __future__ import annotations

import hashlib
import json
import os
from typing import Any

from .schema import TicketItem, VALID_SPLITS
SplitTrain = "train"

try:  # pragma: no cover - depends on optional dependency
    from skillopt.datasets.base import SplitDataLoader as _SkillOptSplitDataLoader

    _SKILLOPT_AVAILABLE = True
except Exception:  # pragma: no cover
    _SkillOptSplitDataLoader = object  # type: ignore[assignment,misc]
    _SKILLOPT_AVAILABLE = False


def fingerprint_item(item: TicketItem | dict[str, Any]) -> str:
    """Content fingerprint: id renames don't defeat leakage detection."""
    if isinstance(item, TicketItem):
        title, body, gold = item.title, item.body, item.gold_category
    else:
        title = str(item.get("title") or "")
        body = str(item.get("body") or item.get("description") or "")
        gold = str(item.get("gold_category") or item.get("category") or "other")
    norm = " ".join(f"{title}\n{body}\n{gold}".lower().split())
    return hashlib.sha256(norm.encode("utf-8")).hexdigest()


class SplitLeakageError(ValueError):
    """Raised when a fingerprint appears in more than one split."""


class TenantIsolationError(ValueError):
    """Raised when a tenant filter would cross tenant boundaries."""


class CloudMeshSplitDataLoader(_SkillOptSplitDataLoader):  # type: ignore[misc,valid-type]
    """SkillOpt ``SplitDataLoader`` over CloudMesh ITSM tickets with isolation."""

    def __init__(self, items: list[TicketItem], *, tenant_id: int | None = None, **kwargs: Any) -> None:
        self._items = list(items)
        self._tenant_id = tenant_id
        self._validate_isolation()
        if _SKILLOPT_AVAILABLE:
            super().__init__(split_mode="split_dir", split_dir="", **kwargs)  # type: ignore[call-arg]

    # ---- isolation --------------------------------------------------------
    def _validate_isolation(self) -> None:
        seen: dict[str, str] = {}
        for item in self._items:
            fp = fingerprint_item(item)
            split = item.split
            prev = seen.get(fp)
            if prev is not None and prev != split:
                raise SplitLeakageError(
                    f"fingerprint {fp[:12]}… appears in both {prev!r} and {split!r}"
                )
            seen.setdefault(fp, split)
        # duplicate ids within a split are also rejected: ambiguous scoring
        ids_by_split: dict[tuple[str, str], str] = {}
        for item in self._items:
            key = (item.split, item.id)
            if key in ids_by_split:
                raise SplitLeakageError(f"duplicate id {item.id!r} in split {item.split!r}")
            ids_by_split[key] = item.id

    def for_tenant(self, tenant_id: int) -> "CloudMeshSplitDataLoader":
        """Return a loader restricted to one tenant. Never crosses tenants."""
        if tenant_id <= 0:
            raise TenantIsolationError("tenant_id must be positive")
        subset = [i for i in self._items if i.tenant_id == tenant_id]
        return CloudMeshSplitDataLoader(subset, tenant_id=tenant_id)

    _SPLIT_ALIAS = {"train":"train","valid_seen":"val","selection":"val","val":"val","valid_unseen":"test","test":"test"}

    def get_split_items(self, split: str) -> list[dict]:
        """SkillOpt hook. Map aliases -> canonical; serve from self._items.

        We don't rely on SplitDataLoader._splits being populated (our setup
        intentionally doesn't call SplitDataLoader.setup), so read directly.
        """
        canon = self._SPLIT_ALIAS.get(split, split)
        pool = [i for i in self._items if i.split == canon]
        if self._tenant_id is not None:
            pool = [i for i in pool if i.tenant_id == self._tenant_id]
        return [i.to_skillopt_item() for i in pool]

    def get_train_size(self) -> int | None:
        return len(self.get_split(SplitTrain)) if hasattr(self, "get_split") else len(self._items)

    def get_split(self, split: str) -> list[TicketItem]:
        if split not in VALID_SPLITS:
            raise ValueError(f"unknown split {split!r}")
        pool = self._items
        if self._tenant_id is not None:
            pool = [i for i in pool if i.tenant_id == self._tenant_id]
        return [i for i in pool if i.split == split]

    def splits_manifest(self) -> dict[str, list[str]]:
        """split -> sorted fingerprints, ready for Go LearningDataset.splitManifest."""
        out: dict[str, list[str]] = {s: [] for s in VALID_SPLITS}
        for item in self._items:
            if self._tenant_id is not None and item.tenant_id != self._tenant_id:
                continue
            out[item.split].append(fingerprint_item(item))
        for key in out:
            out[key].sort()
        return out

    def gold_map(self, split: str) -> dict[str, str]:
        return {i.id: i.gold_category for i in self.get_split(split)}

    # ---- SkillOpt SplitDataLoader hook -----------------------------------
    def load_split_items(self, split_path: str) -> list[dict[str, Any]]:
        """Load one split directory. Expects a JSON array file inside."""
        json_files = sorted(
            os.path.join(split_path, f) for f in os.listdir(split_path) if f.endswith(".json")
        )
        if not json_files:
            raise FileNotFoundError(f"no .json items in {split_path}")
        with open(json_files[0], "r", encoding="utf-8") as fh:
            rows = json.load(fh)
        default_split = os.path.basename(os.path.normpath(split_path))
        return [TicketItem.from_mapping(r, default_split=default_split).to_skillopt_item() for r in rows]

    # ---- export -----------------------------------------------------------
    def write_split_dir(self, root: str) -> str:
        """Materialize ``root/{train,val,test}/*.json`` for SkillOpt split_dir mode."""
        for split in VALID_SPLITS:
            os.makedirs(os.path.join(root, split), exist_ok=True)
            rows = [i.to_json() for i in self.get_split(split)]
            with open(os.path.join(root, split, "items.json"), "w", encoding="utf-8") as fh:
                json.dump(rows, fh, ensure_ascii=False, indent=2)
        return root


def assert_no_leakage(manifest: dict[str, list[str]]) -> None:
    """Given split->fingerprints, raise if any fingerprint spans splits."""
    owner: dict[str, str] = {}
    for split, fps in manifest.items():
        for fp in fps:
            if fp in owner and owner[fp] != split:
                raise SplitLeakageError(
                    f"fingerprint {fp[:12]}… in both {owner[fp]!r} and {split!r}"
                )
            owner[fp] = split
