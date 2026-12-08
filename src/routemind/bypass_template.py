"""Tier B Bypass Override Script Generator for Clash Party / Mihomo (ADR-002).

Generates a clean, idempotent, human-auditable JavaScript override script that adds:
1. A hidden Selector group `__routemind_probe` containing all leaf proxies + `DIRECT`.
2. A loopback-only `mixed` listener (`127.0.0.1:<port>`) bound via `proxy: "__routemind_probe"`
   (`SpecialProxy` in Mihomo `tunnel.go`), which short-circuits all user rules and Smart Groups.

Safety guarantees:
- Does NOT automatically modify Clash Party files; outputs script text for explicit user opt-in.
- Binds strictly to `127.0.0.1` (never `0.0.0.0` or LAN).
- Never alters user rules, subscriptions, DNS, TUN, or existing Smart Groups.
"""

from __future__ import annotations

DEFAULT_PROBE_GROUP_NAME = "__routemind_probe"
DEFAULT_PROBE_LISTENER_NAME = "routemind-probe-in"
DEFAULT_PROBE_LOOPBACK_PORT = 17890


def generate_clash_party_bypass_js(
    *,
    listen_port: int = DEFAULT_PROBE_LOOPBACK_PORT,
    probe_group_name: str = DEFAULT_PROBE_GROUP_NAME,
    listener_name: str = DEFAULT_PROBE_LISTENER_NAME,
) -> str:
    """Return an idempotent Clash Party JavaScript override script for Tier B probing."""
    if not (1024 <= listen_port <= 65535):
        raise ValueError(f"listen_port must be an unprivileged TCP port (1024..65535): {listen_port}")
    if not probe_group_name or '"' in probe_group_name or "\\" in probe_group_name:
        raise ValueError(f"Invalid probe_group_name: {probe_group_name!r}")
    if not listener_name or '"' in listener_name or "\\" in listener_name:
        raise ValueError(f"Invalid listener_name: {listener_name!r}")

    return f"""// ============================================================================
// ALAXEE RouteMind — Tier B Loopback Probe Bypass Override (Opt-In, Idempotent)
// ============================================================================
// Purpose (ADR-002):
//   1. Creates a hidden Selector group "{probe_group_name}" with DIRECT + leaf nodes.
//   2. Mounts a loopback-only listener "127.0.0.1:{listen_port}" pinned via `proxy`
//      (Mihomo SpecialProxy) so active TTFB/Throughput probes NEVER touch your
//      production Smart Group, rules, or daily browsing traffic.
// To Roll Back:
//   Simply disable or delete this override item in Clash Party -> Overrides.
// ============================================================================

function main(config) {{
  if (!config || typeof config !== "object") {{
    return config;
  }}

  const PROBE_GROUP = "{probe_group_name}";
  const LISTENER_NAME = "{listener_name}";
  const LOOPBACK_PORT = {listen_port};

  // Collect leaf proxy names defined directly in config.proxies
  const leafNames = ["DIRECT"];
  if (Array.isArray(config.proxies)) {{
    for (const p of config.proxies) {{
      if (p && typeof p.name === "string" && p.name.trim() !== "") {{
        leafNames.push(p.name);
      }}
    }}
  }}

  // Collect proxy-provider names if subscription uses proxy-providers
  const providerNames =
    config["proxy-providers"] && typeof config["proxy-providers"] === "object"
      ? Object.keys(config["proxy-providers"])
      : [];

  if (!Array.isArray(config["proxy-groups"])) {{
    config["proxy-groups"] = [];
  }}

  const groupDef = {{
    name: PROBE_GROUP,
    type: "selector",
    hidden: true,
    proxies: leafNames,
    ...(providerNames.length > 0 ? {{ use: providerNames }} : {{}}),
  }};

  const existingGroupIdx = config["proxy-groups"].findIndex(
    (g) => g && g.name === PROBE_GROUP
  );
  if (existingGroupIdx >= 0) {{
    config["proxy-groups"][existingGroupIdx] = groupDef;
  }} else {{
    config["proxy-groups"].push(groupDef);
  }}

  if (!Array.isArray(config.listeners)) {{
    config.listeners = [];
  }}

  const listenerDef = {{
    name: LISTENER_NAME,
    type: "mixed",
    listen: "127.0.0.1",
    port: LOOPBACK_PORT,
    udp: false,
    proxy: PROBE_GROUP,
  }};

  const existingListenerIdx = config.listeners.findIndex(
    (l) => l && l.name === LISTENER_NAME
  );
  if (existingListenerIdx >= 0) {{
    config.listeners[existingListenerIdx] = listenerDef;
  }} else {{
    config.listeners.push(listenerDef);
  }}

  return config;
}}
"""
