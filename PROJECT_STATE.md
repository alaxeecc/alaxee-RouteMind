# PROJECT_STATE

- Project: ALAXEE RouteMind
- Updated: 2026-12-08
- Stage: Phase 1 initial implementation (Windows version, node count, single and repeated delay validated; failure-mode tests pending)
- Current goal: Complete and validate the Phase 1 read-only desktop preview and its privacy-preserving observations.
- Current baseline target: Windows 11 + Clash Party 2.0.5 + Mihomo-compatible core.
- Implementation stack: Python 3.12+ (`uv`), Windows local app; API transport under evaluation (ADR-002).
- Repository: `alaxeecc/alaxee-RouteMind` on GitHub (private, default branch `main`).
- Branch / SHA: working branch `arena/8ed5f167-alaxee-routemind`, based on `main` @ `fd18e79`.

## Completed

- Selected project name: ALAXEE RouteMind.
- Drafted README, project proposal, architecture/data design, and phased roadmap.
- Defined read-only-first integration, scenario-aware measurement, local-first data storage, shadow evaluation, and guarded route control.
- Created the private GitHub repository and committed the initial documentation set (`fd18e79`).
- Completed a full documentation/repository review (2026-12-08).
- Accepted ADR-001 (probe channel: per-proxy delay API + dedicated test selector group + passive `/connections`) and ADR-002 (Python 3.12+, runtime shape, repo layout).
- Prepared the read-only environment diagnosis checklist (`docs/ENV_DIAGNOSIS_CHECKLIST.md`) and synced all decisions into README / ARCHITECTURE / ROADMAP.

- Phase 0: Windows named pipe GET /version and /proxies succeeded; one Vless delay probe succeeded. TCP controller setting did not persist; transport decision needs reassessment.

- ADR-003 records the target of one RouteMind decision authority per controlled group, with evidence-based staged migration rather than indefinite dependence on the existing helper.

- Phase 1 initial GET-only named-pipe client, manual L1 CLI, and opt-in pseudonymous SQLite probe summaries implemented; Windows version, node count and a single delay validated; manual bounded repeat sampling validated on Windows (3 successful measurements); local per-node stats validated against one saved default-target run on Windows; multi-target persistence implemented but Windows validation pending; bounded multi-target measurement, manual cross-target checks, target-separated local history and storage, one-shot privacy-minimized connection overview, environment self-test, traffic-aware preflight, desktop preview, Windows build script and cooperative per-session active-probe guard implemented; new features and Windows build validation pending; Windows basic persistence verified; failure-mode, retention and locked installation verification pending. See `docs/PHASE1-PLAN.md`.

## Next

1. Validate locked dependency installation and pipe failure modes on Windows; the version, node count and one delay query have succeeded.
2. Evaluate pipe identity and security boundaries; continue remaining Phase 0 assumptions before any write-capable functionality.
3. Decide the license before any external exposure or contribution.

## Safety constraints

- Do not modify ALAXEE Start, Monitor, or Personal Intelligence repositories.
- Do not modify Clash Party / Mihomo user configuration during Phase 0.
- CI is optional for local development; Windows CI runs automatically on branch pushes and pull requests.
- Do not store subscription URLs, node credentials, Controller secrets, or raw user traffic logs in Git.

## Windows CI update

- GitHub Actions run 48171272174 at commit `ec38e8a` passed on hosted Windows with Python 3.12 and 3.13, including actual cross-process mutex and local named-pipe round-trip tests. The Python 3.12 job also built the PyInstaller folder and confirmed its executable exists. The artifact was not run, uploaded, or retained as a deliverable.
- This does not validate the GUI visually, the actual Clash Party/Mihomo Smart pipe, real traffic, or behavior on the user's Windows PC. Those remain pending.
- GitHub Actions run 48171791398 at `2151951` also passed native Windows pipe-stall cancellation and hidden Tk startup/close on Python 3.12 and 3.13. The 3.12 packaged executable opened its expected window and closed normally on the CI runner without connecting to the core. No visual layout or real user environment was validated; no executable was uploaded.
- GitHub Actions run 48172649664 at `b4fccad` passed a Windows end-to-end CLI single-sample and SQLite save/read test using an isolated fake named-pipe controller (Python 3.12 and 3.13). It used fabricated counters and delay values and did not reach the actual network or user's core.
- GitHub Actions run 48173619665 at `2f0ef95` passed Windows fake-controller checks for busy traffic, changed candidate type, and traffic becoming busy mid-run. In these simulated cases the CLI stopped and did not create a sample database; real traffic thresholds and actual core compatibility remain unverified.
- GitHub Actions run 48174236534 at `6dcc1da` passed a real-Tk button workflow using mocked controller/measurements and a temporary SQLite database on Windows with Python 3.12 and 3.13. The window was hidden; no visual or real-core validation was performed.
- GitHub Actions run 48175512947 at `c0d2117` passed on Windows 3.12/3.13 with real Tk long-output scroll and read-only tests; packaged app startup/close also passed. The window remained hidden in the UI test, so appearance, DPI scaling and the user's real environment still need manual verification.
- GitHub Actions run 48176329193 at `376e004` passed Windows 3.12/3.13 tests and packaged startup. New unsaved-result confirmation and selection restoration paths are exercised with fake Tk dialogs; real user interaction remains pending.
