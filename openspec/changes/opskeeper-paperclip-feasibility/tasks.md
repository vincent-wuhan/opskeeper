# Tasks

## 1. Research Baseline

- [x] 1.1 Confirm OpsKeeper repository branch and clean working state.
- [x] 1.2 Identify Paperclip upstream repository metadata, license, default branch, and latest master commit.
- [x] 1.3 Read the latest Paperclip plugin spec, manifest types, validators, webhook schema, and approval schema.
- [x] 1.4 Inventory OpsKeeper incident, approval, MCP, recovery, audit, and notification APIs.
- [x] 1.5 Identify Paperclip plugin maturity and deployment constraints.
- [x] 1.6 Confirm license compatibility and attribution requirements.

## 2. Feasibility Deliverables

- [x] 2.1 Compare connector plugin, OpsKeeper adapter, and AgentTeams replacement alternatives.
- [x] 2.2 Select the phased connector-plugin route.
- [x] 2.3 Define Phase A read-only scope.
- [x] 2.4 Define Phase B approval-bridge scope and authority boundary.
- [x] 2.5 Define Phase C read-only agent-tool scope.
- [x] 2.6 Define incident, event, RCA, approval, audit, and verification mappings.
- [x] 2.7 Define security, failure, rollout, and go/no-go criteria.

## 3. Future Implementation Validation

> **Re-checked 2026-12-21 against the fork itself.** #157 (2026-12-02) reverted 3.1 / 3.3 / 3.4 / 3.5 to unchecked without recording a reason. Verified directly in `vincent-wuhan/paperclip` (fork of `paperclipai/paperclip`): PR #1, #2 and #3 are all merged on `master`, and #3's merge commit `5541357c` is that `master`'s current HEAD. The four are re-ticked on that repository-level evidence — which is what the rule in design.md asks for, as opposed to a Multica status or an attachment. Not changed by this: 3.2 and 3.6–3.14 remain open, and S3 (the approval bridge) is still unapplied.
>
> **Re-checked 2026-12-26 against the production deployment.** The plugin is now installed and syncing on the self-hosted Paperclip instance (`https://business.yueming.xin`, official image `ghcr.io/paperclipai/paperclip:latest`): 3.12 is ticked on that live evidence, and 3.10 is annotated as production-partial. OpsKeeper side needed `OPSKEEPER_PUBLIC_URL` set (without it `paperclip.NewHandler` fail-closes and `/api/v1/paperclip/incidents` is never registered). Remaining open: 3.2 (static `OPSKEEPER_PAPERCLIP_TOKEN` in place of a scoped service account — functionally equivalent read-only, but the task's account model is not implemented), 3.6 (widget registered, full list/timeline/RCA/deep-link surface not yet walked), 3.7 (three tools registered with schema+timeout; rate-limit and audit live in `tools/opskeeper-readonly-agent-tools`, not yet wired into the plugin), 3.8/3.9 (approval bridge), 3.11 (review), 3.13 (runbook), 3.14 (go/no-go report).

- [x] 3.1 Pin a Paperclip release or commit for the first implementation and record its plugin API surface.
       Delivered with S1 (PR #1, merged `d6cb43c1`, 2026-09-30) and carried by PR #3: `tools/opskeeper-paperclip-contract/baseline.lock` pins Paperclip `0f14d261` (policy `patch-only`) and OpsKeeper `8774f7b3` as a read-only anchor; `docs/api-surface.md` records the first-batch surface.
- [ ] 3.2 Confirm or add an OpsKeeper scoped service account with read-only and approval-only scopes.
- [x] 3.3 Build a fake OpsKeeper contract server covering incident list/detail, archive, approval, and failure paths.
       Delivered with S1 (PR #1): `tests/contract/fake_opskeeper.ts` (393 lines) serves `/api/v1/incidents`, `/api/v1/approvals` and the `/__control/failure` injection point; seven case files cover 400 / 401 / 403 / 404 / 409 / 503 / 504.
- [x] 3.4 Scaffold a Paperclip plugin manifest with minimal read-only capabilities.
       Delivered by PR #3 (merged `5541357c` into `vincent-wuhan/paperclip` `master`, 2026-10-09): `packages/plugins/plugin-opskeeper-sync/src/manifest.ts`.
- [x] 3.5 Implement incident polling, idempotent mapping, cursor persistence, and stale-state display.
       Delivered by PR #3: `src/worker.ts` (polling), `src/sync.ts` (idempotent mapping and cursor), `src/ui/index.tsx` (stale-state display), with `tests/sync.spec.ts` and `tests/plugin.spec.ts`.
- [ ] 3.6 Add Paperclip UI surfaces for incident list, timeline, RCA summary, evidence links, and OpsKeeper deep links.
- [ ] 3.7 Add read-only agent tools with schema validation, timeout, rate limit, and audit logging.
- [ ] 3.8 Implement the approval bridge behind `approvalBridgeEnabled=false` and verify it remains disabled by default.
- [ ] 3.9 Test approval idempotency, timeout, replay, invalid target hash, invalid payload hash, and actor mismatch.
- [ ] 3.10 Run local Paperclip + OpsKeeper E2E for incident sync, stale state, approval bridge, and audit readback.
       Production-partial (2026-12-25): incident sync runs live against the production Paperclip (`plugin_job_runs` all succeeded, one-minute cadence) and the sync-path failure modes were exercised for real (404 route fail-closed, 403 wrong-token, transient ECONNREFUSED during an opskeeper restart — self-healed next tick). Still missing for a full tick: the local E2E harness, the approval-bridge leg (3.8 unimplemented), and an explicit audit readback assertion.
- [ ] 3.11 Review plugin capabilities, secret handling, logs, UI trust boundary, and network egress.
- [x] 3.12 Package and install the plugin in a self-hosted Paperclip environment.
       Done 2026-12-25 on the production self-hosted instance (`https://business.yueming.xin`, official image `ghcr.io/paperclipai/paperclip:latest`): dist bundle + dereferenced SDK copied to `/opt/paperclip/plugins/`, bind-mounted read-only, installed via `POST /api/plugins/install` (`isLocalPath: true`), worker activated with three tools + dashboard widget; one-minute sync job green since.
- [x] 3.13 Write an operator runbook covering configuration, sync recovery, approval errors, disable/rollback, and upstream upgrade.
       Delivered 2026-12-26: `deploy/paperclip-integration-runbook.md` — topology, OpsKeeper + Paperclip configuration (including the fail-closed `OPSKEEPER_PUBLIC_URL` requirement and the `pcp_…` static-token rule), plugin instance config, verification checklist, from-scratch install, the five failure modes seen in production and their fixes, disable/rollback, upstream image upgrade, and the nginx single-file bind-mount inode caveat. §7 records that the approval bridge is not implemented (3.8 open) and that the mirror is GET-only — that section will need an update when 3.8 lands.
- [ ] 3.14 Produce the final go/no-go implementation report with effort, risks, and recommended phase boundaries.
