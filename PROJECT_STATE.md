# PROJECT_STATE

- Project: ALAXEE RouteMind
- Updated: 2026-12-08
- Stage: Project initiation / proposal drafted (documentation review completed)
- Current goal: Establish a personal adaptive network measurement and routing system for Mihomo-compatible environments.
- Current baseline target: Windows 11 + Clash Party 2.0.4 + Mihomo-compatible core.
- Repository: `alaxeecc/alaxee-RouteMind` on GitHub (private, default branch `main`).
- Branch / SHA: working branch `arena/8ed5f167-alaxee-routemind`, based on `main` @ `fd18e79`.

## Completed

- Selected project name: ALAXEE RouteMind.
- Drafted README, project proposal, architecture/data design, and phased roadmap.
- Defined read-only-first integration, scenario-aware measurement, local-first data storage, shadow evaluation, and guarded route control.
- Created the private GitHub repository and committed the initial documentation set (`fd18e79`).
- Completed a full documentation/repository review (2026-12-08): fixed the throughput unit definition in ARCHITECTURE.md, added `.gitignore` enforcing the no-secrets / no-runtime-data rules, and refreshed this checkpoint.

## Next

1. Run a read-only environment diagnosis of the installed Clash Party / Mihomo Smart Core.
2. Confirm the exact local Controller API and data collection capabilities before implementing the adapter.
3. Decide the probe traffic path: how probes route through a specific node without touching live proxy groups (per-proxy delay API vs. dedicated test selector group vs. passive observation from `/connections`); record it as an architecture decision.
4. Decide the implementation language/runtime and repository layout.

## Safety constraints

- Do not modify ALAXEE Start, Monitor, or Personal Intelligence repositories.
- Do not modify Clash Party / Mihomo user configuration during Phase 0.
- Do not trigger GitHub Actions as a required part of the initial work.
- Do not store subscription URLs, node credentials, Controller secrets, or raw user traffic logs in Git.
