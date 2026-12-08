"""Dual-layer anonymous node identity & network context hashing (ADR-003, ADR-004).

Security guarantees:
- Raw proxy names, subscription metadata, local usernames, and gateway details
  are never exported when generating anonymized IDs.
- `exact_id` uniquely binds `(proxy_type, raw_name)` under a local secret salt.
- `lineage_id` normalizes volatile billing/status suffixes (e.g. `1.5x`, `倍率:2`,
  remaining traffic counters) so historical priors survive minor subscription updates.
"""

from __future__ import annotations

import hashlib
import hmac
import os
import re
import secrets
from dataclasses import dataclass
from pathlib import Path

# Volatile tokens frequently injected/mutated by proxy subscription providers:
# - Multiplier tags: `[1.5x]`, `(0.5X)`, `| 2.0倍`, `倍率:1.2`, `x1.5`
# - Remaining quota / expiry hints: `剩余: 120GB`, `到期: 2027-01-01`
_BRACKET_MULTIPLIER_RE = re.compile(
    r"[\[\(\{【（]\s*(?:倍率\s*[:：]?\s*)?\d+(?:\.\d+)?\s*(?:[xX倍])\s*[\]\)\}】）]"
)
_INLINE_MULTIPLIER_RE = re.compile(
    r"(?:(?:^|[\s|\-丨/·•])(?:倍率\s*[:：]?\s*\d+(?:\.\d+)?|\d+(?:\.\d+)?\s*[xX倍]|x\d+(?:\.\d+)?))(?=$|[\s|\-丨/·•])"
)
_QUOTA_OR_EXPIRY_RE = re.compile(
    r"[\[\(\{【（]?\s*(?:剩余|流量|到期|过期|重置)(?:时间|流量)?\s*[:：]?\s*[0-9A-Za-z.\-/:%]+[\]\)\}】）]?"
)
_SEPARATOR_CLEANUP_RE = re.compile(r"(?:\s*[|丨/·•]\s*|\s+\-\s+|\s+)+")


def normalize_proxy_name(raw_name: str) -> str:
    """Produce a deterministic canonical name stripped of volatile billing/quota suffixes.

    Preserves region, line class (e.g. IEPL/IPLC/BGP/GIA), provider index, and protocol hints.
    """
    cleaned = raw_name.strip()
    if not cleaned:
        return ""

    cleaned = _BRACKET_MULTIPLIER_RE.sub(" ", cleaned)
    cleaned = _QUOTA_OR_EXPIRY_RE.sub(" ", cleaned)
    cleaned = _INLINE_MULTIPLIER_RE.sub(" ", cleaned)
    cleaned = _SEPARATOR_CLEANUP_RE.sub(" ", cleaned).strip().lower()

    # Fallback if the entire name consisted only of stripped tokens
    if not cleaned:
        return raw_name.strip().lower()
    return cleaned


@dataclass(frozen=True, slots=True)
class NodeIdentity:
    """Dual-layer anonymous node identifier."""

    exact_id: str
    lineage_id: str
    proxy_type: str


class LocalSaltManager:
    """Loads or generates a 32-byte local secret salt stored outside Git."""

    def __init__(self, salt_bytes: bytes) -> None:
        if len(salt_bytes) < 16:
            raise ValueError("Salt must be at least 16 bytes for HMAC security.")
        self._salt = salt_bytes

    @classmethod
    def ephemeral(cls) -> LocalSaltManager:
        """Create an in-memory ephemeral salt (used for stateless read-only diagnosis)."""
        return cls(secrets.token_bytes(32))

    @classmethod
    def from_file(cls, path: Path) -> LocalSaltManager:
        """Load persistent local salt from `path`, creating it with 0600 permissions if absent."""
        if path.exists():
            raw = bytes.fromhex(path.read_text(encoding="utf-8").strip())
            return cls(raw)

        path.parent.mkdir(parents=True, exist_ok=True)
        salt = secrets.token_bytes(32)
        fd = os.open(str(path), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as handle:
                handle.write(salt.hex() + "\n")
        except Exception:
            if path.exists():
                path.unlink(missing_ok=True)
            raise
        return cls(salt)

    def hmac_id(self, namespace: str, payload: str, length: int = 24) -> str:
        """Compute a prefixed, truncated HMAC-SHA256 hex digest."""
        mac = hmac.new(
            self._salt,
            f"{namespace}\x00{payload}".encode("utf-8"),
            hashlib.sha256,
        ).hexdigest()
        return f"{namespace}_{mac[:length]}"

    def identify_node(self, proxy_type: str, raw_name: str) -> NodeIdentity:
        """Build exact and lineage anonymous IDs for a Mihomo proxy node."""
        norm_type = (proxy_type or "unknown").strip().lower()
        if raw_name.upper() in {"DIRECT", "REJECT", "REJECT-DROP", "PASS"}:
            builtin = raw_name.upper()
            return NodeIdentity(
                exact_id=f"builtin_{builtin.lower()}",
                lineage_id=f"builtin_{builtin.lower()}",
                proxy_type=norm_type,
            )

        exact_payload = f"{norm_type}\x00{raw_name.strip()}"
        canonical = normalize_proxy_name(raw_name)
        lineage_payload = f"{norm_type}\x00{canonical}"

        return NodeIdentity(
            exact_id=self.hmac_id("nd", exact_payload),
            lineage_id=self.hmac_id("ln", lineage_payload),
            proxy_type=norm_type,
        )

    def identify_network_context(
        self,
        *,
        egress_hint: str,
        mihomo_mode: str,
        tun_enabled: bool,
    ) -> str:
        """Generate an anonymous fingerprint for the current local network environment."""
        payload = f"{egress_hint.strip().lower()}|{mihomo_mode.strip().lower()}|tun={int(tun_enabled)}"
        return self.hmac_id("ctx", payload, length=16)


def redact_sensitive_path(raw_path: str) -> str:
    """Redact OS usernames, session identifiers, and PIDs from IPC/file paths."""
    if not raw_path:
        return ""
    text = raw_path
    # Redact Windows Named Pipe user/session suffix: mihomo-admin-User-1234 -> mihomo-admin-<REDACTED>
    text = re.sub(
        r"(mihomo-(?:admin|user)-)[^\\/]+",
        r"\1<REDACTED>",
        text,
        flags=re.IGNORECASE,
    )
    # Redact Unix socket uid/pid: mihomo-party-1000-1234.sock -> mihomo-party-<REDACTED>.sock
    text = re.sub(r"(mihomo-party-)[^/\\]+(\.sock)", r"\1<REDACTED>\2", text)
    # Redact Windows Users home folder
    text = re.sub(r"([A-Za-z]:\\Users\\)[^\\]+", r"\1<USER>", text, flags=re.IGNORECASE)
    # Redact POSIX home folder
    text = re.sub(r"(/home/|/Users/)[^/]+", r"\1<USER>", text)
    return text
