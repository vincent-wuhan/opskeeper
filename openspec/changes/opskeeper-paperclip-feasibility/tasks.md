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
- [ ] 3.11 Review plugin capabilities, secret handling, logs, UI trust boundary, and network egress.
- [ ] 3.12 Package and install the plugin in a self-hosted Paperclip environment.
- [ ] 3.13 Write an operator runbook covering configuration, sync recovery, approval errors, disable/rollback, and upstream upgrade.
- [ ] 3.14 Produce the final go/no-go implementation report with effort, risks, and recommended phase boundaries.
