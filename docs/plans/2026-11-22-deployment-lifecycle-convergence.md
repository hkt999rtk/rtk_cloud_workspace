# Deployment lifecycle convergence

User-approved scope: unify qualification, execution and recovery; preserve maintained environment settings, identities and data; keep Dev rollout manual.

## Implementation

1. Reuse the existing configured Kubernetes backend and original-stage readiness adapter across workload qualification and execution. Classify both the original workload and digest-qualified image successor stages consistently; keep exact UID, body and original completion authentication. Observation must never capture allocation or mutate state.
2. Qualify the environment-selected final Management package against the configured public CRL export profile before create allocation, using the same capability requirement as runtime-role recovery. Retain immutable publication verification and explicit replacement scope.
3. Reuse original completed child plans and authenticated successor history; do not re-render completed registration, replay migrations, restart retired enrollment owners, or generate identities in preflight. Audit current shared callers and exercise their real execution paths, including scoped Billing writes and completed preparation readiness.
4. Extend the existing isolated official-script harness into a repeatable fresh-create/interruption/resume verification entry point. Use actual shell scripts and Go CLI, isolated provider/Kubernetes endpoints and real native dependency processes where supported; retain failure logs. Never call a fake CLI probe or skipped test a complete deployment-flow PASS.

## Verification

Write regressions before production changes. Run shared readiness/capability/native-stage/schema/recovery checks and script isolation checks. Execute the isolated full script flow with the required native images and stop accurately at any unsupported fixture boundary. Keep complete-flow results separate from focused tests. Review the complete diff, update maintained deployment docs and test inventory, then follow applicable PR CI policy. No live deployment or automatic rollout is part of this repair.

## Review focus

- Digest successor stage cannot lose completed producer classification.
- Foreign owner/body, absent permanent output and ambiguous stage names stay rejected.
- Target image capabilities come from the selected role, not the bootstrap package or a different version.
- Completed stages are observed with no repeat writes, including after interruption.
- Synthetic stores and preserved logs cannot touch real environment state.

## Verification status (2026-11-22)

Core changes are implemented; complete script acceptance remains **NOT PASSED**.
Shared readiness/capability/native-stage/runtime-setting regressions passed in
69.795s; deployment-engine resume/parent/retention checks passed in 15.364s.
Entry authorization and build-input/report separation checks also passed.
`go vet`, documentation checks, catalog checks and observed spec inventory passed.

The strict native script run retained at
`/private/tmp/rtk-deployment-lifecycle.LMXwdP/events.jsonl` used one unchanged CLI
and original plan `e949403b32a4bd55651a296b5068727b6ad7e5c5130577c57a6985314f66f428`:

| Boundary | Result | Elapsed |
| --- | --- | --- |
| Fresh full preflight | GO | 1m02s |
| Create through intentional post-OpenBao interruption | Expected stop | 2m49s |
| Original-parent full preflight | GO | 1m33s |
| Official resume, including four native migration Jobs | Four succeeded; then NO-GO | 2m49s |
| Original closure and full health | Not reached | — |

The remaining native-fixture boundary is
`Deployment/video-cloud-dev-account-manager/account-manager` at
`kubernetes/account-bootstrap`: the isolated readiness bridge supports OpenBao,
PostgreSQL, Valkey and the four migration Jobs, and deliberately refuses this
unimplemented application rollout. This result does not establish a defect in a
live Account Manager. Complete application process/tunnel observations, later PKI
and application runtime observations, and final external/health adapters must be
implemented before this driver can provide complete-flow PASS evidence. Do not
remove the refusal or replace readiness/ACK with successful stored objects.

The native failure summary and four private synthetic Job logs are retained at
`/private/tmp/rtk-isolated-create-evidence-1686609586`. No live environment,
maintained setting, original identity or data was changed. No rollout was
triggered; Dev remains manual. Keep these changes unmerged until the remaining
complete-flow verification is satisfied.
