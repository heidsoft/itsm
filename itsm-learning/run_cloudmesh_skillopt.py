"""Register CloudMesh ticket classification as an upstream SkillOpt env.

Usage:
    python run_cloudmesh_skillopt.py --config configs/cloudmesh_ticket.yaml \
        --cfg-options train.num_epochs=1 train.limit=2 model.openai_compatible_base_url=http://127.0.0.1:11434/v1

This does NOT modify upstream SkillOpt source. It registers a
``CloudMeshSkillOptEnv`` (subclass of ``CloudMeshEnvAdapter``) into upstream
``scripts.train._ENV_REGISTRY`` under ``"cloudmesh_ticket"`` and then invokes
upstream ``scripts.train.main()`` unchanged.

Model target: upstream ``model.backend=openai_compatible`` (e.g. local Ollama).
My rollout's target model uses the SAME local endpoint so target + optimizer
share the host model. (No fabrication; real upstream training still requires
compute + a capable model — see docs/testing/skillopt-poc-report.md.)
"""

from __future__ import annotations

import json
import os
import sys
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)                       # cloudmesh_bench
sys.path.insert(0, os.environ.get("SKILLOPT_UPSTREAM", ""))  # upstream clone root

from cloudmesh_bench.adapter import CloudMeshEnvAdapter          # noqa: E402
from cloudmesh_bench.dataloader import CloudMeshSplitDataLoader  # noqa: E402
from cloudmesh_bench.schema import TicketItem                     # noqa: E402
from cloudmesh_bench.rollout import ModelReply                    # noqa: E402


def _load_items(data_path: str, split_dir: str) -> list[TicketItem]:
    if split_dir and os.path.isdir(split_dir):
        items: list[TicketItem] = []
        for split in ("train", "val", "test"):
            fp = os.path.join(split_dir, split, "items.json")
            if os.path.exists(fp):
                for r in json.load(open(fp, encoding="utf-8")):
                    items.append(TicketItem.from_mapping(r, default_split=split))
        return items
    if data_path and os.path.exists(data_path):
        rows = json.load(open(data_path, encoding="utf-8"))
        return [TicketItem.from_mapping(r, default_split=r.get("split", "train")) for r in rows]
    raise FileNotFoundError(f"no dataset at data_path={data_path!r} or split_dir={split_dir!r}")


class CloudMeshSkillOptEnv(CloudMeshEnvAdapter):
    """Upstream-instantiable variant. __init__ kwargs come from YAML cfg."""

    def __init__(
        self,
        split_dir: str = "",
        data_path: str = "",
        ollama_model: str = "qwen2.5-0.5b-local:latest",
        openai_compatible_base_url: str = "http://127.0.0.1:11434/v1",
        openai_compatible_api_key: str = "ollama",
        max_completion_tokens: int = 16,
        tenant_id: int | None = None,
        allowed_tools: list[str] | None = None,
        **_ignored: object,
    ) -> None:
        self._base_url = (os.environ.get("OPENAI_COMPATIBLE_BASE_URL") or openai_compatible_base_url).rstrip("/")
        # key from env preferred; never logged; not written to files
        self._api_key = os.environ.get("OPENAI_COMPATIBLE_API_KEY") or openai_compatible_api_key or "ollama"
        self._model = os.environ.get("OPENAI_COMPATIBLE_MODEL") or ollama_model
        self._max_tokens = max_completion_tokens

        items = _load_items(data_path, split_dir)
        loader = CloudMeshSplitDataLoader(items, tenant_id=tenant_id)

        def model_fn(messages):  # real local model call; no secrets logged
            body = json.dumps({
                "model": self._model, "messages": messages,
                "max_tokens": self._max_tokens, "temperature": 0, "stream": False,
            }).encode()
            req = urllib.request.Request(
                f"{self._base_url}/chat/completions", data=body,
                headers={"Content-Type": "application/json", "Authorization": f"Bearer {self._api_key}"},
            )
            req_headers = req.headers
            with urllib.request.urlopen(req, timeout=300) as r:
                d = json.load(r)
            u = d.get("usage", {})
            return ModelReply(text=d["choices"][0]["message"]["content"], token_cost=u.get("total_tokens") or 0)

        super().__init__(loader, model_fn, allowed_tools=set(allowed_tools or []), tenant_id=tenant_id)


def _accepted_keys(cls) -> set[str]:
    import inspect
    return set(inspect.signature(cls.__init__).parameters) - {"self"}


def main() -> int:
    import scripts.train as train  # upstream

    train._register_builtins()
    train._ENV_REGISTRY["cloudmesh_ticket"] = CloudMeshSkillOptEnv
    # force my adapter regardless of registry re-population / env aliasing
    _orig_get_adapter = train.get_adapter
    def _get_adapter(cfg, _orig=_orig_get_adapter):
        if str(cfg.get("env") or cfg.get("train_env") or "").lower() in ("cloudmesh_ticket", "cloudmesh", ""):
            return CloudMeshSkillOptEnv(**{k: v for k, v in cfg.items() if k in _accepted_keys(CloudMeshSkillOptEnv)})
        return _orig(cfg)
    train.get_adapter = _get_adapter
    train.main()  # upstream, unchanged
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
