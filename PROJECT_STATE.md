# PROJECT_STATE

- Project: ALAXEE RouteMind
- Updated: 2026-11-22
- Stage: Project initiation / proposal drafted
- Current goal: Establish a personal adaptive network measurement and routing system for Mihomo-compatible environments.
- Current baseline target: Windows 11 + Clash Party 2.0.4 + Mihomo-compatible core.
- Repository: Not yet created on GitHub (creation blocked by current tool access; see handoff note outside this file).
- Branch / SHA: Not applicable; no remote repository exists yet.

## Completed

- Selected project name: ALAXEE RouteMind.
- Drafted README, project proposal, architecture/data design, and phased roadmap.
- Defined read-only-first integration, scenario-aware measurement, local-first data storage, shadow evaluation, and guarded route control.

## Next

1. Create a private GitHub repository named `Alaxee-RouteMind`.
2. Commit the initial documentation set.
3. Run a read-only environment diagnosis of the installed Clash Party / Mihomo Smart Core.
4. Confirm the exact local Controller API and data collection capabilities before implementing the adapter.

## Safety constraints

- Do not modify ALAXEE Start, Monitor, or Personal Intelligence repositories.
- Do not modify Clash Party / Mihomo user configuration during Phase 0.
- Do not trigger GitHub Actions as a required part of the initial work.
- Do not store subscription URLs, node credentials, Controller secrets, or raw user traffic logs in Git.
