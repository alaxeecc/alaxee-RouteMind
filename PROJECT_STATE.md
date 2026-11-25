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
- Reviewed and scoped a minimal implementation path for the preferred-node feature (`docs/PREFERRED_NODE_MVP_REVIEW.md`): reuse the Mihomo per-node delay API instead of building probe transports; 2 tables; single-process stdlib CLI; no ML and no auto-switch in MVP-1.

## Next

1. Create a private GitHub repository named `Alaxee-RouteMind`.
2. Commit the initial documentation set.
3. Run a read-only environment diagnosis of the installed Clash Party / Mihomo Smart Core.
4. Confirm the exact local Controller API and data collection capabilities before implementing the adapter.
5. Environment findings recorded (merged config had only `MATCH,PROXY` — no domestic direct; v4 override adds CN-direct, Cloudflare-IP → CF-SITES smart group, health-check 300→900s; requires turning off Clash Party auto Smart override; VPS-A (IP blocked in China) revived via Cloudflare Tunnel — installed & self-check passed 2026-11-22, v5 applied, VPS-A-CF 397 ms from China; 优选入口 timed out → removed in v6; user reported "always VPS but VPS slow" → v7 removes all policy-priority & CF-SITES; v8→v9: IDM→下载加速 = fallback[VPS-轮流 (round-robin over own VPS), SMART-NEXUS] (user: manual VPS downloads fast, Smart slow) + GEOSITE geolocation-!cn rule, v9 rejected by user (fixed VPS preference) → v10 + download-speed helper `tools/helper/` (Go exe; measures real throughput of every node via probe listener 127.0.0.1:47890, steers IDM/video groups to the top 3, falls back to Smart; e2e-tested in sandbox, Windows pipe discovery untested — see ENV_FINDINGS §8.15), validated with real mihomo 1.19.34 -t: tools/vps/cf-tunnel-setup.sh + override v5; self-training LightGBM deprioritized because training labels are Smart's own formula weights — see ENV_FINDINGS §8) in `docs/ENV_FINDINGS.md` (Smart is in auto mode; 88-node pool: ~21 fast nodes at 51–105 ms, everything else 173 ms+, including ~18 Cloudflare-style Pages nodes; Clash Party's auto Smart override may redirect all group-targeted rules to the Smart group — confirmed mostly harmless for this config: no url-test groups and no direct/ad-block/AI groups, PROXY and MANUAL-SELECT already point to SMART-NEXUS). Priority override `overrides/smart-priority.js` (v2: also targets url-test/load-balance groups, since Clash Party converts them to smart only after user overrides run). User confirmed ~85 of 88 nodes are Cloudflare Workers/Pages; only ~3 non-CF nodes; node-selection upside is capped by shared CF limits (see ENV_FINDINGS §5).
6. Decide MVP-1 vs MVP-2 scope, then implement `routemind/` per `docs/PREFERRED_NODE_MVP_REVIEW.md`.

## Safety constraints

- Do not modify ALAXEE Start, Monitor, or Personal Intelligence repositories.
- Do not modify Clash Party / Mihomo user configuration during Phase 0.
- Do not trigger GitHub Actions as a required part of the initial work.
- Do not store subscription URLs, node credentials, Controller secrets, or raw user traffic logs in Git.
