# Cross-Repository Testing

Use this workspace to coordinate validation across pinned submodule commits.

## Deployment lifecycle regression

Use the [isolated official-script lifecycle check](deployment-operations.md#deployment-lifecycle-regression)
when changing create, deployment or recovery orchestration. Focused checks cover
shared readiness, original owner history, scoped initial migration and native
capabilities. Complete-flow evidence additionally requires the maintained shell
scripts and compiled CLI to reach a deliberate interruption, requalify and resume
the same parent, complete it, and pass full health. NO-GO, skipped prerequisites,
a fake CLI, or a direct Go recovery helper is not complete-flow evidence.
This check does not run during a simple manual Dev image rollout.

## PostgreSQL Daily Backup Qualification

[Daily PostgreSQL Backup and Restore](postgres-backup-restore.md) owns the
operational procedure. Deterministic tests must cover native capture/manifest
verification, source identity and image checks, bounded encrypted archives,
completion-after-readback, multipart failure/retry, retention protecting at least
14 days/14 successes/the last successful drill, and shared maintenance exclusion.
Test with fake executors and isolated local fixtures; normal CI must not contact
Dev, Staging or Prod.

Cloud Monitor's dedicated backup tests check capture-time freshness at 26/28
hours, failed/skipped/timed-out attempts, independent restore-drill outcomes,
missing/malformed/foreign status evidence, redaction and read-only named ConfigMap
access:

```sh
cd scripts/go
go test ./internal/cloudmonitor -run TestPostgresBackup
go test ./rtk-cloud/internal/postgresbackup
```

Local tests do not qualify remote storage or a live restore. A dated staging run
must record the exact PostgreSQL and runner image digests, system identifier,
database size, node/PVC resources, backup rate and timings. Compare representative
API histogram p95 and p99 before and during backup with the same workload and
sample window. Each window must be at least five minutes, request rates must
agree within 5%, and error rate must not increase. Both latency percentiles may
increase by at most 5%; record errors, throughput, source
CPU/I/O/WAL, scratch usage and backup duration alongside those percentiles.
Missing or statistically unusable baseline data leaves the performance gate
pending. A successful upload is not restore evidence.
Schedule enablement requires `--qualification FILE` with this measured evidence,
bound to the current images, rate, system identity and successfully drilled
backup. The [schema example](examples/postgres-backup-qualification.example.json)
contains deliberately invalid placeholders and zero measurements.

Run the isolated restore drill from a remotely read-back completed archive using
independent restore credentials and escrow. Verify native checksums/WAL, startup,
the expected databases/roles and service-owned representative data; record the
measured recovery time. Exercise upload outage/retry, cancellation/timeout,
corruption, incomplete inventory, concurrent core-maintenance exclusion and
retention protection. Save sanitized evidence outside the backup payload, remove
only isolated drill resources, and record the remaining resources and unresolved
prerequisites. Production scheduling stays suspended until those gates pass.

## Test Case Governance

[`tests/catalog.yaml`](../tests/catalog.yaml) is the only source of truth for
published Test IDs, purpose, method, owner, source selector, targets,
environments, feature/profile relationships, load `covers` links, PR
`change_paths`, and evidence policy. The generated
[`docs/test-catalog.md`](test-catalog.md) is the human-readable index.

```sh
(cd scripts/go && go run ./rtk-cloud -- test-catalog check)
(cd scripts/go && go run ./rtk-cloud -- test-catalog render)
```

IDs use `<layer>-<system>-<feature>-<NNN>`. Published IDs are immutable and are
never reused; removed cases remain in the catalog with `status: retired`.
Case-level IDs are required for UI, E2E, live, and load tests. Every Go unit
function and subtest receives an automatically generated canonical key; only
security-critical or long-lived regression cases additionally receive a
permanent `UNIT-*` catalog ID. The governed JavaScript suites use the same
model: every Node TestStream case is registered in
[`tests/unit-inventory.yaml`](../tests/unit-inventory.yaml) with a stable
`js://<module>/<source>#<percent-encoded-title>` key. Service suites retain one
`SVC-*` ID per module.

```sh
(cd scripts/go && go run ./rtk-cloud -- test-inventory check --from-run RUN_DIR)
(cd scripts/go && go run ./rtk-cloud -- test-inventory update --from-run RUN_DIR)
(cd scripts/go && go run ./rtk-cloud -- test-inventory render)
```

`update` only appends new canonical keys. A removed or renamed test remains
visible until its ledger entry is explicitly marked `retired` with a date and
reason.

## Local Baseline

```sh
(cd scripts/go && go run ./rtk-cloud -- status-all)
(cd scripts/go && go run ./rtk-cloud -- docs-check)
(cd scripts/go && go run ./rtk-cloud -- test-matrix)
```

`test-matrix` is the fast workspace baseline: it checks the workspace diff,
workspace-owned Go tooling, catalog validity and generated-document drift, and
repository/submodule status. It does not run every service or product E2E test.
In pull-request CI, the catalog/policy job uses `test-matrix --policy-only`
because governed workspace coverage is the authoritative pull-request owner of
the deterministic workspace Go suite. Before consuming artifacts, the required
coverage aggregate checks that the selector and every selected policy, unit,
JavaScript, and service-integration job succeeded. A missing, failed, canceled,
or unexpectedly skipped selected job cannot be replaced by another report.
The PostgreSQL Backup Runner workflow
retains backup, recovery, and Cloud Monitor package qualification with both
PostgreSQL integration modes enabled, plus its image build. Pull requests also
run the exact root-package Docker integration test
`TestPostgresRestoreTunedSourceDocker`; they do not repeat the full `./rtk-cloud`
suite. The backup workflow's push-to-main and manual publication events retain
the original complete workspace command, integration flags, and historical
expiry policy before the image build. Backup workflow and image-source changes
also select workspace coverage and policy checks for pull requests.

Workspace tooling coverage discovers the current Go tests before every run and
assigns them to three workers by estimated duration, longest first. Duration
hints for expensive tests are advisory; unknown tests receive a default weight,
and new tests and packages are included automatically. Hints do not define suite
membership or require historical test names to remain present. The generated
`shard-plan.json` records the discovered allocation and estimates. Discovery
first warms the coverage-instrumented build with one package compiler at a time,
so the three workers do not concurrently rebuild the same cold coverage binary.

The partition preserves the tests, signed lifetimes, skip rules, and coverage
thresholds. The runner checks completion against discovery, rejects missing or
duplicate test execution, merges statement coverage blocks into one module
profile, and combines events before applying the existing inventory and coverage
gates. For a reproducible comparison, set `RTK_COVERAGE_SERIAL=1` on the same
`test-coverage` command to use single-process execution with the same assertions
and gates.

The sharded runner requires `pgrep` (procps on Linux, built in on macOS) to
clean up its owned descendant processes when canceled. It verifies availability
before starting children; each shard uses a private OS temporary directory that
is removed after its processes join, while logs and coverage evidence remain.

The first-stage pull-request latency target is 30–40 minutes. It remains a goal
until comparable CI runs demonstrate it; the execution layout alone is not
performance evidence.

Two long recovery contracts are omitted directly. Pull requests retain the
bounded product-expiry end-to-end path and focused durable recovery checkpoints
with test-only signed lifetimes. Extended monolithic renewal, runtime correction,
and CRL recovery fixtures stop when they reach a real signed-expiry wait. The
scheduled or explicitly dispatched nightly workflow runs the complete suite
with production-shaped waits and full-history validation.

## High-Risk PostgreSQL Integration Tests

Run the focused identity, authorization, payment, billing, and device-lifecycle
integration tests with a temporary local PostgreSQL container:

```sh
./scripts/test-high-risk-postgres.sh
```

The script starts a disposable `postgres:16-alpine` container on a dynamically
assigned loopback port and creates separate Account Manager, Billing, and Video
Cloud databases. It runs identity, authorization, device claim and lifecycle,
payment, invoice, ledger, webhook, reconciliation, refund, simulator, and
idempotency integration cases. The cross-repository activation test drives the
real Account Manager outbox/inbox against the Video Cloud HTTP router, simulates
an upstream outage, a mismatched receipt, and a committed activation with a lost
response, then verifies replay does not duplicate either service's effect. All
databases are isolated from the development database and removed with the
container. Docker and the PostgreSQL image must already be available locally;
the script does not pull images or require developers to set
`TEST_DATABASE_URL`.

Use the explicit test layers when broader validation is needed:

Delegated agents must use the canonical
[`Billing Staging Qualification Runbook`](billing-staging-qualification.md)
instead of assembling a local live staging mutation. The local commands below
are for operators who already own a matching staging runtime.

```sh
(cd scripts/go && go run ./rtk-cloud -- test-services)
(cd scripts/go && go run ./rtk-cloud -- test-coverage --profile unit --base-ref origin/main)
(cd scripts/go && go run ./rtk-cloud -- test-coverage --profile pr --run-id RUN_ID)
(cd scripts/go && go run ./rtk-cloud -- test-coverage --profile runtime --runtime-dir GOCOVERDIR_ROOT --run-id RUN_ID)
(cd scripts/go && TEST_DATABASE_URL=... go run ./rtk-cloud -- test-payment --profile fake-e2e --run-id RUN_ID)

# Non-mutating staging plan (the default when --run is absent).
go run ./scripts/go/rtk-cloud test-payment --profile staging-live --run-id RUN_ID

# Dedicated staging organization only. Distinct Billing credentials are read
# from mode-0600 files and never accepted as raw command-line values.
go run ./scripts/go/rtk-cloud test-payment --profile staging-live --run-id RUN_ID \
  --base-url https://account-manager.video-cloud-staging.realtekconnect.com \
  --org-id TEST_ORG_ID \
  --billing-token-file /secure/path/billing-service-token \
  --internal-token-file /secure/path/billing-internal-token \
  --debit-token-file /secure/path/billing-debit-token \
  --run --confirm video-cloud-staging-lke --confirm-test-org TEST_ORG_ID

# Or safely create/reuse the fixed dedicated Brand Cloud with credentials read
# from the LKE runtime secret. The optional Cloud Admin session is written only
# to a caller-selected mode-0600 temporary file and must be revoked after use.
go run ./scripts/go/rtk-cloud test-payment --profile staging-live --run-id RUN_ID \
  --base-url https://account-manager.video-cloud-staging.realtekconnect.com \
  --billing-base-url https://billing.video-cloud-staging.realtekconnect.com \
  --cloud-admin-base-url https://admin.video-cloud-staging.realtekconnect.com \
  --customer-session-file /secure/temporary/customer-session \
  --bootstrap-test-org --env-root cloud_env/staging/runtime \
  --run --confirm video-cloud-staging-lke \
  --confirm-test-org rtk-payment-simulator-qualification
(cd scripts/go && go run ./rtk-cloud -- test-e2e)
(cd scripts/go && go run ./rtk-cloud -- test-ui)
(cd scripts/go && go run ./rtk-cloud -- test-live --environment staging --plan)
(cd scripts/go && go run ./rtk-cloud -- test-feature --feature device-shadow --profile qualification-1k --plan)
```

`test-services` runs local service, SDK, frontend, and repository tooling tests.
Use `test-services --changed-since <git-ref> --install` in CI to run only
repositories affected by a workspace diff while installing JavaScript test
dependencies. Changes to the workspace test runner, catalog, contracts pointer,
Go workspace, or baseline workflow conservatively select all managed service
repositories.
`test-coverage` enforces schema v3 in `tests/coverage.yaml` across all ten Go
modules and the two governed JavaScript modules. Reports show raw and governed
Go coverage separately. Governed coverage
uses explicit package risk (`critical`, `high`, `normal`, or reporting-only
`wiring`), per-package ratchets, targets, owners, and documented exclusions.
The default remains the local `unit` profile for compatibility. The `pr`
profile additionally requires the configured PostgreSQL/EMQX integration
environment and fails when a required integration test is skipped. The
`runtime` profile aggregates deployed-process `GOCOVERDIR` evidence.
`test-coverage-aggregate` combines the ten required Go module jobs and two
required JavaScript jobs, preferring the integration-aware PR result for
Account Manager and Video Cloud.

New or modified Go statements must meet 70% differential coverage against
`--base-ref`; this prevents legacy debt from lowering the standard for new
code. Every Go test function and subtest is discovered from `go test -json`
and recorded as `go://<module>/<package>#<TestName>/<Subtest>`. Critical
security and regression tests also map to permanent `UNIT-*` catalog IDs.
Cloud Admin web helpers and the JavaScript SDK enforce Node/V8 line, branch,
and function thresholds. A custom Node reporter consumes structured TestStream
events and writes per-case timing, result, source, canonical key, commit anchor,
JUnit, and JSON. Build output such as Cloud Client `dist/test/*.js` is mapped
back to its TypeScript source path before inventory comparison. Duplicate
titles in one source file, missing completion events, unregistered tests,
missing active tests, or a non-passing critical ID fail the job. The command
writes:

```text
.artifacts/test-runs/<run-id>/coverage/
  results.json
  test_report.md
  unit-inventory.json
  modules/<module>/
    coverage.out
    package-coverage.json
    unit-manifest.json
    junit.xml
    test-events.json
    test-timings.json
    coverage.log
```

Each Go module's `test-timings.json` records the observed test-event wall span
(`event_span_ms`, excluding compilation before the first event), package run
counts, summed elapsed time, longest run and status, the 20 slowest top-level
tests with elapsed times and status, and top-level pass/fail/skip counts. Nested
subtests do not contribute a second duration to those rankings. These
event-derived metrics do not measure CPU time or distinguish sleep and retry
time hidden inside a test.

Coverage artifacts are scanned for private keys, bearer tokens, cookies, and
credential-like JSON values before the run can pass.
`test-payment --profile fake-e2e` reuses the Account Manager PR coverage run
and its caller-supplied isolated PostgreSQL database. It resolves active
`test-payment` catalog selectors against canonical Go test events and fails
closed when an operation is missing, skipped, failed, or lacks the Account
Manager coverage gate. The payment report records each Test ID's purpose,
method, start/end time, duration, result, assessment, commit anchors, JUnit,
raw events, SHA-256 evidence, redaction result, and zero-resource cleanup
result under `.artifacts/test-runs/<run-id>/payments/fake-e2e/`. It never calls
NewebPay and is not evidence of sandbox qualification.
`test-e2e` runs deterministic workspace E2E and harness tests; add `--scripts`
to opt into the root staging script contract tests. `test-ui` runs the Cloud
Admin UI in a headless Chromium browser against the real local Go BFF and
fixture upstreams. Desktop and mobile are separate targets:
`test-ui --desktop` and `test-ui --mobile`; the default runs both sequentially
with isolated BFF state and artifact directories. Use
`test-ui --staging --desktop` or `test-ui --staging --mobile` with the required
`E2E_*` session variables and `E2E_EVIDENCE_SAFE=1` for read-only browser
validation against dedicated staging test accounts and data.
Use `--run-id ID` to correlate desktop and mobile outputs; CI uses
`gh-<run_id>-<run_attempt>`. The
deprecated wrapper governance test remains a separate migration gate because
it is expected to fail while legacy compatibility wrappers still exist.
`test-live` is plan-only by default and delegates to the staging E2E flow; a
live run still requires `--run --confirm <CLOUD_STACK_NAME>`.

`test-multicloud` is also plan-only by default. Its guarded staging-live run
qualifies a formally activated global owner's second-cloud CRUD and the
cloud-membership portion of viewer invitation, acceptance, read-only enforcement,
and revocation. The `Multi-cloud Staging Qualification` workflow adds one
certificate-bound device/MQTT round trip and uploads only redacted evidence.

## Feature Qualification

`test-feature` reuses the Home, Video, and Clip load runners to qualify
load-sensitive behavior. It does not replace service tests or browser UI
tests. A `qualification-1k` run always executes the feature canary first and
does not allocate the 1K load when the canary is not `PASS`.

```sh
go run ./scripts/go/rtk-cloud -- test-feature \
  --feature device-shadow \
  --profile qualification-1k \
  --environment staging \
  --env-root cloud_env/staging/runtime \
  --run-id manual-shadow-001 \
  --run \
  --confirm video-cloud-staging
```

The initial managed features are `device-shadow`, `video-webrtc`, and
`clip-storage`. Their 1K scale is feature-specific: 1,000 MQTT devices for
Shadow; 1,000 Home devices plus 100 concurrent H264 relay sessions for Video;
and 1,000 Home devices plus 100 cameras uploading 10 clips each for Clip.
Larger 10K/50K/100K profiles remain capacity exercises.

Pull-request selection is catalog-driven:

```sh
go run ./scripts/go/rtk-cloud -- test-feature select \
  --base-ref origin/main \
  --head-ref HEAD
```

The reusable Feature Qualification workflow serializes shared-staging use,
deploys commit-anchored candidate images once, runs selected features, uploads
evidence, and cleans up load-generator resources even when the run fails.
Catalog, shared runner/contracts/deployment changes and an unresolved
`rtk_video_cloud` submodule pointer diff conservatively select all three
features. Pull requests default to `observe` mode: selection and its report run,
but the environment-coupled live job is skipped and the result check explicitly
reports that qualification was not enforced. Set the repository variable
`FEATURE_QUALIFICATION_MODE=required` only after the dedicated workspace runner,
staging runtime restore, and CI credentials have been verified. Manual and
reusable dispatches always run in `required` mode. After each feature has
produced at least one complete `PASS`, enable required mode and make
`Feature qualification result` a required branch check.

`docs-check` is read-only and validates documentation governance assumptions:
workspace repository entries, key docs entry points, and contracts submodule
commit alignment.

## Local Checks Before PR Publication

Use focused local checks during development and publish once the applicable
local checks pass; full required CI may still be pending. Before choosing this
path, inspect the current workflows, changed-path selectors, and required checks
to establish that CI will run the equivalent full checks for this diff and gate
merge. This applies to deployment, authentication, PKI, build, and coverage-policy
changes as well as service changes. If equivalent required CI is missing or
uncertain, run the full local gate. Do not bypass branch protections.

For Go changes, the quick command runs policy-only checks first, then focused
tests across `./...` in each selected Go module, with coverage evidence:

```sh
go run ./scripts/go/rtk-cloud -- pre-pr --mode quick \
  --test-run 'TestRelevantBehavior' --base origin/main
```

Choose a top-level Go test regexp that exercises the changed behavior in every
selected module. Slash-separated subtest selectors are rejected; select their
parent test. When Go modules are selected, quick mode requires a nonempty
`--test-run` and rejects selections with no passing leaf tests, including parents
whose subtests all skip. Both modes require a clean committed worktree and use
the affected-path selector; fetch and integrate the latest base before
running them. Quick mode currently supports Go modules only. If Node modules
are selected, use the existing presentation-only focused lint/build and rendered
page workflow when the entire diff qualifies, or use full mode.

Quick coverage is **DIAGNOSTIC**, separate from the complete coverage gate. Each
selected module writes
`.artifacts/test-runs/<run-id>/quick/<module>/diagnostic.json` with
`status: FOCUSED_PASS` and `full_coverage: NOT_RUN` after focused checks pass. A
diagnostic percentage below 70% is not a formal coverage-gate result. Quick
evidence must not be reported as complete coverage or a complete GO. Required CI
owns full differential, module, package, critical-ID, integration, and UI gates; all
applicable required checks and reviews must pass on the current PR head before
merge. Record the local commands and pending CI scope in the PR.

The default remains the full local gate, available explicitly with
`--mode full`. When complete workspace-tooling coverage supplies the baseline,
it runs policy-only checks before service fixtures and heavy coverage. Other
selected policy paths retain the existing full matrix. Full mode preserves
the selected local coverage and UI validation:

```sh
go run ./scripts/go/rtk-cloud -- pre-pr --mode full --base origin/main
```

Small isolated Go service changes may continue to use affected package tests;
presentation-only HTML changes may continue to use the owning project's
lint/build and a focused rendered-page check. Reassess the full diff and fresh CI
selection after edits or base changes. `--dry-run` only previews checks.

## Pull Request Coverage Gate

`Go Coverage Governance` separates policy/catalog/inventory validation, the
ten-module Go matrix, the two-module JavaScript inventory matrix, Account
Manager PostgreSQL integration, Video Cloud PostgreSQL/EMQX integration, and
final cross-language aggregation/redaction into parallel required jobs.
`Workspace Test Baseline` is a manual E2E workflow. It is not triggered by pull
requests or pushes because it runs `test-matrix`, deterministic workspace E2E,
full desktop/mobile product UI evidence, Home load-runner contracts, Node/V8
coverage, and all affected-service qualification suites. Run it when a change
needs complete cross-service evidence:

```sh
gh workflow run workspace-test-baseline.yml --ref <branch-or-main>
```

Its requirement-level aggregate runs as a non-blocking audit while
`FEATURE_QUALIFICATION_MODE=observe`; changing that variable to `required`
switches the manual run to `test-feature-coverage check`. PRs continue to use
the separate policy/catalog/inventory and affected coverage gates. These
deterministic gates do not depend on shared staging.

PR coverage evidence is retained for 30 days; manual workspace baseline and
`main` evidence are retained for 90 days. A gate fails for test failure,
required integration SKIP, package or module ratchet regression, missing
critical permanent ID, unsafe artifact, or changed-Go-statement coverage below
70%.

`Go Runtime Coverage Nightly` is deliberately separate. It builds
coverage-only images into the existing staging LKE cluster while deploying only
run-scoped namespaces whose stack name starts with `coverage-`. Manual
`preflight` validates the configured GitHub runner, credentials, cluster label,
repository capacity variable, live Linode instance/volume/NodeBalancer
headroom, orphaned coverage PVs, commit anchors, and staging deployment snapshot
without creating resources. Object-storage endpoint, bucket, region, and
credentials are read from the current shared-staging Video Cloud deployment
rather than duplicated GitHub secrets; runtime data remains isolated by its
run-specific object prefix. The quota-bounded runtime profile uses ephemeral
PostgreSQL/OpenBao storage, five namespace-level coverage PVCs, ClusterIP plus
runner-local tunnels, and a bounded local-live canary runner. It therefore
projects five additional active services and creates no LoadBalancer or
load-generator VM; insufficient
headroom is reported as `BLOCKED` before mutation. Manual `run` requires the exact confirmation
`video-cloud-staging-lke`. It mounts one run-scoped PVC per instrumented
module namespace, pins that namespace's instrumented deployments to one node
for ReadWriteOnce sharing, runs onboarding, all three feature canaries, and deployed
desktop/mobile smoke, then scales services down before collecting `covmeta` and
`covcounters`. Each coverage-only command includes a test-only SIGTERM hook
that snapshots atomic counters before Kubernetes terminates the process; the
hook is not present in normal staging or production images. `test-live` owns
its direct onboarding port-forwards, while feature canaries use the separate
runner-local HTTPS/MQTT tunnel. Commit/run anchors are required before
aggregation. Runtime
coverage and feature qualification share the `staging-mutating-tests`
concurrency lock. Cleanup deletes only that isolated stack's namespaces, PVCs,
collectors, generator resources, retained PV objects, and their exact Linode
block-volume handles, then verifies the shared staging
deployment UIDs/images are unchanged and writes `cleanup-report.json`. Any
residual Kubernetes or Linode resource fails the run. The cron remains disabled until repository
variable `RUNTIME_COVERAGE_NIGHTLY_ENABLED=true`; enable it only after the first
manual run passes. Coverage images are never used by shared staging or
production.

## Reports and Evidence

Case-level runners must report Test ID, target/environment, start and completion
time, duration, purpose, method, result, and an explicit `PASS` or `FAIL`
assessment. UI output is written to:

```text
.artifacts/test-runs/<run_id>/ui/<desktop|mobile>/
  results.json
  junit.xml
  evidence-manifest.json
  test_report.md
  evidence/<test-id>.png
  playwright-report/
  raw/
```

Every executed UI case must produce a final viewport screenshot, including
passing cases. Failed cases additionally retain trace, video, error context,
and all retry attempts. A retry that ultimately passes is reported as `FLAKY`
with final assessment `PASS`. Missing Test IDs, catalog-required results, or
screenshots fail the run. Desktop `--full` automatically runs the fixture
phases needed by conditional error, stale, expiry, retry, and lifecycle cases,
then merges them into one report. Staging evidence may only contain dedicated
test data.

Feature qualification output is written to:

```text
.artifacts/test-runs/<run_id>/features/<feature>/
  canary/
    results.json
    evidence-manifest.json
    test_report.md
  qualification-1k/
    plan.json
    results.json
    server-evidence.json
    runtime-log-evidence.json
    evidence-manifest.json
    test_report.md
  qualification-report.json
  qualification-report.md
```

`PASS` requires case-level behavior evidence, complete server/runtime-log
correlation, commit anchors, target completeness, and load thresholds.
`FAIL`, `INCOMPLETE`, and `BLOCKED` are distinct non-passing outcomes.
Clip qualification additionally requires mixed non-clip control traffic and
dedicated staging credentials for sampled download/decryption. Generated token
maps and private-key material are removed before artifact hashing/upload, and a
credential-like value found in text evidence forces `INCOMPLETE`.

## LAN Interop

Known LAN roles used by the client/server project:

- `github-runner.local`: deployed video-cloud test server.
- `client-a.local`: Linux load actor host used by the workspace E2E two-host profile for the device actor.
- `client-b.local`: Linux load actor host used by the workspace E2E two-host profile for app and viewer actors.

Credentials, tokens, device ids, and generated test artifacts must stay outside
the repository and be passed through environment variables or local temp files.

## Workspace E2E Tests

Cross-cloud and factory-environment end-to-end tests live under `e2e_test/` in
this workspace. Start from `e2e_test/README.md` for the canonical taxonomy,
ownership rules, and artifact layout.

The factory enrollment v1 suite validates the local factory flow without Linode
or production issuer secrets:

- Runner: `e2e_test/factory_enroll/cmd/rtk-factory-enroll-test/`
- Package: `e2e_test/factory_enroll/factoryenrolltest/`
- Local script: `e2e_test/factory_enroll/scripts/run_factory_enroll_local.sh`
- Source fixture: `../rtk_video_cloud/examples/factory-enrollment/`

The runner generates device keys/CSRs, derives each `devid` from the public key
fingerprint, calls local `cmd/factoryenroll`, and verifies the returned device
certificate. Device private keys are not written unless explicitly requested for
local debugging.

The video cloud API-level load runner is also workspace-owned:

- Go module: `e2e_test/go.mod`
- Runner: `e2e_test/video_cloud/load/cmd/rtk-video-loadtest/`
- Package: `e2e_test/video_cloud/load/loadtest/`
- Scripts: `e2e_test/video_cloud/load/scripts/`
- Tools: `e2e_test/video_cloud/load/tools/`
- Product load report: `docs/load_test_report.md`

`rtk_cloud_client` owns SDK and client package validation. It no longer owns the
cross-cloud video load runner. `rtk_video_cloud` owns server prerequisites,
metrics expectations, TURN/WebRTC setup notes, and cleanup policy for these E2E
runs.

Home loading-test material is centralized under `loadtests/home-100k/`. For the
100,000-device Home IoT Device Shadow capacity baseline, use the `home-100k`
suite. It owns the 100K home scenario, IoT Device Shadow desired / reported /
delta convergence, offline-device coverage, report contract, and ephemeral
Linode load-generator VM lifecycle commands. These VMs are test actors only and
do not run application runtime services:

```sh
go run ./loadtests/home-100k/cmd/home-100k -- plan \
  --env-root cloud_env/staging/runtime \
  --brandname RTK \
  --region us-sea
```

See `loadtests/home-100k/README.md` and `loadtests/home-100k/docs/` for the
operator guide, scenario notes, report schema, scripts, and legacy MQTT
reference. Workspace-level testing docs should link there instead of duplicating
Home loading-test commands.

For a destructive staging reset followed by the full onboarding and MQTT smoke,
use the one-stop orchestrator from the workspace root:

```sh
go run ./scripts/go/rtk-cloud -- staging-e2e-test \
  --env-root cloud_env/staging \
  --run \
  --confirm video-cloud-stg-0529 \
  --brandname RTK
```

The same command with `--plan` is read-only and should be used before a live run.
The orchestrator performs K8s reset, K8s rollout readiness checks, create brand,
create users, create/factory-enroll devices, bind/provision devices, validate the
bind artifact, run `go run ./scripts/go/rtk-cloud -- mqtt-test`, and verify
persisted MQTT runtime logs. It writes sanitized
`summary.json` and `test_report.md` under
`<env-root>/artifacts/staging-e2e/<timestamp>/`; per-step logs remain local
operator artifacts and should not be committed.

Provisioning smoke tests belong under
`e2e_test/provisioning/account_video_smoke/`. The first planned smoke composes
Account Manager test users, Account Manager Claim Token resolve/provision APIs,
and factory-enrolled Video Cloud `devid` certificates. It must report missing
app certificate bootstrap, video-side lifecycle, or mTLS prerequisites as
`BLOCKED`, not as pass.

Bulk device onboarding validation uses the workspace script sequence documented
in `scripts/README.md`: create users, generate/factory-enroll devices,
bind/provision devices, then validate the SQLite test-data DB. The validation
profile lives under `e2e_test/provisioning/bulk_bind_validation/` and is invoked
via:

```sh
go run ./scripts/go/rtk-cloud -- validate-device-bind \
  --env-root cloud_env/staging/runtime \
  --brandname RTK
```

This profile verifies API-level onboarding results without requiring live video
streaming success: all expected devices have account device ids and provision
operation ids, every user has the expected number of devices, and mqtt-only
devices do not carry video service options. The source of truth is
`<env-root>/artifacts/test-data/<brand>-test-data.sqlite`; validation JSON/MD
outputs remain run evidence under the selected output directory.

Admin BFF live checks are currently implemented in `rtk_cloud_admin`, but the
workspace index for that product-facing flow lives at `e2e_test/admin_bff/`.
Move wrappers or runners into the workspace when they coordinate multiple
services or shared E2E fixtures.

E2E fixtures are documented under `e2e_test/fixtures/`. Generated local fixture
artifacts should use `.artifacts/e2e_test/fixtures/<fixture_type>/<run_id>/`.


Selected Account Manager and Billing modules now run their governed `pr`
coverage profile locally with a fresh PostgreSQL 16 fixture. The pre-PR runner
never accepts an ambient `TEST_DATABASE_URL` or silently downgrades these checks
to `unit`. Each fixture uses a unique container, a dynamic loopback port and tmpfs
data, waits with `pg_isready`, restores the prior process setting and removes its
own container after either coverage success or failure. The same integration
checks still repeat in CI. Public/provider payment tests retain their fixture
boundaries; this does not authorize live payments or shared-environment tests.
