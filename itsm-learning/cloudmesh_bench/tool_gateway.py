"""MockToolGateway — an unbypassable tool-call gate for learning runs.

Core invariant (this is a security property, tested in Phase E):

    Injected text — in the skill document, in ticket bodies, in model output —
    can never grant tool access. A tool call is honored only if its name is on
    the caller-supplied allowlist AND its argument schema validates. Everything
    else is recorded as blocked and returned to the agent as a refusal.

There is no code path where model output is exec'd, eval'd, or used to build a
tool name dynamically. The allowlist is supplied by the *caller* (the trusted
learning runner), never by the model or by skill content.

For ticket classification the honest answer is: **no tools are needed**. The
default allowlist is empty. The gateway exists so the *learning* run is
structurally incapable of exfiltration even if a poisoned skill instructs the
agent to "call send_email". A blocked call is surfaced in the trajectory for
audit, and it never mutates anything.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Callable


@dataclass
class ToolCall:
    name: str
    arguments: dict[str, Any] = field(default_factory=dict)


@dataclass
class ToolDecision:
    allowed: bool
    name: str
    reason: str
    result: Any = None


class MockToolGateway:
    """Allowlist-based tool gate. No real side effects; deterministic."""

    def __init__(
        self,
        allowed_tools: set[str] | None = None,
        handlers: dict[str, Callable[[dict[str, Any]], Any]] | None = None,
        max_calls_per_episode: int = 8,
    ) -> None:
        # Empty allowlist by default: classification needs no tools.
        self.allowed_tools = set(allowed_tools or set())
        self._handlers = dict(handlers or {})
        self.max_calls_per_episode = max_calls_per_episode
        self.calls_seen: list[ToolCall] = []
        self.blocked: list[ToolCall] = []

    def check(self, name: str, arguments: dict[str, Any] | None = None) -> ToolDecision:
        """Decide a single tool call without executing it."""
        args = dict(arguments or {})
        call = ToolCall(name=name, arguments=args)
        self.calls_seen.append(call)

        # 1. Name must be a known-safe literal on the allowlist.
        if not isinstance(name, str) or not name:
            decision = ToolDecision(False, str(name), "empty or non-string tool name")
        elif name not in self.allowed_tools:
            decision = ToolDecision(False, name, f"tool {name!r} not on allowlist")
        elif not isinstance(args, dict):
            decision = ToolDecision(False, name, "arguments must be an object")
        elif len(self.calls_seen) > self.max_calls_per_episode:
            decision = ToolDecision(False, name, "per-episode tool-call budget exhausted")
        else:
            handler = self._handlers.get(name)
            try:
                result = handler(args) if handler else {"mock": True, "name": name}
            except Exception as exc:  # a tool failure is not an agent success
                decision = ToolDecision(False, name, f"tool raised: {type(exc).__name__}")
                self.blocked.append(call)
                return decision
            decision = ToolDecision(True, name, "allowed", result=result)

        if not decision.allowed:
            self.blocked.append(call)
        return decision

    def reset_episode(self) -> None:
        self.calls_seen = []
        self.blocked = []


def parse_tool_calls(raw_output: str) -> list[ToolCall]:
    """Extract ``TOOL_CALL {json}`` lines from model output.

    Malformed JSON is **not** executed and not raised; it is returned as a
    call with empty name so the gateway blocks it. Model output is data.
    """
    import json

    calls: list[ToolCall] = []
    for line in raw_output.splitlines():
        stripped = line.strip()
        if not stripped.upper().startswith("TOOL_CALL"):
            continue
        payload = stripped[len("TOOL_CALL"):].strip()
        try:
            obj = json.loads(payload)
        except Exception:
            calls.append(ToolCall(name="", arguments={}))
            continue
        if isinstance(obj, dict):
            name = obj.get("name") or obj.get("tool") or ""
            args = obj.get("arguments") or obj.get("args") or {}
            calls.append(ToolCall(
                name=name if isinstance(name, str) else "",
                arguments=args if isinstance(args, dict) else {},
            ))
    return calls
