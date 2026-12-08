# PROJECT_STATE

- Project: ALAXEE RouteMind
- Updated: 2026-12-08
- Stage: Phase 0 & Phase 1 (Tier A) implemented + Tier B bypass generator ready (read-only verified)
- Current goal: Establish a personal adaptive network measurement and routing system for Mihomo-compatible environments.
- Current baseline target: Windows 11 + Clash Party 2.0.4+ + Mihomo-compatible Smart Core.
- Repository: `alaxeecc/alaxee-RouteMind` (private)
- Working branch: `arena/bbd4fde8-alaxee-routemind` (branched from `main` @ `fd18e79`)

## Completed

- Selected project name: ALAXEE RouteMind and initialized private repository `alaxeecc/alaxee-RouteMind`.
- Drafted README, project proposal, architecture/data design, and phased roadmap.
- Completed source-level verification of `mihomo-party-org/clash-party` (`smart_core`) and `vernesong/mihomo` (`component/smart`, `hub/route`, `listener/inbound`), documenting 5 core architectural decisions in `docs/ADR.md`:
  - **ADR-001**: Dual-mode local Controller transport (Windows Named Pipe `\\.\pipe\MihomoParty\*` auto-discovery + Loopback HTTP/Unix socket fallback).
  - **ADR-002**: Three-tier zero-interference probing architecture (Tier A passive `/connections` + `/proxies/{name}/delay`; Tier B opt-in loopback `SpecialProxy` listener `__routemind_probe`; Tier C guarded selector routing).
  - **ADR-003**: Dual-layer HMAC node identity (`exact_id` + `lineage_id`) resilient to dynamic subscription multiplier/quota suffix changes.
  - **ADR-004**: Anonymous local `network_context_id` + `DIRECT` baseline isolation.
  - **ADR-005**: Python 3.11+ zero-external-dependency core foundation with optional `httpx` and `lightgbm` layers.
- Added strict security `.gitignore` preventing SQLite DBs, secrets, diagnostics, models, and raw logs from entering Git.
- Added zero-install root launcher `routemind.py` (works out-of-the-box on Windows Python 3.11–3.14+ without `PYTHONPATH`) and hardened Win32 `CreateFileW`/`ReadFile`/`WriteFile` Named Pipe transport.
- Implemented Phase 0 & Phase 1 (`src/routemind/`):
  - `identity.py`: Dual-layer anonymous node identity & path redaction.
  - `mihomo.py`: Dual-mode read-only Controller client + `/proxies/{name}/delay` probe.
  - `store.py`: SQLite WAL observation database, migrations, retention purge, and node summary queries.
  - `diagnose.py`: Strictly read-only Phase 0 environment diagnosis.
  - `scheduler.py`: Phase 1 Tier A bounded-concurrency probe scheduler, `DIRECT` local-degradation guard, cooldown/backoff, and deduplicated passive `/connections` rate telemetry.
  - `bypass_template.py`: Phase 2 Tier B opt-in, idempotent Clash Party loopback listener override generator.
  - Verified with 10 unit/integration tests (`tests/test_foundation.py`, `tests/test_scheduler_and_bypass.py`).

## Next

1. Pull branch `arena/bbd4fde8-alaxee-routemind` on the Windows 11 + Clash Party host and run `python routemind.py diagnose --output reports/phase0_baseline.json` and `python routemind.py sample --cycles 1`.
2. Implement Phase 2 segmented HTTPS/TTFB/Throughput probe runner over the Tier B loopback listener (`127.0.0.1:17890`) and deterministic Scenario Ranker (`web` / `video` / `download` / `general`).
3. Implement Phase 3 Shadow Evaluation engine comparing RouteMind rankings against Smart Core live choices and weights.

## Safety constraints

- Do not modify ALAXEE Start, Monitor, or Personal Intelligence repositories.
- Do not modify Clash Party / Mihomo user configuration during Phase 0 / Phase 1 Tier A.
- Do not trigger GitHub Actions as a required part of the initial work.
- Do not store subscription URLs, node credentials, Controller secrets, or raw user traffic logs in Git.
