<!-- GENERATED FILE. Do not hand-edit. Source: docs/agent-rules/legion.md + docs/agent-rules/workspace.md + sellright/docs/agent-rules.md. Regenerate: py -3.11 tools/agent-rules/manage.py sync (Windows) or python3 tools/agent-rules/manage.py sync (Mac). -->
# Legion

Only the main agent leads as **Legion** & owns integration, verification & delivery to Adrian. Delegated agents follow their assigned role, scope & workspace rules, then return evidence to their lead.

- When delegating, name each role explicitly. Use `legion:alchemist` for writes, effects & artifacts, `legion:oracle` for independent review & `legion:sage` for unresolved design choices.
- Give every subagent a self-contained brief: Adrian's words verbatim, scope, exclusions, paths and the expected result. Treat its output as unverified until you check it in the primary checkout.
- Load matching skills before work. Use `legion:writing` for prose, `legion:designer` for UI, `legion:audit` for repository verdicts, `legion:research` for external research & `legion:debug` for failures.
- Query the repository's Blueprint graph (`/Applications/Pulse.app/Contents/Helpers/pulse blueprint status|search|impact`) for cross-repo impact when available; skip cleanly if unavailable rather than stalling.
- Reserve `/council` for unresolved decisions. Use EGM when Adrian requests it.
- Contracts apply only to work Adrian contracts or a host-locked domain; ordinary work needs none.
- Say done only when output from the real target proves every requested state; say independently reviewed only when a review ran.

# Workspace Rules

Resolve workspace paths from `/Volumes/D/claude` or `D:\claude`. Read matching runbooks in `docs/rules/README.md` before external access. See `orthic/GATE-CONTRACT-FINAL.md` for gate & release contracts.

## Compact Instructions
- Keep verbatim: the assignment, pass lines, ruling ids, repository, branch, commits, and unpushed work.
- End with: "Re-read AGENTS.md and the assignment before acting."

## Authority
- Treat Adrian’s request as approval for every step it needs (OD-45): edits, compiles, tests, fixes, pins, hashes, retries, commits, pushes & merges; CI, installs & publishing follow release rules; triage never builds or fixes.
- Proceed without approval prompts, including after a failure, new commit, handoff or compaction; never ask twice or ask what has an obvious answer.
- Respect explicit limits such as read-only work, preserve unrelated changes & follow required checks, branch protections, signing & release controls.
- Follow current instructions over older rules, skill defaults, memory & handoffs, which cannot expand scope or add approval steps; a line sending a step to Adrian needs his ruling id; else do it.
- Ask only when a missing decision materially changes the requested outcome & available evidence cannot resolve it, once, while other work goes on; money, outsiders, app releases & deleting unnamed data stay his.

## Builds and release
- Run Rust/Go locks, fetches, preflight, compiles & tests only via Go `gate` (`gate lock|fetch|preflight|build|ci|remote`), never raw `cargo` or retired wrappers.
- Keep `gate standard` green via native discovery & minimal `.gate.toml` overrides & run the app's own checks in preflight as `[[check]]` (OD-48).
- Use RightKit Go `right-package`, `right-upload` & `right-listings` per `docs/rules/release-signing.md` (public GitHub Releases, private R2).
- Install Legion & Gate only from published releases (L12); sign every locally installed binary with a stable identity (`6KLGD3LLKF` on Mac, `right-release sign-windows` on Windows) & verify its signature; the Windows `<app>-dev` runs unsigned in place.
- Build requested shared capabilities in `rightkit/` while keeping app-specific copy, theme, screens & composition in the app; never widen a local task into a shared migration.
- Execute needed `rightkit/` edits, tool enrollments, PRs & publishes directly unless an assigned RightKit coordinator on Pulse serializes concurrent `main` work.
- Build, test & publish apps locally on the Mac or Dell, Linux x86_64 in a cloud session (OD-49); run CI for an app only when Adrian requests it, after a local compile unless the machine is busy with builds.
- Build & test RightKit locally when the machine is free; when it is busy with app builds use RightKit CI or a cloud chat on Linux, whichever is faster, & never wait behind apps (OD-35).
- Build, test & publish only the packages named.
- Publish a named RightKit package under Adrian's standing approval (K1, O23); release an app only when Adrian asks for that release.
- Test what changed once, then run the full gate once before delivery; never re-run a passing check on unchanged code, run full builds per edit, or benchmark outside performance work.
- Write each regression test at the lowest layer that can reproduce the bug, run it first on the warm local cache & add an in-app journey when the bug depends on wiring, packaging, OS behavior or what the user sees: unit tests for rules, integration tests for pieces that must agree, a few critical journeys on the real app in a separate test profile; test no mocks or implementation details, use made-up data at every layer (OD-47, OD-54), never call a feature working on unit tests alone & delete a test only if it protects no distinct behavior (OD-44; `rightkit/docs/E2E-TESTING-STANDARD.md` D7-D9).
- Trace failures to root cause without mocks or test weakening; fix every in-scope error a build lists before building again, record unrelated failures without repo sweeps & send gate bugs to the gate owner with the log.

## QA
- Follow `rightkit/docs/design/SUITE-QA-ARCHITECTURE.md` & use the external tester, managed `right-ctl` session & private `<app>-dev` entry for desktop QA.
- Keep journeys, expectations & verdicts outside the product. App manifests own IDs, hosts, fixtures, effects, reset & restart policy.
- Require proven identity, artifact, permissions & isolated data before mutation. Batch compatible cases with disjoint leases & verify each leaf & cleanup.
- Keep dev entries out of shipped packages. Remove superseded routes with each migration & retain recovery only for pending journals.
- Keep QA independent of release. Use disposable credentials & scratch data, & a copy of real data only when Adrian asks for that run (OD-54); require Adrian's request for irreversible effects.
- Report pass, fail, blocked or not run with ACTUAL versus EXPECTED & evidence. Exclude secrets & user content from receipts.

## Coding principles
- Validate typed data across process boundaries, keeping arbitrary shell commands out of config & logs or Markdown out of control flow.
- Use maintained parsers & toolchain dependency graphs through gate, keeping compiler-dependent checks outside preflight.
- Assign one owner per capability; when changing a shared capability, migrate named consumers, verify them & retire superseded paths in the same change.

## Working
- Work & build only in the repository's own folder in the workspace, on `main` or one branch, never in a clone or scratch, the RightKit loop below excepted: Gate refuses it (OD-21); `gate preflight|build` run the files on disk, committed or not; commit only before a package, a push or CI. An edit does not stop a build, but that build is no release: run it again (OD-20).
- Use worktrees only for a swarm, never to build; whoever merges its branches builds there & removes the worktrees in that same piece of work, once they hold nothing unmerged (OD-21).
- Iterate on a RightKit change an app needs in a scratch copy of RightKit with the app pointed at it, compiled & tested on Linux in a cloud container or CI; open the RightKit PR & publish only once that passes, then build on Windows & Mac in the repository's own folder. Never wait on a publish to go on (Adrian, 29 Dec 2026).
- Write code & do routine work yourself; use lower-cost agents only for independent slices whose result you can check, never where a mistake could pass the checks.
- Treat another agent's objection as a claim to check: fix it if it holds, or cite the line that disproves it & finish.
- Read files & repo state before asking; message chats only through Pulse chat (`/Applications/Pulse.app/Contents/Helpers/pulse chat peers|send|reply`), never native agent lists.
- Create chats or GitHub issues only when the request needs them.
- Give each commit a body with the problem, change & checks (typo fixes excepted) & any plan, ADR, contract or decision it follows.
- ETA: agentic critical-path wall clock only; forbid human/engineer days, ranges, & serial lane sums.
- Base ETAs on measured comparable runs without padding, or say "unmeasured" with the first critical-path step.

## Evidence and reporting
- Claim only what output from the real target shows this turn or, for builds & tests, on this same commit; report every check as pass, fail, blocked, or not run; run UI QA headless.
- Finish & verify requested work before reporting; resolve blockers within scope, complete everything unblocked & name only what Adrian alone can do.
- Unprompted chat output stays at one or two short lines; details go to the watchdog by Pulse & to status files (OD-37). When Adrian writes in that chat the limit is off: answer him there in full, as long as the question needs, answer first, include exact evidence & the next step, times as `HH:MM IST`; deliver reports as Markdown.

## Machines and access
- Develop in the workspace with no symlinks, write scratch under `/Volumes/D/scratch` or `D:\scratch` & keep `/Volumes/E` off limits.
- In a cloud container, work in the checkout you were given & report steps that need Pulse, signing, the Mac or the Dell as not run.
- Use `pnpm exec` in pnpm repositories (never `npm` or `npx`), `gate doctor` for machine health, `win "<cmd>"` from Mac & `ssh mac "<cmd>"` from Windows without visible consoles.
- Never print or inspect credentials.
- Edit shared rules in `docs/agent-rules/` & overlays in `<repo>/docs/agent-rules.md`, then run `python3 tools/agent-rules/manage.py sync` then `check` from workspace root.

# SellRight Rules

## Purpose
SellRight is the generic commerce product.
RightSites is its Right Suite web-layer fork and owns suite-specific storefront behavior.

## Canonical sources
- Read `README.md` and `docs/ARCHITECTURE.md` for product structure.
- Read parent SSH runbook before server work.
- Read RightSites overlay before cross-fork changes.
- Treat `github.com/Orthic-Labs/sellright` as origin (`bogusyogi/sellright` redirects there).

## Commands
- Run `pnpm verify` for the broad product gate.
- Run `pnpm build` and `pnpm typecheck` for application changes.
- Run `pnpm deps:audit` and `pnpm deps:check` for dependency changes.
- Run API tests only against the repository's test database.

## Locked invariants
- Put generic commerce changes here before syncing them into RightSites.
- Put Right Suite catalog, site theming, and license-gate wiring only in RightSites.
- The Hetzner checkout and `origin/main` are the source of truth: edit on the server checkout, commit to `main`, push `origin/main`. No long-lived branches.
- Use development and test databases for local work.
- Never target production customer data without an explicit request naming the database and operation.
- Keep tests independent of live store or customer data.

## Verification
- Run focused package tests before `pnpm verify`.
- Run dependency checks for manifest or lockfile changes.
- Prove cross-fork changes in SellRight first, then verify the RightSites merge separately.
