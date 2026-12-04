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

Complete script acceptance remains **NOT PASSED**. Focused checks are not a
substitute for original closure and full health acceptance.

On 2026-11-24, the full interrupted-create test reached the ordinary Billing
schema Job after native Account, MQTT and bootstrap finalization, then stopped:
the isolated release selected a synthetic Billing image while the migration
requires a real executable. The final private evidence is
`/private/tmp/rtk-isolated-create-evidence-3596930864`; the official script
log is `/private/tmp/rtk-isolated-lifecycle-1920145646.log`. The isolated
fixture now selects the cached, source-matched native Billing image; its OCI,
distroless user and real PostgreSQL migration versions have a mandatory early
regression. This is fixture work and does not alter an environment release.
Full closure and independent health acceptance still require a fresh full run.
The next full attempt passed all 34 prerequisites and recovered the original
create, but stopped at app-intermediate trust with a generic MQTT native
observation error about seven seconds after its new process started. The log
and retained evidence do not distinguish a second readiness probe failure from
an inventory or owner mismatch. The isolated adapter now distinguishes these
causes and retries only a failed readiness re-observation within the original
request deadline; ownership and original snapshot mismatches remain terminal.
This is not proof of the precise cause or of complete lifecycle acceptance.

The subsequent full attempt passed that MQTT stage and ran the real Billing
schema migration, then stopped at the final Account Manager rollout. The
retained Kubernetes-normalized EnvVar included `valueFrom: null`; Kubernetes
treats that as unset, but the isolated process adapter incorrectly rejected it.
The final retained evidence is
`/private/tmp/rtk-isolated-create-evidence-1238846446` and the official execution
log is `/private/tmp/rtk-isolated-lifecycle-178573780.log`. The adapter now
normalizes Kubernetes null/default fields without changing the selected Pod and
continues to reject a nonempty value combined with an actual valueFrom source.
A fast exact-configuration catalog regression tests native workload environment
parsing with explicitly synthetic missing producer inputs; it does not claim
that live Secret values or the full deployment passed.

The next full attempt passed all 41 prerequisites, fresh preflight and the
same-plan interruption/recovery preflight. The real Billing migration and final
Account Manager rollout succeeded; the original create then stopped at the
four-replica `video-cloud-clipverifier`, because the isolated native executor
only permits one replica. The exact log is
`/private/tmp/rtk-isolated-lifecycle-4002767717.log`, with private evidence
`/private/tmp/rtk-isolated-create-evidence-1408007792` and event stream
`/private/tmp/rtk-deployment-lifecycle.QNnlSd/events.jsonl`. This identifies a
test-fixture support gap, not a demonstrated live deployment defect. The
isolated Kubernetes model now explicitly models only the non-PKI clip verifier
command and its configured replica count; it does not execute that service or
claim its application health. Shared-image PKI processes, identity inputs and
ACKs remain excluded. The exact-configuration catalog test checks that every
selected workload has either a native executor or an explicit valid model.
Full closure and independent health acceptance still have not passed.

A further full attempt passed all 41 prerequisites and resumed the same
original plan, then stopped at Account Manager before reaching the clip
verifier. The previous PKI management sidecar had actually exited with
`identity owner lease lost`; the isolated replacement adapter incorrectly
required every original container to still be running before retirement. The
private evidence is `/private/tmp/rtk-isolated-create-evidence-251789633` and
the official log is `/private/tmp/rtk-isolated-lifecycle-2364128273.log`. The
log also records TLS and timeout errors before lease loss, but does not prove
why the lease was lost. The adapter now verifies exact original container
identity, accepts an observed exited state solely for retirement, archives its
real exit status, and retains failure for unknown or foreign owners. It never
uses an exited process as readiness evidence. A mandatory fast regression
exercises exited, running, unknown and foreign cases. Full closure and health
still require a new complete run.

The following full attempt passed all 42 prerequisites, but the formal
Service Root stage stopped when workload acceptance observed the Account
Manager Pod not ready just after rollout had succeeded. Both containers had
started, and the API had returned HTTP 200; the retained evidence does not
establish how long the Pod was unready. The private evidence is
`/private/tmp/rtk-isolated-create-evidence-2395508491` and the official log is
`/private/tmp/rtk-isolated-lifecycle-2233708229.log`. Target workload
acceptance now re-reads real inventory only for that specific not-ready result,
bounded by the selected rollout timeout and original request context. It still
requires an actual passing observation and immediately fails owner or image
mismatch. Fast tests cover recovery, persistent failure, cancellation and
actual inventory with an image change. Full closure and health are not yet
proven.

The core shared readiness/capability/native-stage/runtime-setting regressions
passed in 69.795s; deployment-engine resume/parent/retention checks passed in
15.364s. Entry authorization, build-input/report separation, `go vet`,
documentation, catalog and observed spec inventory checks also passed.

The follow-up fixture now runs native Account Manager and PKI application
processes, real projected-token verification against an explicit isolated
Kubernetes API model, actual rendered init/Job commands and application TLS
transport. Native Pod generations keep original admitted child plans and UID
bindings. Ordinary frontend, monitoring and ingress controllers remain explicit
external models with `rtk.test/modeled-runtime=true` and `rtk-modeled://` IDs.
Provider, DNS, CSI and VM boundaries are models; these tests do not establish a
live Linode deployment or native frontend/HAProxy/Coturn execution. The synthetic
representative configuration selects one API and one MQTT replica without
changing maintained environment inputs.

Combined tail-focused checks, including a real container read of the ConfigMap
single-file mount, passed in 6.211s. The strict R9 run retained at
`/private/tmp/rtk-deployment-lifecycle.JUog4z/events.jsonl` used one unchanged CLI
and original plan `60ddd32b7346601a6a0f8fd6438deb1de81ca86b9b458018c7977829121f3fa3`:

| Boundary | Result | Elapsed |
| --- | --- | --- |
| Fresh full preflight | GO | 1m07s |
| Create through intentional post-OpenBao interruption | Expected stop | 2m49s |
| Original-parent full preflight | GO | 1m36s |
| Official resume, including four native migration Jobs | Four succeeded; Account rollout then NO-GO | 2m51s |
| Original closure and full health | Not reached | — |

The Account boundary was a fixture contract mismatch: the file-backed API adds
standard `dnsPolicy=ClusterFirst`, while the initial native application envelope
omitted it. No native Account process was launched, and this is not evidence of
a live Account Manager failure. The maintained-renderer/API regression reproduced
that mismatch. The initial Account/PKI envelopes, exact original OpenBao OnDelete
handoff, mounted session projection refresh and later read/exec command forms are
being completed and must pass the next combined and strict runs.

R9 metadata and four private synthetic Job logs are retained at
`/private/tmp/rtk-isolated-create-evidence-12683906`. The earlier R8 trace remains
at `/private/tmp/rtk-deployment-lifecycle.LMXwdP/events.jsonl`. No live environment,
maintained setting, original identity or data was changed. Dev remains manually
triggered. Keep this work unmerged until the complete official-script lifecycle
passes.

### R10 and shared fixture transport correction

R10 retained at `/private/tmp/rtk-deployment-lifecycle.5EGdse/events.jsonl`
reached the same original-parent resume and all four native migration Jobs.
Account Manager actually started but the isolated adapter then rejected
`native-loopback`: an independently reproduced Docker internal network has
empty `NetworkSettings.Ports` even when a requested host publication exists in
`HostConfig.PortBindings`. This was an isolated transport defect, not evidence
that Account Manager failed to start.

All initial Account/PKI and managed native Deployment transports now share a
raw TCP relay into the original retained container's network namespace, using
the exact immutable cached utility image. It forwards actual HTTP/TLS bytes
and preserves the internal network. A listener accepting TCP alone does not
satisfy readiness; TCP probes connect inside the actual retained namespace.
The integrated batch, including the actual Docker transport check, passed in
25.613s before the final pending-template read refinements.

Independent review identified three fixture proof gaps: overwritten native
child identities, a missing allocated PV being recreated from memory, and
health inventory consuming stale Ready observations. Guards now distinguish
first publication from later observation, reject lost/replaced owners, retain
the original same-template ReplicaSet UID, and verify actual retained native
processes/probes on workload inventory reads. A legitimate pending frozen
template remains readable using the original Pod's captured configuration;
read verification cannot launch an actor or claim successor readiness.
Final integrated and strict full-script verification is still pending.

### R11: Account rollout passed, endpoint derivation defect exposed

R11 retained at `/private/tmp/rtk-deployment-lifecycle.O1Ijvz/events.jsonl`
used original plan `cd3595df8bbd2c51739c87f57bea7c2b2ad2a2aa68aa42be46f30e19c1ba7e1b`.
Both fresh and original-parent preflights returned GO, the intentional stop
preserved its original generation, all four native migration Jobs succeeded,
and the actual Account Manager rollout passed through the shared raw TCP
transport. Final integrated guards and native TCP checks passed in 23.768s.

The next isolated boundary stopped before CertIssuer launch: its external TCP
adapter read a derived endpoint directly from `cfg.Values`, while the maintained
bootstrap resolves it through `deploymentEndpointValues`. The adapter must reuse
that same resolver; changing environment inputs is unnecessary. The retained
resume log is `/private/tmp/rtk-isolated-lifecycle-1834191751.log`, with private
native metadata/logs at `/private/tmp/rtk-isolated-create-evidence-3455667558`.
Full closure/health acceptance has not yet been reached.

### R12: native OpenBao login and projected-token lifecycle

R12 retained at `/private/tmp/rtk-deployment-lifecycle.FaOPpv/events.jsonl`
again passed fresh preflight, the intentional original-generation stop, recovery
preflight, all four native migration Jobs and Account rollout. Its exact plan
was `109306261ea319b487253af754d2720611759fc3b3b471112d2267a94d3cdd95`.
The endpoint regression first reproduced the missing derived hostname, then
passed in the combined 21.818s focused run. Independent review confirmed the
original resource-owner, child-observation and input-binding gaps were closed.

The native CertIssuer process then exited with OpenBao Kubernetes login HTTP
403. The private resume log is `/private/tmp/rtk-isolated-lifecycle-1228695863.log`;
status and native logs are at `/private/tmp/rtk-isolated-create-evidence-952443521`.
A small native OpenBao/Kubernetes API compatibility test is being used to
identify the rejected protocol boundary before another full run. Infrastructure
container logs are now retained before fixture cleanup as private diagnostics.

The follow-up lifecycle audit found that projected Kubernetes JWTs were copied
once, without kubelet rotation. The selected 900s projection must be renewed
under the same original Namespace/ServiceAccount owners and declared audience/
TTL, rather than extending its lifetime. That test-boundary behavior is being
completed for initial OpenBao/PKI and generic native Jobs/Deployments. It does
not renew or replace managed PKI identities. Full closure/health is still pending.

### Native authentication and token-rotation verification before R13

The native auth test reproduced the exact 403 in 10.19s. The actual OpenBao
2.5.4 request omitted both TokenReview TypeMeta fields; the typed isolated API
rejected it with HTTP400. The endpoint now defaults omitted TypeMeta while
rejecting explicitly contradictory versions/kinds. Actual CertIssuer and
Controller logins then passed in 10.24s without changing roles, audiences, JWT
validation or deny-only policies. The complete standalone API suite passed in
1.691s, including original-owner, signature, audience, RBAC and Lease CAS checks.
No corresponding relaxation was needed in native Lease or cleanup operations.

Shared projected-token rotation now follows declared Pod projections for
initial OpenBao, initial PKI and generic native Jobs/Deployments. It retains the
original signer, Namespace UID, ServiceAccount UID, audience and TTL, atomically
updates only the actual token file, and verifies unchanged CA hashes and file
ownership/mode. Original projection workers stop after their actual Pod is
retired and before volume deletion. Read verification detects rotation failure;
private infrastructure/rotation diagnostics are retained before cleanup.

A forced-due actual Docker-volume check passed in 4.325s without waiting for a
900s expiry. It verified a readonly non-root mount, unchanged CA/0440 ownership,
same signer/owners/audience/900s lifetime, and refusal to adopt a replacement
Namespace with the same ServiceAccount UID. Independent read-only review found
no remaining concrete owner, cleanup or lock-order blocker. Full script closure
and health acceptance still require the frozen R13 run.

Synthetic failure events and native auth rejection logs are consolidated with
0700/0600 permissions at `/private/tmp/rtk-lifecycle-diagnostics-20261122`.

### R13: native listeners passed, pending-update read equivalence

The frozen R13 run retained at
`/private/tmp/rtk-deployment-lifecycle.rCPGif/events.jsonl` passed both complete
preflights, the original intentional interruption, all four migration Jobs,
Account rollout and both actual CertIssuer/Controller native rollouts. The
pre-run integrated batch, including native auth/TCP/rotation checks, passed in
39.260s. Native OpenBao authentication is no longer blocked by the fixture API.

The next formal stage, `certissuer-initial-auth-separation`, completed admission
and wrote its exact update; the test observation guard rejected the subsequent
read as outside its captured or pending successor. Its reverse raw object
comparison includes observed server state that is not desired configuration.
The regression is being reproduced with maintained listener rendering, the
actual file-backed API defaults, the official compiler and its exact update
body. Original UID/body/child ownership checks remain required; no live
configuration or identity change is authorized by this fixture repair.
The private resume log is `/private/tmp/rtk-isolated-lifecycle-4111909005.log`,
and retained native/status evidence is
`/private/tmp/rtk-isolated-create-evidence-3208630952`. Final closure and health
have not yet been reached.

### Read observation and launch authorization separated before R14

The maintained renderer/compiler/API regression reproduced the legal persisted
initial-auth update rejection in 2.004s. The fix removes desired-template and
pending-plan judgments from read observation. Reads require the original
controller ID/UID and non-deletion, plus unchanged captured Pod/ReplicaSet
identity/body, actual native processes/probes and original input bindings.
A changed desired template remains observable without adopting or executing it.
New generation launch still requires the original admitted frozen child through
`m.admission`; a successful read grants no launch authority.

The focused observation regressions passed in 5.028s; output is retained at
`/private/tmp/rtk-lifecycle-r14-observation-focused-20261122.log`. Independent
read-only review found no concrete blocker in this separation or the immediately
following original-container retirement/new-container handoff. R14 runs the
unchanged complete formal-script path; closure and full health are still pending.

### R14: initial auth handoff passed; native ceremony boundary completed

R14 retained at `/private/tmp/rtk-deployment-lifecycle.NO7GWR/events.jsonl`
passed both complete preflights, intentional interruption, native migration and
initial application rollouts, and the actual initial CertIssuer auth separation
and replacement rollout. It next reached the first native encrypted ceremony.
The isolated Docker bridge still accepted only capabilities/registrar operations,
so it rejected the maintained `pkiceremony` recipe before launching it.

The bridge now supports the exact offline generate, Root self-sign,
parent-bound intermediate sign and CRL commands against the selected immutable
native image. It retains native digest/crypto validation, private input/path
checks, absent output protection and verified owned-CID cleanup. Actual native
cryptographic cycle checks passed in 3.30s; the final focused batch passed in
4.861s at `/private/tmp/rtk-lifecycle-native-ceremony-final-20261122.log`.
Independent read-only review found no concrete blocker.

The formal executor now creates private per-invocation stdout/stderr diagnostics
beneath the selected store before the native process starts, preserving errors
even when no ceremony output is produced. A regression first proved lost logs
in the original implementation, then passed in 0.38s after the repair. Canonical
producer/consumer paths are documented in deployment architecture and secrets
governance. Existing output and earlier attempt logs are never overwritten.
Frozen R15 repeats the complete official scripts; final closure/health remain
pending.

### R15: native Root ceremony passed; full declared token projection

R15 retained at `/private/tmp/rtk-deployment-lifecycle.CwaSjg/events.jsonl`
passed both preflights, intentional interruption/resume, native initial services
and initial auth separation, and the actual encrypted Root ceremony. Private
per-attempt native ceremony logs were retained. The next Service Root trust
stage reached the managed Account Manager rollout and exposed another shared
projection shape: the maintained custody volume declares both `openbao.jwt`
and `kube.jwt` with separate audiences, plus `ca.crt`, while the first rotation
adapter supported one token per volume.

The shared projection model is being corrected for the entire declared token
set, with one atomic generation and unchanged CA/permissions/owner identities.
The audit includes the normal Kubernetes-injected 3607s projection declaration;
it must be honored rather than rejected by an invented one-hour fixture cap.
No declared lifetime or environment value is changed. The exact maintained
Account renderer and actual Docker projection form the focused reproduction.
The private resume log is `/private/tmp/rtk-isolated-lifecycle-251697524.log`;
native evidence is at `/private/tmp/rtk-isolated-create-evidence-2698931573`.
Original closure/full health remain pending.


### R16: declared token set passed; Docker repository aliases

The maintained Account two-token projection and actual Docker volume tests
passed in 12.603s; standalone TokenReview lifetime/owner/signature checks passed
in 0.688s. Both declared audiences rotate as one atomic `..data` generation;
CA bytes, readonly mounts, ownership and original Namespace/ServiceAccount UIDs
remain unchanged. No artificial one-hour maximum is imposed on declared TTLs.
Independent review found no concrete publication or cleanup blocker.

R16 retained at `/private/tmp/rtk-deployment-lifecycle.391qvK/events.jsonl`
passed fresh GO, the intentional interruption, original-parent GO and all
initial native rollouts. Original plan remained
`a10a5943a7eafa917713b215c0af1025a397e7f0470539d96d262334aaacc6f1`.
Service Root trust advanced past the token-projection boundary, then rejected
an Alpine initializer before launch: Docker reports `alpine@<digest>` while
the fixture compared it directly against normalized `library/alpine@<digest>`.
The existing shared repository normalizer must be applied to both sides while
retaining exact digest/platform/config verification. Full run elapsed 754.015s;
closure and health remain unpassed. Resume log:
`/private/tmp/rtk-isolated-lifecycle-1591469809.log`; native evidence:
`/private/tmp/rtk-isolated-create-evidence-4007376445`.

A read-only audit through closure and standard health also confirmed two shared
fixture API gaps before another full attempt: conditional original bootstrap
Secret deletion and `--selector` aliases for Pod lists. Regression drafts use
the formal copy-retirement and owned-server export paths. Repairs preserve the
original stack/session/UID/resourceVersion fences, native equality selector
semantics, and production-owned absence receipts. Historical renewal ConfigMap
retirement and selector-based Pod-GC waits are outside this selected fresh
create/interruption/resume fixture; no unsupported path is claimed as tested.


### R17 pre-run shared transport verification

The image-binding regression reproduced both Docker Hub alias rejections in
2.544s. The fix normalizes selected and observed repositories using the same
maintained helper, retaining the exact selected digest, platform and pinned
native config checks. The optional actual cached Alpine inspect also passes.
Independent review found no actionable issue.

The conditional Secret-retirement and selector regressions reproduced their
original failures in 3.648s. All six shared API transport tests then passed in
13.751s, exercising the actual formal copy-retirement/export selectors and
preserving UID/resourceVersion, foreign owners, dry-run and negative cases.
The final combined batch, including actual Docker binding and private native
ceremony logs, passed in 13.632s. Logs:
`/private/tmp/rtk-r17-image-repository-red.log`,
`/private/tmp/rtk-r17-secret-selector-red.log`,
`/private/tmp/rtk-r17-secret-selector-green.log`, and
`/private/tmp/rtk-r17-final-focused-green.log`.

Frozen R17 runs the entire maintained scripts again. Full result is pending at
`/private/tmp/rtk-deployment-lifecycle.rpEnVM/events.jsonl`.


### R17: managed Account rollout passed; provider OCI fixture completeness

R17 passed the actual managed Account Manager rollout and both PKI listeners
at Service Root trust. The subsequent formal workload acceptance rejected the
Alpine initializer because its actual selected registry metadata was not in the
isolated input set. The earlier input audit covered four native RTK publications
but omitted native provider initializers. Full run elapsed 783.278s; final
closure and health remain unpassed. Resume log:
`/private/tmp/rtk-isolated-lifecycle-389711489.log`; native evidence:
`/private/tmp/rtk-isolated-create-evidence-2949951206`.

The fixture producer was checked against its maintained inputs: it inherits
baseline Alpine 3.20 (`d9e853e8...`) and official EMQX 5.8.7 (`556aea6d...`).
Exact index and descriptor-selected amd64 child bytes were fetched read-only,
SHA/size verified and matched to the existing cached image configs. The actual
selected image refs remain unchanged. Earlier cached Alpine 3.22 bytes are real
but do not establish readiness for the selected 3.20 initializer.

The pre-run audit is being extended to every existing selected publication and
provider pin, checking the complete original content-addressed manifest graph
before any CLI/provider execution. The new regression first demonstrated that
missing, missing-child and changed initializer metadata were ignored. Native
verification also exercises the maintained OCI resolver against the actual
selected initializer and its Docker config. No runtime digest acceptance is
weakened and no missing real OCI metadata is synthesized.


### R18 pre-run OCI completeness verification

The initializer-completeness regression reproduced the omitted provider input
in 1.140s, including absent initializer, absent platform child and changed raw
metadata. The audit now covers all already-selected publication/provider pins
before CLI execution and retains exact hashes, platform and config evidence.
A first native test invocation rejected a mismatched temporary root; its log is
retained separately at `/private/tmp/rtk-r18-runtime-oci-inputs-temp-scope.log`.
Using the same explicit `TMPDIR=/private/tmp` as the formal lifecycle driver,
the combined completeness/production-OCI/native-image batch passed in 3.678s.
Evidence is `/private/tmp/rtk-r18-runtime-oci-inputs-green.log`.
Independent read-only review found no actionable issue. No source, image or
configuration changes occur during frozen R18; full result remains pending.


### R18: Account acceptance passed; synthetic consumer-policy omission

R18 passed the managed Account/CertIssuer/Controller rollouts, complete
Service Root trust acceptance and original 20-resource child closure. Both OCI
omissions are resolved. It then waited for Service Root bundle receipts before
native activation. The actual registry contained all three maintained early
consumers: account-manager at 10:13:35Z, certissuer at 10:13:49Z and pki-controller
at 10:13:56Z. Native actors remained running; no ACK was manufactured.

The synthetic architecture copier included `PKI_REQUIRED_CONSUMERS_*` but
omitted all five `PKI_REQUIRED_BUNDLE_CONSUMERS_*` inputs. For Service, the
maintained bundle policy selects the three early listeners, while the CRL
consumer policy also includes factory-enroll/API/logingester, deployed later.
The copied configuration therefore fell back to the six CRL consumers and
introduced a false order deadlock. This is missing synthetic configuration
inheritance, not a missing native ACK or a request to change environment intent.

After proving the exact isolated CLI/plan owner and that every parent journal
entry was completed at a read-only ACK wait, SIGINT safely stopped only that
CLI. The standard failure/cleanup path retained original state diagnostics;
run elapsed 1194.834s. Events:
`/private/tmp/rtk-deployment-lifecycle.lUSb1D/events.jsonl`; resume:
`/private/tmp/rtk-isolated-lifecycle-544770754.log`; retained native evidence:
`/private/tmp/rtk-isolated-create-evidence-2576360318`.
A read-only registry snapshot is retained at
`/private/tmp/rtk-r18-native-ack-readonly-20261122/registry-public-status.txt`.

The fixture key selection is being corrected for both consumer-setting
families across every managed PKI domain. A regression resolves the copied
settings and compares all ten fields against maintained baseline values.
No configured consumer list, native registry row, key, certificate or receipt
is altered. Closure and full health remain unpassed.


### R19 pre-run consumer-policy verification

The maintained-value regression used the actual four-layer synthetic
architecture merge and formal configuration resolver. It reproduced all five
missing bundle-consumer fields in 1.122s, then passed in 1.169s with all ten
CRL/bundle consumer strings equal to the original maintained baseline. Shared
key selection now derives both families from the same managed-domain list;
no policy value or receipt is rewritten. Independent read-only review found
no actionable issue. Logs:
`/private/tmp/rtk-r19-consumer-inheritance-red.log` and
`/private/tmp/rtk-r19-consumer-inheritance-green.log`.
Full frozen R19 acceptance remains pending.


### R19: native service/application enrollment passed; CSI mode mismatch

R19 advanced beyond the corrected ACK boundary: Service Root/intermediate
activation, native Root CRL, active listeners, server/client enrollment Jobs,
managed core (38 resources), and application-client enrollment (37 resources)
all completed through the formal child paths. The next transport-client stage
wrote its 14 resources but waited for `mqtt-pki-data` to become Bound.

The actual selected StorageClass `linode-block-storage-retain` explicitly uses
`volumeBindingMode: Immediate` and `linodebs.csi.linode.com`. The isolated CSI
controller nevertheless required every claim to have a written consumer,
without reading StorageClass policy. The native OpenBao-backed enrollment Jobs
did not consume that transport data claim, so this invented fixture gate
blocked a claim that native Immediate provisioning would bind immediately.

Only the exact isolated CLI was interrupted at its observed read-only PVC wait;
standard cleanup retained journals and native evidence. Run elapsed 2112.481s;
events `/private/tmp/rtk-deployment-lifecycle.cHRCPr/events.jsonl`; resume
`/private/tmp/rtk-isolated-lifecycle-3455087271.log`; retained native evidence
`/private/tmp/rtk-isolated-create-evidence-513647399`. Original closure and full
health remain unpassed.

The CSI model is being corrected to follow the original selected StorageClass:
Immediate/default Immediate binds written claims without a consumer;
WaitForFirstConsumer keeps its declared-consumer requirement. Original class,
claim and PV identity/semantics remain fenced, and missing allocated resources
must not be recreated, including StatefulSet-generated claims.

The next fresh isolated native run uses one shared 90m execution window for
initial create and original-parent resume, and a 90m outer test bound. The
measured successful prefix is about 30m before remaining native transports,
application startup, closure and full health; the former 45m test ceiling could
preempt that verification. This changes only test invocation parameters before
the next fresh qualification. Maintained environment timeouts, certificate/JWT
lifetimes, existing operation deadlines and retry rules are unchanged.


### R20 pre-run StorageClass and native MQTT verification

The focused CSI regression reproduced the concrete mode/ownership defects in
1.118s, then the complete focused claim family passed in 1.145s. The model
follows the original class's binding mode, provisioner and reclaim policy,
normalizes native Immediate/Delete defaults, and keeps initially absent class
Pending. Original class UID/semantic body and allocated claim/PV identities
remain fenced before StatefulSet template expansion; deleted allocated claims
or PVs are not recreated. Logs:
`/private/tmp/rtk-r20-storageclass-red.log` and
`/private/tmp/rtk-r20-storageclass-green.log`.

Independent review found no blocking CSI issue. It also confirmed the actual
upcoming managed MQTT target is `Deployment/mqtt-pki` with loopback Erlang node,
not the legacy StatefulSet/headless cluster: its native entrypoint, exact Service
aliases, shared sandbox network, ConfigMap subPath/runtime Secret/PVC/emptyDir
mounts and declared TCP/HTTP probes are supported. Final `go vet` and shell
syntax/whitespace checks passed before frozen R20. Static log:
`/private/tmp/rtk-r20-go-vet-20261122.log`.
Full official-script original closure and standalone health remain pending.


### R20: Immediate transport PVC passed; native API emptyDir translation

R20 passed both preflights/interruption/resume, the complete Service lineage,
managed core and application client enrollment, and all 14 transport-client
resources through acceptance and original child closure. The corrected
Immediate binding behavior eliminated the prior MQTT PVC wait.

The next MQTT Root trust stage started the actual API process, which exited
with `mkdir /var/lib/video-cloud-service/private: permission denied`. Its
original native log is
`/private/tmp/rtk-isolated-create-evidence-1952061507/native-c1a6ebbe56df100cb443d25ac81ed2a7af4f100467202a18d63e779b65082a99.log`.
The run failed normally in 2115.838s; events:
`/private/tmp/rtk-deployment-lifecycle.3MwXVI/events.jsonl`; resume:
`/private/tmp/rtk-isolated-lifecycle-2311235731.log`. Full closure/health remain
unpassed.

Source tracing confirmed the maintained API Pod declares UID/GID 10001 with no
fsGroup, and OpenBao custody translates service identity storage into
`emptyDir: {medium: Memory}`. The isolated helper instead creates a Docker
volume with root-owned 0755 permissions and changes root group only when a Pod
fsGroup is present. This differs from native emptyDir setup. The Kubernetes
[emptyDir implementation](https://github.com/kubernetes/kubernetes/blob/v1.33.0/pkg/volume/emptydir/empty_dir.go#L45)
declares its native directory permissions and applies its setup/ownership logic.
The actual maintained renderer, custody conversion, unchanged user/security
translator and Docker mount path form the focused reproduction; no environment
user, group or state path is being rewritten.

Retained fixture diagnostics now also correlate controller/Pod/template/child
IDs and recorded native container IDs with declared security context, volumes,
mounts, image and entrypoint. Environment values, Secret data and command
argument bodies are omitted; each structural record is private 0600 beside
native logs. These diagnostics are observations and do not create any native
identity, receipt, ACK or readiness.


### R21 pre-run native filesystem semantics verified

The actual maintained API renderer/custody projection reproduced the exact
permission errno in 2.812s. New owned emptyDir roots now use native kubelet
initialization, Memory tmpfs and declared size limits; original user/group and
private PVC files are unchanged. Actual API writes passed in 3.247s with root
0:0/0777 and private UID/GID 10001 with directory0700/file0600.

A cheap sequential native probe exposed Docker local tmpfs unmounting after
the final container mount exited. Owned no-network holders now preserve the
same volume through init/main, with exact owner/volume/image/network checks at
retirement and cleanup. Cross-container retention passed in 4.036s. Independent
review also caught the later maintained Device API `subPath: private` before
another full run. The native Device renderer and actual initializer reproduced
the RO-only adapter rejection in 6.347s; clean declared Memory subpaths now use
Docker Engine confinement, with native escaped-symlink refusal. That test passed
in 7.284s.

The final combined native volume/readonly ConfigMap/original retirement batch
passed in 9.853s, including holder stop at the original process-retirement
boundary. Existing PVC bytes, ownership and private file permissions remained
unchanged. Logs:
`/private/tmp/rtk-r21-emptydir-red.log`,
`/private/tmp/rtk-r21-emptydir-lifetime.log`,
`/private/tmp/rtk-r21-emptydir-subpath-red.log`,
`/private/tmp/rtk-r21-emptydir-subpath-green.log`, and
`/private/tmp/rtk-r21-final-native-volumes-green.log`.
Independent read-only review found no residual blocking emptyDir/subpath or
diagnostic privacy issue. The following section records the frozen R21 result.


### R21 result and R22 Pod baseline correction

R21 passed the actual first MQTT Root consumer rollout: both API and
LogIngester native processes and the 17-resource child acceptance completed.
The next MQTT intermediate rollout was rejected by the isolated runtime's raw
Pod baseline comparison, before launching the successor. Official compilation
normalizes omitted writable mounts to `readOnly: false`, while its original
written object and the cached native generation preserve the omission. Both
maintained consumers omit that field on `logger-spool`; the raw digests differ
without any configuration or native process drift.

Events: `/private/tmp/rtk-deployment-lifecycle.Fmw9k7/events.jsonl`;
resume: `/private/tmp/rtk-isolated-lifecycle-1892312230.log`;
private native diagnostics: `/private/tmp/rtk-isolated-create-evidence-2925494479`.
R21 failed normally in 2228.817s; original closure and standalone health were
not reached. Its original plan was
`254846f89e1695456dd57dd3446d3c74811cd6b54b1ab427c8aa0cbcfd8531ee`.

The maintained API/LogIngester renderers and official `deploymentplan.Compile`
reproduced the same failure in a focused regression (1.224s). Generic generation
replacement and initial handoff now compare exact Pod bodies through the same
compiler projection on both sides. Comparison does not accept extra fields or
changed image, environment, security context, mount source or readonly mode;
original owner UID, child authorization and native process proofs stay separate
and mandatory. No maintained environment settings, identities or data changed.
R22 full acceptance remains pending.


### R22 pre-run custody projection coverage

A read-only audit of the remaining actual-script path found the next concrete
fixture gap before another full run: after MQTT intermediate trust, the
OpenBao lineage publishes public custody trust and requires existing running
clients to read the new snapshot. Generic ConfigMap mounts were static, and
the strict unchanged-input guard correctly rejected their changed source.
The existing OpenBao bootstrap-session-only projector does not cover these
client mounts.

The new narrowly scoped updater accepts only the same original custody
ConfigMap UID, exact canonical public transport data and its written original
child. It preserves the running container/Pod/host child, validates unchanged
other inputs and actual owned readonly mounts, and performs one native
`..data` switch before advancing the captured snapshot. It produces no Ready,
ACK, identity or deployment receipt. Normal template updates continue through
the existing rollout admission.

Actual native bootstrap-to-overlap (including the managed CA file) and
managed-only publication, both idempotent replays, readonly enforcement,
foreign-owner rejection and stale-preimage rejection passed in 6.077s. A shell
conditional typo caught by the replay test was corrected; its trace is
`/private/tmp/rtk-r22-custody-shell-replay.log`. The final combined baseline,
original owner/retirement/observation and native custody batch passed in
11.438s: `/private/tmp/rtk-r22-final-native-focused.log`. Independent read-only
review found no blocking helper or hook issue. Full R22 acceptance is pending;
these focused results do not establish closure or health PASS.


### R22 result: later managed MQTT launch boundary

R22 passed both full preflights, deliberate interruption and original-parent
resume, all four native database Jobs, Account Manager/Service core, MQTT Root
and intermediate trust, the actual custody overlap-projection barrier,
OpenBao Root/intermediate trust, Device Root trust/temporary identity retirement,
App Root/intermediate trust, and transport issuer/server enrollment. The
normalized Pod comparison and live custody ConfigMap refresh both passed in
the complete official-script path.

It then failed normally at `kubernetes/transport-managed-hosts` on
`Deployment/video-cloud-dev-video-cloud/mqtt-pki`. The latest generation
retained two successful native initializers but no recorded main container;
this does not yet establish an actual EMQX application failure. The official
readiness failure is being traced through the native launcher before another
full run. Complete closure and standalone health remain unpassed.

R22 elapsed 3869.786s. Events:
`/private/tmp/rtk-deployment-lifecycle.W15S0E/events.jsonl`; resume:
`/private/tmp/rtk-isolated-lifecycle-688073035.log`; final diagnostics:
`/private/tmp/rtk-isolated-create-evidence-2759225533`. Original plan:
`26fc726f0f14430e030fa582bfced18e4bb34bd2e3ccb06c0463daee73f89619`.

The next isolated run has a 120-minute test window selected before fresh GO:
the newly exercised valid native prefix already took 64 minutes, leaving too
little of the old 90-minute ceiling for managed OpenBao restart, application
finalization and standalone health. Initial create and all original-parent
resume calls still share one unreset deadline. Maintained environment timeout,
identity, certificate/JWT TTL and production settings are unchanged. Private
structural diagnostics now retain the first native launch error as well as
container IDs, so a later generic inventory failure cannot erase that cause.


### R23: exact maintained image file target and native copy-up

The managed MQTT failure was reproduced without the expensive prefix. Both
successful initializers preceded a Docker main-container mount failure: the
selected MQTT image already contains `/opt/emqx/etc/base.hocon`, and Docker's
volume copy-up attempted to treat that existing file target as a directory.
The native daemon returned code 125 with `safe-mount: not a directory`.
Earlier single-file tests mounted an absent `/tmp` target and missed this case.

An exact maintained-path native test reproduced that failure. The same original
ConfigMap bytes, UID/GID 1000 and readonly file mount succeeded with
`volume-nocopy`; the actual MQTT file test subsequently passed in 1.47s. Shared
native mount translation now disables image copy-up only for prepared Docker
volumes, preserving their explicit projected/emptyDir content. Bind-backed PVC
arguments and all original readonly/subpath guards remain unchanged.

Broader maintained managed-host/final-application checks also exercise the
selected actual image, user, security, environment, mount and command
translators. Their fixture uses the actual custody projection, StatefulSet
claim expansion, per-source ConfigMap file lists and combined earlier/final
rendered inventory; it does not claim native Ready or ACK. Early fixture-only
image/inventory gaps were corrected without changing runtime permissions.
Private logs include `/private/tmp/rtk-r23-maintained-mount-red.log` and
`/private/tmp/rtk-r23-maintained-mount-green.log`. Independent read-only review
found no blocking mount, diagnostic-privacy or fixed-window issue. Full R23
acceptance remains pending.

R23 final combined native regression passed in 20.971s, including exact MQTT
file-target mounting, maintained host/application translators, emptyDir
permissions/subpaths, ConfigMap publication/replay and original identity guards:
`/private/tmp/rtk-r23-final-native-focused.log`. `go vet ./rtk-cloud`, shell syntax
and diff checks passed. The frozen complete official-script run is now active;
no complete-flow PASS is claimed until original closure and independent health.


### R23 result: native MQTT boot and observation lifecycle

R23 passed the same complete prefix through transport server enrollment. The
managed MQTT main containers both launched with the exact retained CIDs; the
existing-file copy-up error did not recur. EMQX then started SSL8883/dashboard
listeners and aborted with quicer `nif_library_not_loaded`. Native stdout is
retained in the final private diagnostic directory. The Kubernetes model had
published Ready=True, then converted the later runtime/probe failure into a GET
command error instead of publishing a truthful negative runtime observation.
The official script stopped with `deployment.access.resource` for mqtt-pki.
Both native-library startup and shared observation-state handling are under
repair; original closure and standalone health still have not passed.

R23 elapsed3912.367s. Events:
`/private/tmp/rtk-deployment-lifecycle.GArM2m/events.jsonl`; resume:
`/private/tmp/rtk-isolated-lifecycle-1954068968.log`; final diagnostics:
`/private/tmp/rtk-isolated-create-evidence-2580508959`. Original plan:
`2783a0a930a10e06a47b5f2c23af6379eac334d3bbbde9d7b379cabcbcba95d4`.
No maintained settings, identities or data were changed.


### R24: native Erlang execution and truthful negative observations

The actual Docker engine is aarch64 while the selected MQTT image is amd64.
The original included quicer0.2.5 NIF and its shared dependencies are present;
minimal stock Erlang probes reproduced the failure without PKI, DB or data.
Changing only emulator single-mapping mode made the same NIF work, and an
execution-environment probe also started the actual quicer application. Normal
controls and successful comparisons remain private0600:
`/private/tmp/rtk-r24-quicer-mode-interactive.log`,
`/private/tmp/rtk-r24-quicer-mode-embedded.log`,
`/private/tmp/rtk-r24-quicer-single-mapping.log` and
`/private/tmp/rtk-r24-quicer-env-application.log`.

This is consistent with the [Erlang Core Team discussion of JIT dual mapping
under amd64 emulation](https://erlangforums.com/t/segmentation-fault-in-rebar3-bootstrap-amd64-container-arm64-host/4751),
and the local differential probe establishes the behavior of this actual
selected image/engine. The test-only adapter checks both original image/config
digest and actual Docker engine architecture, preserves rendered input maps,
and appends `+JMsingle true` only for that selected amd64 Erlang image on ARM.
Explicit contradictory/ambiguous flags are rejected rather than overwritten.
Production/environment settings, features and image versions remain unchanged.
The driver now requires native library plus application startup before any long
create prefix, retaining executed PASS evidence in `native-prereq.jsonl`.

The shared native API observer now distinguishes exact original identity from
mutable readiness. Pending, HTTP503 and stopped-original-CID cases reproduced
API denial in 3.129s. Observation now publishes only truthful negative status
onto existing original records, never creates a child or promotes Ready, while
UID/spec/CID/image/start/owner and input identity guards remain enforced. Initial
Account/PKI use the same handling. Current process exit and declared restart
policy determine negative Pod status; no native restart is simulated. Complete
combined execution and full R24 acceptance are still pending.


R24 combined focused verification passed in35.522s, including actual native
QUIC library/application startup, owned negative observations, initial
Account/PKI cases, preserved identity guards, mounting and ConfigMap updates.
Cross-review then caught managed OnDelete's separately written Pod not
synchronizing its generic publication flag. The actual publication-method
regression reproduced the issue in5.097s. One flag assignment after successful
owned Pod publication fixed it; repeated sealed-running/ReadyFalse, healthy and
foreign UID/spec/CID cases passed in5.374s. Private logs:
`/private/tmp/rtk-r24-final-native-focused.log` and
`/private/tmp/rtk-r24-ondelete-publication-{red,green}.log`. Final vet, shell
syntax and diff checks passed. Frozen full R24 execution is active; all final
closure and independent health requirements remain mandatory.


### R24 result: full broker child environment boundary

The mandatory native prerequisite passed in2.58s. R24 passed both complete
preflights, original-parent interruption/resume, the full previous native prefix,
MQTT rollout, managed OpenBao replacement, sealed/NotReady reads and original
unseal. Managed-host acceptance then found a MQTT container not running/ready.
Native logs show repeated quicer on-load failure in the real broker process.
The supervisor container did contain the execution-only Erlang flag, but source
`internal/emqxhost/process.go:94–105` deliberately forwards only non-PKI EMQX_*
and PATH/HOME/LANG to its broker child. ERL_FLAGS was filtered out. The minimal
stock-Erlang prerequisite did not exercise that supervisor-to-child boundary.
The next prerequisite must prove complete broker startup and actual emulator
arguments, without changing environment settings or image versions.

R24 failed normally in4069.544s. Events:
`/private/tmp/rtk-deployment-lifecycle.Lemne2/events.jsonl`; resume:
`/private/tmp/rtk-isolated-lifecycle-3135998340.log`; final diagnostics:
`/private/tmp/rtk-isolated-create-evidence-331457448`. Original plan:
`6177baaf0705a26c0d6193800f8b1f727c193a0afa9d51ffbf706ac99e6625e0`.
Original full closure and standalone health remain unpassed. The observer and
OnDelete changes did not hide the native failure; they let the script reach
managed-host acceptance with readable original records.


### R25: complete broker precondition and actual readiness recovery

The selected image's exact source public `vm.args` is1000:1000:0664. The native
startup script copies this file and appends generated arguments; a readonly
mount must preserve original metadata, rather than change the file mode to0444.
The execution-only overlay now preserves all original bytes and metadata and
appends only single JIT mapping. It is mounted readonly with volume-nocopy,
tracked as an original owned projector volume, and uses the unchanged immutable
broker executable. It changes no Pod/environment setting or version.

Direct full-stock control with the unchanged supervisor's filtering reproduced
the native failure. The corrected overlay passed full boot,28.3s continuous ctl
health, live QUIC application/native open, actual main beam `-JMsingle true`,
and the paired generated vm.args containing the mapping. Private0600 evidence:
`/private/tmp/rtk-r25-stock-emqx-1cf75ab32d1f3fbf` and
`/private/tmp/rtk-r25-stock-emqx-overlay-final.log`. The mandatory prerequisite
now exercises this complete boot/filtering/argument boundary instead of only a
short stock Erlang VM.

A further source audit confirmed a reachable recovery defect in the model:
MQTT's explicit rollout Wait precedes StatefulSet/OpenBao's restart. A transient
native probe-down demoted MQTT, but no generic ongoing observer or second Wait
restored its status before managed-host acceptance. Exact original
Ready→HTTP503→HTTP200 and initial Account/PKI recovery cases reproduced the
permanent negative status in7.251s, while pending/stopped/changed-desired cases
kept their intended negative state. The repair refreshes only existing original
status from exact live identity/probe evidence and matching current generation
bindings. It does not create children, restart native processes, refresh
projections or claim a new desired template from old CIDs.

The combined native regression batch passed in 89.639s, including the complete
stock broker precondition, exact readiness recovery, managed OpenBao OnDelete,
ConfigMap projection, emptyDir and native mount guards. `go vet ./rtk-cloud`,
shell syntax and diff checks also passed. Independent cross-review found no
blocker in the execution overlay or status recovery. Private focused evidence:
`/private/tmp/rtk-r25-final-native-focused.log`.

Frozen R25 is executing the official-script lifecycle. Its complete stock MQTT
prerequisite passed in 48.92s, including 26.984s continuous native readiness.
Events are retained at `/private/tmp/rtk-deployment-lifecycle.rDPxFG/events.jsonl`;
`native-prereq.jsonl` records that mandatory precondition separately. Complete
original closure and independent health acceptance remain pending.


### R25 result: managed hosts passed, server-export sandbox launch stopped

R25 passed its full stock MQTT prerequisite and both complete preflights, the
intentional stop, native migrations and Account rollout, all trust-domain
publication, actual managed MQTT/PKI broker startup, original OpenBao OnDelete
restart/unseal, and managed-host acceptance. `transport-managed-hosts` completed
in 228.907s. Managed-only custody transport projection then completed in 17.910s;
API PKI server enrollment completed in 36.826s.

The next original stage, `server-custody-video-cloud-api-pki`, stopped while
launching the export Deployment's native sandbox before any application process
was created. Private metadata records `native Deployment generation pod-network
unavailable`. The generated original Pod name is 65 bytes; the native adapter
passed it directly as Docker's UTS hostname instead of using kubelet's hostname
normalization. A minimal native reproduction and remaining-tail audit are in
progress before another full execution. No completed deployment or health PASS
is claimed.

The complete run failed in 4137.303s. Original plan:
`180daa010847d3cddd14f017443c20ca47a2d2d7096925eff5c45a97d20d6717`.
Events: `/private/tmp/rtk-deployment-lifecycle.rDPxFG/events.jsonl` (also preserved
as `/private/tmp/rtk-lifecycle-diagnostics-20261122/r25-events.jsonl`). Resume:
`/private/tmp/rtk-isolated-lifecycle-820361513.log`; final private metadata and
native logs: `/private/tmp/rtk-isolated-create-evidence-1837909135`. Maintained
settings, real environment stores, identities and data remain untouched.


### R26 preparation: shared hostname and bootstrap-Secret retirement boundaries

The exact selected native image reproduced Docker's UTS hostname failure:
65-byte original API exporter Pod name returned exit125; its kubelet-normalized
63-byte hostname launched successfully. The maintained App API exporter has a
69-byte name; Account's shorter name already worked. The focused actual native
launcher suite reproduced both long-name failures and discarded infrastructure
stderr in 8.076s. After the shared hostname/stderr correction, all three
maintained exporter holders, original Pod/ReplicaSet/UID/downward API guards,
private0600 stderr retention, and hostname edge cases passed in 8.284s. Evidence:
`/private/tmp/rtk-r26-hostname-native-boundary.json`,
`/private/tmp/rtk-r26-hostname-focused-red.log`, and
`/private/tmp/rtk-r26-hostname-focused-green.log`.

The remaining-tail audit found a separate deterministic model gap before
repeating the expensive prefix: finalization legitimately deletes the original
bootstrap Secret before retiring the six product preparation actors, but native
inventory previously rejected every missing captured Secret. The repair is
being restricted to the same original captured Secret and completed production
retirement/finalization evidence; it must permit retained observation and
explicit stopping without adopting another owner, restoring a Secret, launching
an actor, or granting new readiness from missing input content. Namespace-copy
retirement precedes global finalization and therefore uses its own exact
completed copy-retirement receipt. Primary deletion additionally requires actual
native finalization and original key/certificate custody tombstone hashes.
Focused proof and combined verification are pending; no R26 full run has started.


The retirement regression first reached the actual missing-input rejection in
16.687s after fixture-only setup corrections. Its source/copy/explicit-retire/
probe-down cases failed at original captured-input verification while hard
negatives, dry-run and stale-RV cases passed. The final fixture uses the formal
compiler's canonical Secret body and an original execution with no unrelated
pending provider stage, so post-closure verification follows genuine completed
entries. After the missing-only original-proof guard, all retirement cases
passed in 17.592s. The proof reader reproduces the selected native serializer's
compact JSON plus one newline; it reads the exact cached original parent after
closure and checks the admitted child, UID, body, receipt and custody hashes.
Original deployment retirement also rechecks captured inputs before stopping.
Independent review found no additional blocker. Evidence:
`/private/tmp/rtk-r26-bootstrap-retirement-red5.log` and
`/private/tmp/rtk-r26-bootstrap-retirement-green.log`.

Combined native verification is executing before the next full source freeze.
The complete stock broker prerequisite will run once in the strict driver;
unchanged broker boot is not duplicated in this combined boundary batch.


R26 combined native verification passed in 61.227s, including actual maintained
exporter launches and authenticated bootstrap input retirement. `go vet`, driver
syntax and diff checks passed. Maintained environment configuration and CI
workflows have no diff. All Go/script sources are frozen for full R26, executing
through `scripts/test-deployment-lifecycle.sh`. Its private events are
`/private/tmp/rtk-deployment-lifecycle.L2UQ1Q/events.jsonl`; outer log:
`/private/tmp/rtk-complete-script-lifecycle-r26-20261123.log`. Original closure and
independent full health acceptance remain pending.


### R26 intentionally stopped: current-health cutoff mismatch found early

A read-only full health audit established a deterministic fixture mismatch before
repeating the long native prefix. Standard post-deploy health passes `now` to
committed-custody inspection; the isolated recipe matcher incorrectly required
that cutoff to remain in the future. The exact selected native implementation
requires a nonzero cutoff, always inspects the actual current identity, and
adds future-validity inspection only when the requested cutoff is later.
The cutoff is an observation horizon, not the Job's execution deadline. Both
final create acceptance and the independent health shell use this same path.

R26's full stock prerequisite passed in 50.19s, followed by fresh preflight GO
and the deliberate original-generation create stop. The unique isolated
read-only recovery CLI was then interrupted with SIGINT after its complete
command/PID/group/parent were verified. No environment process or provider was
targeted. The driver stopped normally through its failure-retention/cleanup path
in 360.937s; this is an intentionally aborted run, not full-flow acceptance.
The original event log remains
`/private/tmp/rtk-deployment-lifecycle.L2UQ1Q/events.jsonl` and a retained copy is
`/private/tmp/rtk-lifecycle-diagnostics-20261122/r26-events.jsonl`.

R27 preparation extends the maintained custody recipe regression with future,
current and elapsed nonzero cutoffs plus an invalid zero cutoff. Original
owner/recipe/image/credential bindings and bounded Job deadlines remain required;
actual native identity expiry is never replaced by fixture readiness.


The R27 custody regression reproduced the current-cutoff rejection in 1.199s.
The repair changes only the isolated recipe's unsupported future-time predicate
to the native nonzero predicate. Future/current/past cutoffs, zero rejection,
original image/service-account checks and the affected custody suite passed in
1.228s. `go vet`, driver syntax and diff checks passed; independent review found
no blocker. Private evidence: `/private/tmp/rtk-r27-custody-cutoff-red.log` and
`/private/tmp/rtk-r27-custody-cutoff-green.log`.

Frozen full R27 is executing with events at
`/private/tmp/rtk-deployment-lifecycle.lpYnJC/events.jsonl` and outer log
`/private/tmp/rtk-complete-script-lifecycle-r27-20261123.log`. Full original
closure and independent health are pending. The read-only remaining-tail/health
audit established no other concrete selected-path blocker.


### R27 result: both native API exports passed, application CRL Job stopped

R27 passed both complete preflights, intentional interruption and same-parent
resume, native Account/migrations and all prior domain/managed-host boundaries.
Both API PKI and App API PKI server enrollment, actual native export-holder
launch, `export-server`, original Deployment retirement and serving Secret
publication completed. This verifies the shared kubelet hostname correction in
the actual official-script path.

The next stage, `application-initial-crls`, stopped on its first FactoryEnroll
Job before any container was launched. The native Job log was empty and outer
migration-wait diagnostics overwrote the inner concrete error with `scope`.
The shared Job security adapter still required explicit UID/GID, while these
maintained Job templates legally inherit their selected image's user. The
Deployment adapter already resolves that same image metadata; the Job path's
projection and init/main launch callers must share that existing resolver.
All application CRL envelopes will be checked before another expensive prefix.

R27 failed in 4483.540s. Original plan:
`1bb731e7d50b32ee6607b60c0bc8f719a15a75be4acdcdf41e0cf9999efa649c`.
Final private metadata/logs: `/private/tmp/rtk-isolated-create-evidence-1516765942`;
resume log: `/private/tmp/rtk-isolated-lifecycle-3093350551.log`; events:
`/private/tmp/rtk-deployment-lifecycle.lpYnJC/events.jsonl` (retained copy:
`/private/tmp/rtk-lifecycle-diagnostics-20261122/r27-events.jsonl`). The observed
fixed CLI SHA-256 was
`2d54d76a405ceae34647a4aaa513f607c35eabe5895e33d7b9c27187c85dd13b`.
Original closure and independent health were not reached. Real environment
settings, identities and data remain untouched; Dev rollout remains manual.


### R28 preparation: shared native Job execution and concrete diagnostics

The maintained seven application CRL Job family reproduced the same missing
image-user resolution at volume preparation before native startup. Both volume
projection and init/main execution now reuse the existing native Deployment
resolver on cloned execution envelopes; original admitted Job definitions stay
unchanged. The short native matrix uses the actual maintained Jobs, projected
mounts and selected immutable image, checks process IDs independently against
original declarations or the observed image default, and runs the declared
permission initializer. A separately named copied control covers explicit user
overrides. Its custody trust ConfigMap is generated by the maintained renderer,
not fabricated bootstrap success.

Forwarded waits now retain the first actual native error rather than replacing
it with the migration scope label. Pre-container failures are appended once to
the same original Job's private diagnostic log. Unsafe UID components, symlink
or non-private directory/file sinks are rejected with the original cause retained.
Boundary negatives reproduced these writes before the guards were applied.

The final affected suite passed in 44.619s (native Job matrix 43.50s: nine actual
containers across seven maintained Jobs plus the copied control). `go vet`,
driver syntax and diff checks passed. Evidence:
`/private/tmp/rtk-r28-job-final-green.log`; diagnostic counterexamples:
`/private/tmp/rtk-r28-diagnostic-boundary-red.log` and
`/private/tmp/rtk-r28-job-matrix-and-parent-red.log`. Independent review found no
remaining blocker in these narrow changes. The strict driver now requires both
the unchanged full native MQTT broker prerequisite and the maintained Job matrix
before the long create prefix; neither may be skipped.

Frozen full R28 is executing through the strict official-script driver, with
private events `/private/tmp/rtk-deployment-lifecycle.Okk0v4/events.jsonl` and
outer log `/private/tmp/rtk-complete-script-lifecycle-r28-20261123.log`. Original
closure and independent full health acceptance remain pending. No real
environment setting, identity or data was changed; Dev rollout remains manual.


### R28 result: all native CRL Jobs passed; final broker worker rejected configuration

Both complete preflights, expected interruption and same-parent resume passed.
Native Account/migrations, all trust domains, managed MQTT and OpenBao
restart/unseal, both actual API exports/retirements and serving Secret publication
completed. All seven real application CRL Jobs reported `Complete=True`, including
the earlier failing FactoryEnroll Job. This verifies the shared native Job fix
through the actual official-script path, not just the short envelope matrix.

The next `managed-application-owners` stage applied all 59 resources and completed
FactoryEnroll rollout, then stopped at MQTT PKI readiness. EMQX itself started
all listeners; its `pkibroker` sidecar exited with `cloud handoff evidence
unavailable; retain the fence`. The exact selected native source returns that
error from EMQX client configuration validation before any DB, PKI lease or
network request. Final template/Secret inputs are under investigation; increasing
a timeout or loosening readiness would not repair this startup rejection.

R28 failed in 4929.139s; full closure and independent health were not reached.
Original plan `4f97ba93e292550e261611ba00cec21a3bce2ae4a17ee4fcb4dbbf1e00bd00e9`.
Events: `/private/tmp/rtk-deployment-lifecycle.Okk0v4/events.jsonl`; resume log:
`/private/tmp/rtk-isolated-lifecycle-235513055.log`; final private metadata and
native logs: `/private/tmp/rtk-isolated-create-evidence-2350291800`. The final
worker CID was `dc652caaa6001f136a5e6b435ef3f80d0de50cb73a13ed557e6cc43b287655b7`.
All processes from this run are closed. Real environment settings, identities
and data remain untouched; Dev rollout remains manual.


### R29 diagnosis: unrelated handoff flag cleared required broker credentials

The selected fixture correctly leaves the optional Account Manager handoff
worker disabled. The shared `video-cloud-workers-runtime` Secret renderer
incorrectly passed both existing EMQX API credentials through
`lkeHandoffRuntimeValue`, replacing them with empty strings when that flag was
false. Managed MQTT dependency rendering independently requires and publishes
those same canonical credentials, while the normal PKIBroker always needs them.
The result is a broker with valid API credentials and a sidecar receiving blank
ones. This is a shared create/upgrade publication bug exposed by the isolated
configuration, not a reason to enable a different environment feature.

The correction is limited to removing that unrelated flag from those two Secret
fields. Optional handoff workers/tokens retain their own existing opt-in rules;
canonical credential values and environment settings stay unchanged. A read-only
audit of every other `lkeHandoffRuntimeValue` consumer found no second required
native credential coupled to that flag. The API profiles already restore their
canonical business DSN and worker references through their shared owner role.
A short regression will exercise the actual maintained final broker and Secret
mapping with handoff disabled, plus the selected native binary's initial auth
configuration boundary before another full lifecycle run.


The R29 focused regression reproduced the exact bug in 2.709s: dev/staging with
handoff disabled lost the original broker API credentials; enabled cases passed;
the selected actual native binary rejected the disabled case before the required
DB boundary. Earlier test-assembly qualification/lock errors are not counted as
feature RED. The production correction removes only the two wrappers inside
`lkeVideoCloudWorkersSecretManifest`; unrelated optional consumers are unchanged.

The affected credential/native/handoff suite passed in 7.862s. `go vet`, driver
syntax and diff checks passed, and independent review found no blocker. Evidence:
`/private/tmp/rtk-r29-mqtt-broker-credentials-red3.log` and
`/private/tmp/rtk-r29-mqtt-broker-credentials-green2.log`. The short native check
verifies credential acceptance at the next required-DB boundary; it does not
claim a running broker, identity enrollment, ACK or full application readiness.
The strict lifecycle entry now requires this third executed native check before
create, in addition to the full MQTT boot and maintained Job matrix.

Frozen full R29 is executing, events
`/private/tmp/rtk-deployment-lifecycle.wtf3co/events.jsonl`, outer log
`/private/tmp/rtk-complete-script-lifecycle-r29-20261123.log`. Complete closure
and independent full health remain pending. Maintained environment settings,
original identities and data remain untouched; Dev rollout remains manual.


### R29 result: normal broker passed; API exposed a missing shared storage projection

Both complete preflights, expected interruption/resume, all prior native trust
and managed-host stages, both API exports and all seven real CRL Jobs passed.
Normal MQTT/PKIBroker rollout also passed. A read-only inspection of the actual
synthetic worker Secret verified both API credentials were nonempty and matched
the original canonical values, while optional handoff tokens stayed empty.
This verifies the two-field publication correction in the full official path.

The next ordinary API exited during configuration validation with
`blob.region and blob.bucket are required when direct clip upload is enabled`.
The structured selected storage target exists, but the shared typed renderer
omits core `VIDEO_CLOUD_BLOB_*` projection. The legacy runtime materializer writes
those fields to `stack.env`; typed rendering intentionally does not read that
materialized file. Independent VideoStorage projection covers a different role.
Trust-only bootstrap uses a different validator and therefore hides the missing
business configuration until ordinary application startup. Finalization retains
the initial blob settings, so patching two final fields would miss the shared
source of the problem.

R29 failed after approximately 83 minutes. Original plan:
`42721e61f93917e2115adee1ff687ce4f85d018aa81a9c1f4c6f7c2c3d595282`.
Events: `/private/tmp/rtk-deployment-lifecycle.wtf3co/events.jsonl`; resume:
`/private/tmp/rtk-isolated-lifecycle-34147058.log`; private retained evidence:
`/private/tmp/rtk-isolated-create-evidence-2059367206`. The ordinary API's actual
log is `native-855da00ef78f55a728b03d43c0b477b0bf92e8ebc5f9c17ca78f6b496fd56583.log`
there. Closure and independent health were not reached. All run processes have
closed; real environment configuration, identities and data remain unchanged.

R30 preparation targets one shared core-media projection from selected structured
storage and genuine original allocation observations, reused by creation,
ordinary compilation and recovery. An early exact-selected native configuration
check must cover all three API profiles and LogIngester before another long
prefix. It must prove normal validation reached construction, with no fake DB,
identity, ACK or readiness. The current synthetic fixture explicitly disables
independent OTA/VideoStorage roles; an optional future native S3 relay is outside
this selected path and is not part of this repair. Feature settings stay fixed.


### R30 shared projection and normal-runtime prerequisites

The configured bucket, region and prefix now enter the shared configuration
render values, including fresh dependency preallocation. Executable consumers
add only the validated original same-target media endpoint. Shared snapshot
read/observe and create rendering select this metadata for Core direct upload
independently of independent VideoStorage registration, while disabled,
cutover or empty minimal contexts gain no unused allocation dependency.
Explicit endpoint intent is preserved during planning and conflicts with actual
allocation metadata are rejected; no endpoint, receipt, credential or identity
is invented. The existing neutral media diagnostic points to selected consumers.
No finalizer-specific field patch or optional S3 relay was added.

The exact shared omission reproduced in 5.402s. All three pinned native API
profiles rejected the same missing blob configuration before construction;
LogIngester already reached construction. After correction, all four normal
native validators passed (4.38s), and the affected Core/media/VideoStorage/OTA
suite passed in 9.130s. An unrelated public-file negative initially inherited
umask 077, making its intended 0644 input private; the complete affected selection
passed with the test child's expected 022 mask and a precreated 0600 output log.
No production permission check was changed. Evidence:
`/private/tmp/rtk-r30-core-media-red.log` and
`/private/tmp/rtk-r30-core-media-green2.log`.

Additional shared renderer, runtime dependency, Account settings, application
finalization and managed MQTT regressions passed in 3.265s. `go vet`, driver
syntax and diff checks passed. Independent review confirmed opaque managed-owner
output contracts avoid freezing an endpoint-less future Deployment body;
original storage activation records the actual endpoint before owner rendering.
No additional selected-path transport requirement was established. Normal native
configuration validation is now the fourth mandatory executed prerequisite in
the strict driver; it claims no database, identity, ACK or readiness success.

Frozen full R30 is executing through the official-script driver. Events:
`/private/tmp/rtk-deployment-lifecycle.BykBhn/events.jsonl`; outer log:
`/private/tmp/rtk-complete-script-lifecycle-r30-20261123.log`. Original closure
and independent full health remain pending. Maintained real environment settings,
identities and data remain unchanged; Dev rollout remains manual.


### R30 result and R31 original-admission reader correction

R30 passed both full preflights, the deliberate interruption and original-parent
resume, native Account initial and permanent-identity rollouts, all trust domains,
managed OpenBao TLS/unseal, both actual API server exports, all seven real initial
application CRL Jobs and all 59 managed application owners' rollout/acceptance.
The normal MQTT and all API profiles crossed the prior configuration failures.
Original plan: `4912521a2d95e7e5b4e196d14ab0c5071079109881af9a0a4d13b5accf50e415`.

The next completion stage failed after 5296.17s with `original create plan
artifact unavailable for environment image transition`. The immutable artifact
was present under the original fresh-create preflight directory. The shared
`authenticatedCreateOperatorPlan` reader incorrectly accepted only the separately
qualified provider-recovery artifact layout. This fresh interruption/resume keeps
its original create parent, artifact digest and owner; fabricating a recovery
artifact would be incorrect. Independent producer/consumer review found no
second recovery-only reader on this selected unchanged-image path.

The reader now reuses `loadEnvironmentCreateAdmittedGeneration` for both supported
admission forms and retains exact artifact, original plan, environment, stack and
held-owner binding. Active preflight pointers and qualification TTL do not replace
already admitted provenance or authorize new execution. No original artifact,
environment setting, credential or identity is rewritten.

The new dev/staging/prod regression reproduced the original-admission failure in
2.439s while provider recovery remained valid. The affected original/recovery
admission, operator transition, public CRL, capability and resume checks passed in
35.972s. Evidence: `/private/tmp/rtk-r31-original-admission-red2.log` and
`/private/tmp/rtk-r31-original-admission-green.log`. The initial test assembly
compile error is not feature RED. Both admission regressions now run before the
long native lifecycle along with the four required native prerequisites.

R30 events remain at `/private/tmp/rtk-deployment-lifecycle.BykBhn/events.jsonl`
and `/private/tmp/rtk-lifecycle-diagnostics-20261122/r30-events.jsonl`. Its private
native evidence is `/private/tmp/rtk-isolated-create-evidence-2168772373` and its
resume log is `/private/tmp/rtk-isolated-lifecycle-2923285118.log`. Original closure
and independent full health were not reached. Full R31 acceptance is pending.
Real environment settings, identities and data remain untouched; Dev stays manual.


### R31 result: original admission passed; retained custody holder had exited

All six early admission/native prerequisites executed and passed in 101.551s.
Both full preflights, interruption/resume, original native trust/identity flow,
all normal MQTT/API rollouts, routing proof, original-plan read and actual native
OpenBao public CRL Jobs passed. All 39 managed-complete-issuer resources then
passed rollout and acceptance, including Account Manager. The original finalizer
returned valid finalization, before native credential cleanup failed.

R31 failed after 5853.99s at `service-session-finalize`, with `native original
bootstrap custody cleanup has not completed`. The actual retained holder was
present, with its original Pod/PVC and container ID, but had exited: its maintained
`exec sleep 3600` began at 04:10:46.552Z and cleanup was attempted after
05:25:22.388Z, more than 74 minutes later. Its inputs are only the state PVC and
migration-database environment; missing bootstrap Secrets were not this cause.
The native exec adapter discarded the matching actor's failure and substituted
an unrelated foundation fallback error, obscuring the stopped-holder diagnosis.

Three retained production holder families share this unnecessary one-hour exit:
original/product bootstrap custody readers, owned server-export readers and the
post-enrollment product holder. Their lifetime is already controlled by explicit
retirement. The minimal correction is a shared indefinite standard sleep,
retaining the real enrollment command and exact owner/PVC/security bindings.
Historical export readers must still accept their exact old command. A new
kubelet restart framework, read-triggered actor launch, fake readiness or an
exception to credential-retirement proofs is unnecessary. The separate bounded
CRL maintenance helper keeps its declared invocation deadline.

The final retained R31 evidence is
`/private/tmp/rtk-isolated-create-evidence-4290086923` (318 objects and native logs).
The earlier `2585142547` directory is the intentional foundation stop, not the
final failure snapshot. Events remain at
`/private/tmp/rtk-deployment-lifecycle.20iJhe/events.jsonl` and
`/private/tmp/rtk-lifecycle-diagnostics-20261122/r31-events.jsonl`; resume log:
`/private/tmp/rtk-isolated-lifecycle-3337643442.log`. Original plan:
`2aca4cb07c530b248f2cdf1803bf8d61bf8a6c83b7eb3aea636722b762b4c8df`.
Full original closure and standalone health remain pending. Maintained real
environment settings, identities and data were unchanged; Dev remains manual.


### R32 retained-holder lifetime and native cleanup verification

The three retained holder producers share `exec sleep infinity`, with actual
product bootstrap still preceding its quiescent tail. The historical export
reader accepts only the exact previous or maintained command and retains its
image, claim and environment checks. Native exec uses an unmatched-owner sentinel;
matching actor failures are preserved and cannot be replaced by a foundation
fallback. No readiness exception or replacement actor was introduced.

The rendered-holder, historical compatibility and diagnostic regressions first
reproduced all failures in 1.329s. The corrected group plus the actual native
cleanup DB fixture passed in 26.423s; the native test itself passed in 25.15s.
It uses the rendered security/PVC and original retained container ID, native
key/CSR generation, an explicitly synthetic signed chain and sealed/finalized
PostgreSQL rows. The native binary rejects unfinalized cleanup and preserves
material; with its declared finalized DB input it writes the marker, removes the
exact original key/CSR/certificate, repeats idempotently and remains observable.
Actual conditional retirement stops that original process, removes its original
children and preserves the PVC marker. These fixture inputs are not a claim of
real finalizer/ACK acceptance. Failed native diagnostics remain private and are
retained before fixture cleanup.

Related export, retirement, historical-reader, native-owner and readiness checks
passed in 49.535s. An overly broad initial selection included a separate legacy
joined test that intentionally waits five minutes for session expiry; it exceeded
the four-minute test budget and is not counted as a production failure or PASS.
The directly affected selection excludes that unrelated timed scenario; current
product initialization and holder behavior are covered by the focused regression
and still require the complete strict lifecycle run.

Evidence: `/private/tmp/rtk-r32-custody-lifetime-red.log`,
`/private/tmp/rtk-r32-custody-lifetime-green.log` and
`/private/tmp/rtk-r32-custody-shared-green2.log`. The strict driver now requires
ten executed prerequisites: the earlier four native/runtime configuration checks,
two original/recovery admission checks, three holder/diagnostic checks and native
cleanup. Full original closure and standalone health remain pending.

`go vet`, driver syntax and diff checks passed after the scoped GREEN suites.
Independent review found no blocker in holder lifetime, historical recipes,
matched-owner diagnostics or the native cleanup fixture. The next strict run
keeps its original 120-minute shared execution budget; no source edits or extra
native workload are allowed during that frozen run.


### R32 result and R33 scoped CSI inventory correction

All ten early runtime/admission checks executed and passed in 133.44s. Both
full preflights, intentional interruption/resume and all prior native stages
passed. The retained original custody reader remained available beyond one hour:
its stage completed at 06:24:54.511Z, and actual Service-session finalization,
private credential cleanup and marker/absence verification completed at
07:40:38.717Z. Native temporary-reader retirement then passed. This validates the
holder lifetime correction through the actual official scripts, not only the
short synthetic-DB cleanup fixture.

R32 next stopped at the explicitly modeled Ingress Controller rollout after
6006.12s. Its first retained cause was `isolated claim inventory invalid`, emitted
only when the background CSI fixture cannot read an inventory JSON file. All
seven original PVC/PV pairs remained Bound with their original owners; the
ordinary finalizer did not delete a PVC. A PV-retirement exception or allocation
recreation would therefore address the wrong condition.

The CSI fixture scans every `*.json`, including Secret/ConfigMap/Lease/control
files it does not consume. Its current reader loses both the failing basename
and original open error, so the retained evidence cannot identify a specific
file or prove an ENOENT race. All reviewed writers publish atomically as 0600;
Python/native host operations share the inventory lock. The native finalizer's
Secret DELETE occurs through the Docker Linux API against the host-mounted
inventory; cross-kernel lock behavior remains unproven. Scope/absence handling
will follow the CSI fixture's actual inputs, without relaxing any managed
identity, setting or bound-volume check.

The first deterministic regression reproduced unrelated inventory blocking and
missing basename diagnostics in 1.347s. Existing missing allocated PV/PVC checks
still rejected loss without recreating or rewriting retained bindings. Evidence:
`/private/tmp/rtk-r33-claim-inventory-red.log`.

The fixture now reads only actual CSI dependency kinds and identifies a failed
relevant basename without exposing a private path or payload. An object removed
before its snapshot read is absent; original allocated PV/PVC loss and changed
StorageClass or owner bindings still fail without repair or recreation. No
production reader or environment setting was relaxed.

Two intermediate short runs exposed test setup mismatches: the selected
StorageClass was not seeded in two existing catalog fixtures, and the new health
input incorrectly included ReplicaSets. The fixtures now seed their selected
class explicitly, preserve original namespaces, and match the production
Deployment/StatefulSet/DaemonSet/Pod health query. These are test infrastructure
corrections, not alternate environment defaults.

R33 focused GREEN completed in 31.917s: all four CSI inventory groups, existing
CSI binding/loss regressions, all workload model checks, and native cleanup with
actual native API conditional Secret deletion followed by Ingress-first full
external catalog observation and normal workload health passed. Original
Namespace/PV/PVC bytes remain unchanged. Evidence:
`/private/tmp/rtk-r33-claim-inventory-green3.log`. The native cleanup fixture uses
explicit synthetic finalized DB inputs; it does not replace the complete actual
finalizer acceptance. The strict driver now requires fourteen executed early
checks before the unchanged complete script lifecycle. `go vet ./rtk-cloud`,
shell syntax and `git diff --check` pass (`/private/tmp/rtk-r33-go-vet.log`).
Independent source review found no blocking issue. Complete R33 execution and
standalone health remain pending.

Final R32 native metadata/logs:
`/private/tmp/rtk-isolated-create-evidence-2124829745`; the earlier `1991884900`
directory contains only the intentional foundation stop. Events:
`/private/tmp/rtk-deployment-lifecycle.lJTcKo/events.jsonl` and
`/private/tmp/rtk-lifecycle-diagnostics-20261122/r32-events.jsonl`; resume log:
`/private/tmp/rtk-isolated-lifecycle-1924418872.log`. Original plan:
`1b2d597f2036a219a8db83cb353f791ea4abce625bd63a81dcc5edec15ffce32`.
Original environment closure and standalone health have not yet been reached.
Real environment settings, identities, data and manual Dev rollout are unchanged.


### R33 full result and native finalization rejection

All fourteen required early checks executed and passed in 132.599s. Both full
preflights, original interruption/resume, all native identity and transport
stages, all59 application-owner rollouts and39 final issuer resources passed.
Account Manager's permanent and final rollout both passed. The main flow stopped
after6105.77s at Service-session finalization: the native Account endpoint
returned403,6.3s after a successful fresh login. Latest original evidence is
`/private/tmp/rtk-isolated-create-evidence-2616119341`; event stream
`/private/tmp/rtk-deployment-lifecycle.8h1tCm/events.jsonl`; resume log
`/private/tmp/rtk-isolated-lifecycle-2151622084.log`; original plan
`db8a35dc052186505b02bae809ac80e898297f2c30991a4ff244345ca62d0451`.

Access-token age is excluded. The native bootstrap default is8h and no selected
override was found. Same-time ordinary API requests and native trust sweeps
also report authorization denial. The caller discarded the failed HTTP body,
so this evidence cannot distinguish an exact pre-dispatch Service trust
rejection from a partially committed native finalizer rejection. Source review
identifies both a strict installed/current CRL snapshot window and a revocation
publisher timestamp that omits pre-provider elapsed work; neither is asserted
as this run's proven cause. Add bounded private boundary diagnostics and
deterministic original-state recovery regressions before the next long run.
Original environment closure and standalone health remain unpassed.


### R34 scoped trust and finalizer recovery

A short regression reproduced exact pre-handler trust refusals blocking an
unexecuted original request. Unknown/prefixed/truncated403s and503 mutation
failures remained unreplayed. Existing409 finalization cases passed in74.27s;
all three private HTTP diagnostic checks passed. Two separate original partial
finalization403 cases then reproduced the missing reconciliation in18.663s.
Evidence: `/private/tmp/rtk-r34-recovery-red.log` and
`/private/tmp/rtk-r34-partial-finalizer-red.log`.

The correction classifies only the two complete native pre-dispatch guard
responses, waits one10-second native trust sweep within the original context,
and rechecks original execution ownership before an exact one-time repeat.
Other403s may only enter read-only native-session observation. A continuation
requires original sealed/genuinely-expired state, full installations, same
issuer/root, and a committed revocation for that exact leaf by the original
operator with the native finalization reason. The current signed CRL must
actually contain that leaf serial; its exact full consumer ACK set precedes
the existing one same-session continuation. No identity, role, TTL, image or
environment setting changes. Unproved and ambiguous outcomes still stop.

The external Account tunnel now privately retains a bounded actual failed
response before forwarding it unchanged. Existing private failure retention
copies these logs; an HTTP-only selector also retains recovered failures on
full-flow PASS after temporary source cleanup, without unrelated logs or Docker
inspection. No request header, query, password or request body is logged.
Independent review found no blocking issue. Focused GREEN completed in152.428s:
all original409 cases and new403 original-progress/refusal/delayed-publication
cases passed (130.20s); exact known pre-handler request recovery passed20.40s;
unknown/truncated/503, cancellation/foreign-owner, signed-covering-CRL negatives
and three private response diagnostics passed. Evidence:
`/private/tmp/rtk-r34-recovery-green.log`. The driver now requires22 executed early
checks with a six-minute cap, then one180-minute full test/execution window for
the emulated complete lifecycle. Interruption/resume shares the original start;
no maintained environment timeout is changed. The HTTP PASS-retention and
lifecycle-integrity selection passed in1.902s; final explicit `go vet`, shell
syntax and `git diff --check` pass. Independent reviews found no blocker.
R34 complete execution is running with frozen source; original closure and
standalone health remain pending.


### R34 complete native prefix and Ingress result; R35 public TLS fixture scope

All22 required early checks executed and passed in288.816s. The actual official
script flow passed fresh fullGO, controlled interruption, full recoveryGO,
original-parent resume, all native Account/PKI/OpenBao/MQTT/API stages,59
application resources,39 final issuer resources, native session finalization,
credential cleanup and actual custody retirement. The13-resource Ingress
Controller stage also passed in86.999s, validating the CSI scope correction in
the complete flow. R34 stopped after6364.42s at public TLS order validation.

The ACME fixture was created with nil Hosts and DNS at shell-fixture setup and
never bound to the selected plan. It returned empty identifiers/authorizations
for a nonempty public consumer contract. This is an isolated fixture wiring
defect, not an expired order: the fixture returns a fresh24h expiry. Merely
setting Hosts would next dereference nil DNS, and production DNS01 waits still
invoke public dig resolvers blocked by the sandbox. R35 must connect the exact
qualified host catalog and unchanged propagation/quorum logic to the same
isolated GoDaddy TXT inventory, then exercise realACME/JWS/CSR issuance, original
Secret publication, TXT cleanup and idempotent resume in a short test first.

Retained current data contains13 Running/Ready Pods and38 completed one-shot
Pods. Permanent native owners have no bootstrap Secret references; retired
custody/export actors are absent; all7PVC/PV slots retain ownership. R34 used
verified409 native finalizer progress and recovered GET503s; it did not trigger
the new typed403 branch, whose proof remains the focused deterministic tests.

Final evidence: `/private/tmp/rtk-isolated-create-evidence-94198575`; events
`/private/tmp/rtk-deployment-lifecycle.OLQUpD/events.jsonl`; resume log
`/private/tmp/rtk-isolated-lifecycle-915654284.log`. Original plan:
`40f5e6a4b4c7e63b1cb62c6227a1553849722e085b97e489bb8ac12ec02ab953`.
Original environment closure and standalone health remain unpassed.


R35's short RED reproduced the exact empty-order rejection in1.265s:
`/private/tmp/rtk-r35-public-tls-red.log`. The corrective fixture will bind the
actual qualified host catalog before create and route validated dig observations
to the same isolated GoDaddy TXT inventory. Production propagation parser,
authoritative/recursive quorum, coherent batch barrier, ACME/JWS/CSR signing,
original child publication and TXT cleanup remain exercised. The next full run
will wait until this selected tail and existing SSH/DNS/TURN/catalog/retirement
checks pass. No actual environment setting, CA, identity or data change is part
of this fixture repair.


### R35 public TLS short-flow verification

The qualified full public host catalog now binds to the original ACME fixture
after fresh GO and before create. Authenticated DNS transport observes the same
GoDaddy TXT inventory that the challenge publisher changes. The production DNS
parser, two authoritative views, three recursive views, persisted SOA barrier,
real ACME/JWS/CSR signing and original child Secret publication remain unchanged.
Owned TXT cleanup preserves unrelated original records; a second execution keeps
the same order, key, CSR and publication. The dedicated regression passed in
3.69s and the selected public TLS family passed in7.483s. Evidence:
`/private/tmp/rtk-r35-public-tls-green2.log`. Independent read-only review found
no blocker in the four fixture changes.

The remaining-tail batch passed15 top-level groups, including the maintained
workload catalog, exact SSH files/binary, native publication DNS, TURN recovery,
public CertIssuer probes, both original unseal-runtime overlay cases and the
public TLS family. Evidence: `/private/tmp/rtk-r35-remaining-tail-green.log`.
All14 Secret-retirement cases stopped at one shared synthetic actor setup check
before exercising retirement; that isolated fixture mismatch is being corrected.
Actual R34 native retirement already passed, but neither that earlier prefix nor
these short checks establish original environment closure or standalone health.
The strict driver now requires23 early executed PASS results, including the
public TLS regression, before its full original-parent lifecycle.

The shared retirement setup failure was reproduced under umask022: the numbered
Go test temporary directory had0755 mode, while the strict inventory observer
requires0700. The same source case passed under077. The shared synthetic API
fixture now sets0700 on its newly allocated inventory explicitly, before any
consumer. No actor, retirement or permission guard was relaxed. All14 retirement
cases then passed under022 in16.794s and077 in17.440s. Evidence:
`/private/tmp/rtk-r35-bootstrap-retirement-setup-022.log`,
`/private/tmp/rtk-r35-bootstrap-retirement-022-green.log`, and
`/private/tmp/rtk-r35-bootstrap-retirement-077-green.log`. Independent final review
of the narrow fixture correction and23-test driver found no blocker.


### R35 full native result; R36 shared safe-read convergence

R35 completed23 early checks in299.645s. The full official-script test passed
freshGO, controlled interruption, recoveryGO and same-parent resume through
Account Manager's final native rollout, all59 application resources (346.469s),
all39 final issuer resources (217.838s), and public CRL publication. It stopped
at bootstrap finalization after5222.97s; original closure and full health still
have not passed. Original plan:
`260b36043eb42e4fd9cdc68c47d6da5ab92be696df85f585a4e5904ba29e9d95`.
Final evidence: `/private/tmp/rtk-isolated-create-evidence-3552777275`; events
`/private/tmp/rtk-deployment-lifecycle.slQkHN/events.jsonl`; resume
`/private/tmp/rtk-isolated-lifecycle-3989379916.log`.

The retained private HTTP boundary identifies a finalizer POST409, followed by
two readonly original Service CRL GET503s, not a POST503. The pinned management
proxy emits their exact `managed service unavailable` body only when its managed
HTTPS client fails. Retained native Controller logs show TLS bad-certificate
failures during Service trust convergence after that partial finalization. The
two CRL reads were before the management sidecar's next10-second trust sweep.
The shared ceremony client retried safe failures immediately once, so neither
read could span that window. No credential expiry or missing actor was found.

A28.502s short RED reproduces the trust-window and mixed403/503 failures and
full original-finalizer progress blocked by transient CRL reads:
`/private/tmp/rtk-r36-read-recovery-red.log`. R36 unifies safe issuer/operation/CRL
reads and password login with the existing maximum of three read attempts, the
existing10-second cancellable native trust wait, original execution ownership
checks and the original request/context/deadline. Uncertain mutation responses
remain unreplayed; exact pre-handler mutation rejection still permits only one
continuation. The full finalizer contract additionally covers temporary503
recovery and persistent503 preserving the pending intent and original custody,
without skipping signed CRL or full consumer ACK proof. Focused GREEN is pending.

R36 focused GREEN completed in321.891s:
`/private/tmp/rtk-r36-read-recovery-green.log`. All16 full original-finalizer
contract cases passed168.16s; the existing16 safe/unsafe HTTP cases passed80.02s;
the new trust-window, mixed403/503, persistent failure, cancellation and changed
owner checks passed51.28s. Exact before-dispatch mutation continuation, unknown
mutation refusal and signed-covering-CRL checks also passed. Independent review
of the actual loop and regressions found no blocker. The driver still requires
23 early executed checks; its isolated prerequisite test cap is8m to cover the
additional real trust-refresh waits. The shared180m complete-test/original CLI
execution window and all maintained environment settings remain unchanged.
Complete original closure and standalone health still require the next strict
run; focused GREEN is not full-flow acceptance.


### R36 full native finalization and public TLS; R37 snapshot layout

R36 passed all23 early checks in320.986s. Its unchanged official-script flow
passed both completeGO qualifications, controlled interruption, same-parent
resume, all native Account/PKI/application stages, all59 final application
resources (383.202s) and39 final issuer resources (245.144s). Native original
bootstrap finalization (45.629s), actual credential cleanup and custody retirement
(40.759s) all completed. Ingress13 completed70.998s. Full public TLS issued the
original CSR through the exact selected host/DNS model in9.298s and published
the original child Secret in15.604s. No new native TLS recovery failure occurred;
the retained finalizer failure was409 and completed through existing recovery.

The run stopped after5764.48s at the later ordinary workload compiler's private
snapshot read. The test shim stored its reusable CLI executable at
`<synthetic-store>/test/isolated-rtk-cloud` (0700), while the unchanged canonical
contents verifier requires every regular data file0600. This deterministic test
layout violation predates public TLS; public TLS itself wrote only private data
with correct permissions. Three independent read-only reviews confirmed that
blocker and found no missing ordinary runtime producer. No production permission
exception is appropriate. R37 moves only the executable to an owned0700 temporary
directory outside SecretStore, preserving canonical private hash metadata and
all same-source/same-binary checks. Its fast regression calls the actual complete
snapshot reader and verifies unchanged settings/secret digest. Valid RED:
`/private/tmp/rtk-r37-cli-layout-red.log` (1.585s). The driver requires this test
as its24th early executed PASS before entering the native prefix.

R36 final evidence: `/private/tmp/rtk-isolated-create-evidence-1119373544`; events
`/private/tmp/rtk-deployment-lifecycle.raxrnd/events.jsonl`; resume
`/private/tmp/rtk-isolated-lifecycle-1957329252.log`; original plan
`af8e0f36aaa76f9db3cf7ad1561bc100245a43174b60dd0d3bfe78d534d3e12d`.
Original overall closure and standalone full health remain unpassed.

R37 canonical-snapshot regression passed0.47s; all three lifecycle fingerprint,
completion and snapshot-layout checks passed2.164s:
`/private/tmp/rtk-r37-cli-snapshot-green2.log`. Independent actual helper/driver
review found no blocker. Source/binary fingerprints and exact five-script
reuse remain required. The executable cache is not a SecretStore input/output.

An additional short common-compiler check caught a stale test input before the
next native prefix: its maintained snapshot omitted a media observation while
Core clip upload remained enabled. The independent VideoStorage flag does not
disable that Core consumer. The correction stays in the integration fixture:
obtain an observation for its exact selected target through the real shared
provider-observation adapter, then reuse that same readonly provider for the
compile rechecks. No maintained environment flag, credential or production check
is changed. Dev/staging/prod compiler and OpenBao custody round-trip verification
are running; original overall closure and standalone health remain unpassed.

The expanded common-compiler fixture now supplies the same explicit Auth/email
intent and native-valid private token/AES key shapes as the runtime-dependency
fixture. This changes synthetic test inputs only. All three environments' full
compiler checks passed74.97s (dev24.68s, staging25.70s, prod24.59s); both PVC and
OpenBao canonical identity-inventory checks and disabled-backup snapshot checks
also passed. Total79.910s, evidence:
`/private/tmp/rtk-r37-complete-compiler-inputs-green2.log`. The earlier missing
media/Auth fixture failures remain retained separately; no production validator,
maintained setting, original identity or data was changed.


### R37 complete prefix and actual fresh-configuration projection

All24 mandatory early regressions passed in334.828s. The original official
script flow passed fresh GO, controlled interruption, recovery GO, the native
Account/PKI/OpenBao/MQTT/API stages, native bootstrap finalization/cleanup/custody
retirement, Ingress and public TLS. Canonical private snapshot validation also
passed, proving the R37 executable-cache placement correction in the full flow.
The main test stopped after5879.73s when the normal renderer rejected the
Controller CRL worker/domain policy. Overall original closure and independent
full health remain unpassed.

The exact synthetic fresh configuration omitted the maintained
`PKI_APP_CRL_WORKER_ENABLED` and `PKI_SERVER_CRL_DOMAIN` fields. Earlier normal
compiler fixtures used a different, complete configuration and did not expose
this omission. A fast regression now shares the full flow's exact configuration
construction and joins maintained native bootstrap inventory to the ordinary
OpenBao renderer. Native fixture UIDs remain explicit synthetic observation
inputs, not evidence of a real installation.

Independent source review also confirmed a production ordering gap: future
native producers bypass ordinary rendering during create dependency-catalog
qualification, so this existing static Controller policy validation could be
delayed until after native bootstrap. The minimal repair shares the current
normal-renderer validation with bootstrap-plan qualification. It adds no future
identity/receipt/ACK requirement, does not alter phase-specific bootstrap worker
settings, and does not change maintained environment intent. Focused RED/GREEN
and a complete unchanged-source script run are still required.

R37 final retained metadata: `/private/tmp/rtk-isolated-create-evidence-1104012033`;
script events: `/private/tmp/rtk-deployment-lifecycle.dbbElu/events.jsonl`;
resume: `/private/tmp/rtk-isolated-lifecycle-3669521501.log`. Original parent:
`e0b82187ec2657890805884f46a60f94adeb8382b3bc5b78259cc7192bdfbfdb`.
Real settings, identities and data remain unchanged; Dev rollout stays manual.


### R38 shared static policy and exact-configuration short verification

The intended ordering RED at
`/private/tmp/rtk-r38-shared-policy-order-red.log` reproduced the production gap:
invalid final worker/domain/MFA/consumer settings reached native template reads
in both dev and staging. The earlier exact fresh-configuration RED at
`/private/tmp/rtk-r38-fresh-policy-red2.log` reproduced the actual policy failure.

The normal renderer's existing validation/normalization is now a pure helper
shared with bootstrap-plan construction. No policy values, future identity
requirements or bootstrap worker phases changed. The isolated architecture
projection uses the existing semantic controller-policy predicate over maintained
inputs. The complete shell flow and short target regression now share one exact
fresh configuration constructor. The static inventory helper retains that cfg,
selected OpenBao KV mount, runtime/media snapshot and release projection. Its
synthetic runtime secrets use the same native-format producer as fresh creation.

Focused GREEN passed in7.587s at
`/private/tmp/rtk-r38-shared-policy-green.log`: exact fresh full-catalog rendering
0.64s; early policy qualification0.83s; original complete inventory1.32s;
OpenBao canonical roundtrip1.30s; dependency contract/archive/fresh OpenBao-first
checks and existing dev/staging/prod policy cases all passed. Independent review
found no blocker. The strict driver now requires both new regressions,26 executed
early PASS results total. Complete original closure and standalone full health
still require the next unchanged-source full script run.


### R38 full result and R39 namespace API-CA model gap

All26 required early tests passed in346.037s. Fresh GO, controlled interruption,
recovery GO and same-parent resume all passed. The actual native application
rollout passed in424.547s; original finalization/cleanup passed in61.230s after
a transient GET CRL403 recovered through the existing original-context logic.
Custody retirement, Ingress80.224s, public TLS8.186s plus its17.565s Secret
publication, canonical snapshot, media/identity observation, normal rendering,
ownership and transition checks all passed. Thus the R38 policy repair also
passed the former complete-run failure boundary.

The main test stopped after6199.30s at retained resource dependency binding.
The exact-cfg short regression was extended through the real runtime dependency
producer and owner binder to the ordinary dependency/DAG compiler. Its RED took
1.958s: nineteen IDs were absent from the intentionally narrow static native
inventory. Cross-checking every ID against the actual331-object R38 retained
inventory established that sixteen already existed in the real full flow. Only
these three objects were genuinely absent there:

- `ConfigMap/video-cloud-dev-account-manager/kube-root-ca.crt`
- `ConfigMap/video-cloud-dev-secrets/kube-root-ca.crt`
- `ConfigMap/video-cloud-dev-video-cloud/kube-root-ca.crt`

The shared Kubernetes projection model supplied its original API CA bytes
directly to containers without publishing the corresponding namespace
ConfigMaps. Native processes therefore worked while the final inventory-based
DAG correctly rejected their absent projected references. Model the Kubernetes
namespace CA publisher using the same already-created API CA and original
namespace ownership, then make projection consume that exact inventory output.
Missing/changed CA objects must still fail, without read-time recreation.
The short fixture must include the actual maintained producers for the sixteen
other observed outputs; empty placeholder Secrets or future native success
receipts are not substitutes.

The ordinary diagnostic filter also dropped comma-separated aggregate resource
IDs because it only accepted single IDs. Keep its Kubernetes kind/name
allowlist while allowing bounded, fully validated resource lists in the report
and human log. No dependency guard or environment setting is being weakened.

Final R38 evidence: `/private/tmp/rtk-isolated-create-evidence-281090747`; events
`/private/tmp/rtk-deployment-lifecycle.G9KHto/events.jsonl`; resume
`/private/tmp/rtk-isolated-lifecycle-517438873.log`. Original parent:
`2b69efc17817452002ac16dcfb474a8147fcab08c60c9d5ccb8eaf4d1db05a06`.
The earlier70952593 retainer describes the intentional interruption only.
Original overall closure and standalone full health remain unpassed.


### R39 complete short-path verification before full replay

The namespace CA publisher now emits its original API CA only after a successful
non-dry-run Namespace create. It preserves original Namespace/ConfigMap UID/RV
bindings and makes projection consume the real private inventory object. Missing,
changed, deleting, nonprivate and symlink inputs fail without recreation. The
exact-cfg static fixture now uses actual modeled Namespace creation and the
maintained producers for all sixteen prerequisite objects already present in R38.
Its normal pipeline renders runtime dependencies, binds owners, resolves retained
references and runs `deploymentplan.Compile`; no native success receipt is created.

Valid RED: `/private/tmp/rtk-r39-namespace-dag-diagnostics-red.log` (4.024s)
independently proved omitted namespace CA publication, absent-object CA fallback
and lost safe aggregate resource IDs. That batch also exposed a static fixture
prerequisite requiring its exact claim-only producer rather than enrollment Jobs.
The first GREEN batch passed eighteen relevant groups, including full exact-cfg
DAG3.02s, three actual native projected-token rotation checks6.26/4.47/4.74s, all
shared file-backed Kubernetes owner/delete checks, complete dev/staging/prod
compiler74.62s and original diagnostics. The batch exited1 only because a
namespace test reused an old resourceVersion after a successful replace; the API
correctly rejected it. The test now uses each actual returned current version.

Final focused GREEN passed6.655s: create-only publication1.12s, missing CA
rejection0.29s, changed-owner cases0.73s, full exact-cfg DAG3.31s and aggregate
diagnostics. `go vet`, shell syntax and `git diff --check` passed. Independent
reviews found no blocker. Evidence:
`/private/tmp/rtk-r39-namespace-dag-diagnostics-green.log`,
`/private/tmp/rtk-r39-namespace-final-green.log`,
`/private/tmp/rtk-r39-go-vet.log`.

The strict driver now requires30 executed early PASS results, including the three
namespace CA cases and safe aggregate reports. Its test cap remains8m, followed
by the original180m main/execution window shared across interruption/resume.
Overall original closure and standalone full health still need the next complete
unchanged-source official-script run. No real environment or manual Dev rollout
setting was changed.


### R39 early stop and complete projection-fixture audit

R39 stopped in early prerequisites (297.172s), before fresh preflight or create:
29 of30 required groups passed; only NativeApplicationCRLJobEnvelopes failed.
Its eight profiles used a manually seeded Namespace/ServiceAccount and therefore
correctly lacked the newly required inventory CA. The missing-state guard was
not relaxed. Both independent call-site audits found this was the only remaining
positive projection setup using direct Namespace seeding. Full fresh/same-parent
paths bind the original API to an empty inventory before actual Namespace
creation. Other manual setups are token-only, TLS/DELETE or intentional negatives.

The native Job fixture now uses the same real modeled Namespace creation and
includes its returned original Namespace and CA ConfigMap in the unchanged input
inventory. Targeted GREEN passed52.608s, including all eight actual native Job
profiles49.26s and all namespace CA positive/negative families. Evidence:
`/private/tmp/rtk-r40-native-job-namespace-ca-green.log`. Existing image user/group,
volume, initializer, UID and original-byte assertions remain enforced. Final
`go vet`, shell syntax and diff checks passed. Complete unchanged-source
create/interruption/resume/closure/full-health verification remains pending.


### R40 native MQTT readiness boundary

All30 early checks and fresh/recovery GO passed. The complete run stopped at
`Deployment/video-cloud-dev-video-cloud/mqtt-pki` during the final application
rollout. Its native containers and initializers started, but the actual probes
were not ready when the isolated runtime returned an error. The original native
MQTT process had only emitted startup environment lines; its broker sidecar
reported `sweep_failed`. This evidence does not establish the underlying cause
of slow readiness or show that another attempt will succeed.

A concrete harness deadline mismatch was found: the production rollout allows
300 seconds, but the isolated runtime used an unrelated 45-second local wait.
This run's new MQTT container started at23:36:53Z and the test stopped around
23:37:41Z. The isolated observer now retries the same real probes until its
original request context ends, without marking unready processes ready. The
request still has its existing bounded deadline; this changes no environment
setting, runtime identity, rollout value or production script. A focused test
validates delayed probe success and genuine deadline failure.

Evidence: `/private/tmp/rtk-isolated-create-evidence-2915516077`,
`/private/tmp/rtk-deployment-lifecycle.lQbNC0/events.jsonl`, and
`/private/tmp/rtk-isolated-lifecycle-1672193096.log`. The separately selected
CRL Job test skipped in the local focused invocation because its native opt-in
was absent; it had passed in the actual R40 early prerequisites. Original
closure and standalone full health remain unpassed.

### R47 isolated final OpenBao observation

The complete isolated run passed all 44 selected prerequisites, fresh preflight,
controlled interruption, and recovery preflight. It resumed the original parent
plan and reached the final workload stage; the Billing migration and Account
Manager rollout proceeded. It did not complete: the isolated OpenBao OnDelete
observer repeatedly rejected a session projection refresh, and the formal
script returned NO-GO after its 300-second StatefulSet readiness timeout.
The retained status reports the original OpenBao Pod as Running and Ready with
both native containers present. This does not identify which runtime input
changed, prove live-environment behavior, or establish overall health.

Evidence: `/private/tmp/rtk-deployment-lifecycle.c9MaGs/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-54057785.log`, and
`/private/tmp/rtk-isolated-create-evidence-2594871950`.
The isolated projection observer now reports a specific rejection category and,
for input differences, resource identities without values. The original guard
conditions are unchanged. Targeted diagnostic, projection, and OnDelete tests
passed. Full closure and independent health remain unpassed; the exact rejected
input is not recoverable from the R47 sanitized status alone.

### R48 Account Manager dependency after controller exit

All 45 prerequisites passed; fresh and same-plan recovery preflight were GO.
The isolated formal create resumed, but its final Account Manager rollout timed
out. Its original Account application answered `/v1/health` with HTTP 200; its
native `pkimanagement` sidecar exited after connection refused to the Controller.
The retained Controller log shows `identity owner lease lost` roughly 11 minutes
before the new Account container started. The earliest underlying cause of that
lease loss is not established by these logs. The isolated Deployment runtime
currently has no kubelet-like automatic restart of exited native containers;
this is a concrete modeling gap, not proof of live Kubernetes failure. The
previous OpenBao final-observer failure was not reached in this run.

Evidence: `/private/tmp/rtk-deployment-lifecycle.3eqsFR/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-2343073995.log`,
`/private/tmp/rtk-isolated-create-evidence-4137421215`, and the content-free
OpenBao input change log `/private/tmp/rtk-r48-openbao-input-changes.jsonl`.
Closure and standalone health remain unpassed.

R48 follow-up: the test-only native workload observer now models restart of an
exited container only after verifying the original owner, image, network and
recorded process start. A restart has a private once-only intent; an unknown
outcome is not replayed. Reconciliation checks other unchanged admitted native
workloads when the current workload is actually unready, allowing a dependency
to recover without claiming it is ready. Healthy rollout avoids this extra
scan. The actual readiness probes and owner checks still decide readiness.
Targeted original/foreign/missing owner, uncertain restart, cross-workload
dependency recovery, original exited-container retirement, OpenBao OnDelete,
and static Go checks passed. This is isolation support and does not identify
the cause of the initial Controller lease loss. The 47 prerequisite tests now
include both new restart tests; the complete official-script lifecycle is still
required.

### R49 isolated ceremony HTTP 502

All 47 prerequisite tests and fresh/recovery preflights passed. The formal
continuation stopped during an intermediate issuer import after HTTP 502;
closure, health, final Account rollout and the R47 OpenBao observation were
not reached. The original mutation was already journaled, so a 502 is not
proof that replaying its POST is safe. Evidence:
`/private/tmp/rtk-deployment-lifecycle.PwRjgw/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-2621012661.log`, and
`/private/tmp/rtk-isolated-create-evidence-4158199964`.

The synthetic Account bridge returned its own 502 for endpoint or transport
failures without identifying which boundary failed. The exact R49 cause is not
proved by retained logs. A targeted test independently reproduced a false gate:
port-forward rejected a running, original app solely because another Pod
container was unready. The isolated endpoint now validates the original
resource, network owner, selected native process and recorded port, then lets
the actual HTTP request return its real response. It does not assert readiness
or replay writes. The bridge now distinguishes a failure before forwarding
from a transport failure with an unknown write outcome without logging request
content. Focused endpoint, stopped/foreign owner, HTTP no-replay, native
recovery, OpenBao and Go vet checks passed. The two focused tests are mandatory
in the 49-test full-flow prerequisite list. Full isolated lifecycle and health
remain unpassed; the original lease-loss and this run's exact 502 remain open.

### R50 final-stage dependency observation

All 49 mandatory prerequisites passed. Fresh and same-plan recovery preflight
were GO. The final workload stage again stopped on Account Manager readiness.
The current native Account app was running, while its management sidecar exited
with connection refused to the native Controller. The Controller had exited on
`identity owner lease lost` before the final stage. Unlike an independent
Kubernetes controller, the isolated model starts an admitted updated Deployment
when that Deployment is observed; the final stage had already written the
Controller update but was waiting for Account Manager first. R50's restart-only
model skipped the original Controller when its recorded input snapshot differed
from the newly written target. This combination leaves the dependent sidecar
waiting for a Controller target the model has not started. The original reason
for the Controller lease loss remains unproven.

Evidence: `/private/tmp/rtk-deployment-lifecycle.iXEZRC/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-744899126.log`,
`/private/tmp/rtk-isolated-create-evidence-1655429867`, and
`/private/tmp/rtk-r50-openbao-input-changes.jsonl`. This was an isolated test;
final closure and standalone health were not reached.

R50 follow-up: while a workload waits, the isolated controller can now start
an already-written dependent Deployment independently, using the same frozen
child-plan admission, original UID and Pod-baseline checks as ordinary rollout.
It does not claim readiness before the native probes pass, and StatefulSet
OnDelete remains a separate conditional handoff. Focused tests cover a pending
Controller target with its original process both running and exited, and reject
a foreign process owner. They use an actual compiled child plan and generated
Kubernetes update body; they do not constitute complete native lifecycle proof.

A separate focused regression demonstrated that changing only Kubernetes
`metadata.generation` caused a spurious original-runtime snapshot mismatch.
The isolated snapshot now ignores that server-maintained field while retaining
UID, Pod spec and all actual input comparisons; an actual Pod template change
remains rejected. R47's saved evidence cannot prove whether generation was its
specific mismatch. The focused dependency, endpoint, generation, ownership,
OpenBao OnDelete tests and `go vet` passed. Complete closure and health remain
unverified.

R51 isolated complete-script run: both create qualifications passed and the
original interrupted plan was resumed, but MQTT intermediate trust stage
acceptance stopped on the native API Pod's unready container. The retained
observations do not establish whether the API would subsequently have become
ready; final closure and standalone health were not reached. Evidence:
`/private/tmp/rtk-complete-script-lifecycle-r51.log`,
`/private/tmp/rtk-deployment-lifecycle.pJgx9M/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-3078448259.log`, and
`/private/tmp/rtk-isolated-create-evidence-2511630064`.

The create-stage acceptance path sampled workload inventory only once, unlike
the unified upgrade acceptance, despite the selected environment defining a
rollout deadline. The shared bounded readiness wait is now used by create as
well, with fresh inventory and original completed-preparation owner validation
on every attempt. Actual runtime image mismatch and other non-readiness errors
remain immediate failures. This is a flow correction, not proof that the R51
API would recover; a complete isolated script rerun remains required.

R52 isolated full-script rerun: 50/50 prerequisites and both original-plan
create qualifications passed. The previously failing MQTT intermediate-trust
acceptance completed, followed by native application owners, managed issuer,
and ingress. The resumed official create later stopped at 292/297 on OpenBao
StatefulSet read timeout. Finalization and standalone health were not reached.
Evidence: `/private/tmp/rtk-complete-script-lifecycle-r52.log`,
`/private/tmp/rtk-deployment-lifecycle.RTtw7Z/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-3672509617.log`, and
`/private/tmp/rtk-isolated-create-evidence-4242661975`.

The isolated OnDelete controller keeps its first managed generation and treats
any subsequent desired StatefulSet change as a session-only projection refresh.
The logged missing `native-projection-openbao-kubernetes-reviewer` is synthetic
in-memory projection material, not a missing real cluster ConfigMap. Repeated
refresh rejection prevented this test model from observing the next admitted
OnDelete revision. This demonstrates an isolated model limitation; it does not
establish a production OpenBao failure. Multiple real managed revisions must be
modeled through the same exact-owner and conditional-delete handoff, not by
claiming readiness or replacing the provider's storage or identities.

R52 follow-up: the isolated StatefulSet controller now distinguishes a new
admitted managed OpenBao revision from an in-place session projection update.
It validates the exact child-plan baseline, existing controller and Pod UID,
Pod spec, native process owners and captured PVC identities; after the real
conditional API deletion it stops the original observed generation and launches
the successor. Delete intents are retained per target snapshot. Focused tests
cover foreign baseline, target, UID and Pod-spec rejection, real deletion
preconditions and original process stop order. Existing OnDelete and native
retirement regressions and `go vet` passed. The isolated lifecycle timeout was
increased to 360 minutes because R52 reached the failure at about 158 minutes,
leaving too little of the old 180-minute bound for final closure and health.
This changes only the test maximum; it does not delay a successful test or
prove the full lifecycle passes. A full script rerun is still required.

R53 isolated rerun: 52/52 prerequisites and both original-plan create
qualifications passed; the previous MQTT intermediate-trust stage passed.
The later `managed-application-owners` stage stopped on a read of `mqtt-pki`
after token rotation failures were recorded for two unrelated native volumes.
The global test-fixture `ProjectedTokenError` guard caused every native
inventory read to fail, explaining the misleading MQTT resource error. The
original rotation diagnostics contained no error category, so the actual
rotation failure cannot be established from R53 evidence. OpenBao's later
managed successor and final closure/health were not reached.
Evidence: `/private/tmp/rtk-complete-script-lifecycle-r53.log`,
`/private/tmp/rtk-deployment-lifecycle.XoKbZ0/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-2617655900.log`, and
`/private/tmp/rtk-isolated-create-evidence-1229843777`.

The native inventory guard now associates a rotation failure with the owning
volume and original native generation; the overall test still fails on the
actual rotation error. Safe reason categories are retained without error text
or token material. Focused native tests passed for token renewal, Account
custody and three concurrent independently owned rotations; scope and
redaction tests passed. These tests did not reproduce the original R53
rotation failure. The prerequisite maximum is now 15 minutes to accommodate
these directly relevant native tests without prolonging successful runs. A
complete isolated script rerun remains necessary.

R54 isolated rerun: 59/59 prerequisites passed, including actual and
concurrent projected-token rotation; both original-plan preflights passed.
The official resumed create stopped in `managed-application-owners` because
`Deployment/video-cloud-dev-video-cloud/mqtt-pki` did not pass the configured
300-second rollout. No token projection error was recorded. The native EMQX
listener started, but the identity supervisor repeatedly restarted the broker
after trust checks failed; the supervisor logs did not preserve the specific
error. The native readiness wait also discarded its last probe error and
reported only the context deadline. Neither finalization nor standalone health
was reached. Evidence: `/private/tmp/rtk-complete-script-lifecycle-r54.log`,
`/private/tmp/rtk-deployment-lifecycle.IeChbw/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-2145382954.log`, and
`/private/tmp/rtk-isolated-create-evidence-3173447873`.

Structural finding: the isolated native `observe` method holds the single
runtime mutex across the entire readiness wait. Other workload observations
and dependency reconciliation need that same mutex. This can serialize or
block the independent Kubernetes-controller behavior being modeled; it is not
evidence that real Kubernetes shares this lock. A concurrency regression and
bounded, redacted readiness failure diagnostics are required before retrying.

R54 follow-up: managed-generation observation now releases the fixture's
runtime mutex while waiting for readiness, and rechecks the exact active
native generation under the mutex before each probe and evidence update. A
changed generation stops the wait instead of being accepted. Readiness
timeouts retain a fixed, redacted failure category. The regression test
reproduced the original cross-observation blocking before the fix and passed
afterward; a targeted Go race-detector run passed. The initial Account/PKI
actor path still has a separate bounded observation under the runtime lock;
this change does not establish that all fixture lock waits are eliminated.
The observed R54 identity-supervisor failure cannot yet be attributed to the
fixture lock alone. Full official-script create, interruption, resumption,
finalization and health verification remain outstanding.
Evidence: `/private/tmp/rtk-isolated-readiness-race-r54.log` and
`/private/tmp/rtk-isolated-readiness-concurrency-r54.log`.

R55 isolated rerun: all 61 prerequisite tests passed and the original-plan
recovery preflight was GO. The formal resumed create passed the previous
managed-application MQTT rollout and resource checks, then reached
`managed-complete-issuer`. After repeated real stage acceptance observations,
the stage failed with `selected native stage inventory is unavailable` and the
overall test failed after 10599.84 seconds. Finalization and health were not
reached. Evidence: `/private/tmp/rtk-complete-script-lifecycle-r55.log`,
`/private/tmp/rtk-deployment-lifecycle.43Yyh3/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-2896142761.log`, and
`/private/tmp/rtk-isolated-create-evidence-1670500578`.

The saved synthetic-cluster status shows Account Manager and MQTT Pods unready
and Controller, CertIssuer and OpenBao ready when evidence was captured. Native
service logs contain trust-sweep denials, EOFs, and request timeouts; these do
not establish whether a certificate expired, a registry check failed, or a
transport/database timeout occurred first. The fixture state was removed by
test cleanup, and the persisted evidence does not provide a conclusive earlier
cause. A regression reproduced a separate diagnostics bug: the last inventory
request ending at the overall readiness deadline overwrote an earlier specific
unready workload blocker with a generic inventory error. The shared wait now
preserves the earlier observation only for deadline-induced inventory failures,
while preserving cancellation and later concrete failures. Synthetic native
readiness transitions now log only a fixed, redacted reason category and the
resource ID. This improves diagnostics but does not by itself establish a fix
for the R55 trust/readiness failure; a further full rerun is required.

R55 follow-up: a focused test reproduced another independent shared-lock
problem in the isolated runtime: an inventory readiness HTTP probe could wait
for a native bridge that itself needed the same runtime mutex. Managed native
inventory and rollout probes now run against a detached copy with that mutex
released. On reacquisition they reject a changed active generation, workload
specification, original sandbox, container identities and target addresses,
and recheck the real processes before using the result. The original
reproduction failed before the change and passed afterward. This proves a
fixture deadlock exists; the R55 evidence does not by itself establish that it
was the sole reason for the observed native trust failures. The initial
Account/PKI actor observation path is separate and remains subject to its own
locking behavior. Full lifecycle verification is still required.

R56 isolated rerun: 66/66 prerequisites and both create/recovery preflights
passed. The completed MQTT intermediate-trust journal entry was followed by a
pending OpenBao TLS issuer provision request, not an MQTT stage failure. The
formal command reported an overall execution deadline, but the main lifecycle
test lasted 4404.91 seconds (about 73 minutes), while the submitted create
command specified 360 minutes. Its create PKI client has a 30-second HTTP
client timeout and wraps the resulting deadline in a specific transport
blocker. A focused regression reproduced the reporting bug: the create report
replaced that specific blocker with an overall-deadline message. The pending
mutation remains uncertain and must not be replayed without reconciliation.
Logs show repeated original native readiness transitions and Account bridge
transport failures; this evidence does not identify the original cause of the
30-second request failure. Evidence:
`/private/tmp/rtk-complete-script-lifecycle-r56.log`,
`/private/tmp/rtk-deployment-lifecycle.2Pgiy4/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-374168753.log`, and
`/private/tmp/rtk-isolated-create-evidence-722805585`.

A second short regression reproduced an independent false positive in the new
probe locking repair: normal publication of the same original Pod during an
unlocked probe was classified as a changed generation. Publication bookkeeping
is now excluded from the generation identity comparison, and actual original
Pod/ReplicaSet records are checked again after reacquiring the lock. A genuinely
replaced generation remains rejected. The create report now retains a specific
blocker rather than rewriting a wrapped HTTP deadline as the overall execution
deadline. Both fixes require focused and full-script verification; neither
alone proves the original request timeout is resolved.

Further isolation finding: the native bridge serialized Docker sandbox and
container inspection for every service connection under the same runtime
mutex. A concurrent bridge test reproduced this contention before the fix;
after the fix, native inspections run on detached generation data without the
shared mutex, and the original generation and inputs are rechecked before the
endpoint is returned. A second test confirms that replacement during inspection
is rejected. Probe-side process inspections likewise run outside the lock. The
focused original endpoint, unready status, same-generation publication,
changed-generation and OpenBao admission tests passed. This demonstrates a
real fixture bottleneck, but the preserved R56 evidence cannot prove it was the
sole cause of the timed-out PKI HTTP request. Initial bootstrap actor tunnels
still have separate locking and are not covered by this managed-generation fix.
Full lifecycle verification remains outstanding.

R57 stopped before the full lifecycle: 69 of 70 mandatory top-level
prerequisites passed and none was skipped. The sole failure was the isolated
stock Erlang/MQTT precondition, whose 100-second total budget elapsed before
25 consecutive seconds of observed readiness. Its preserved final status says
the broker was started, and the log shows listeners started, but this is not a
pass of sustained readiness or the later QUIC checks. Evidence:
`/private/tmp/rtk-complete-script-lifecycle-r57.log`,
`/private/tmp/rtk-deployment-lifecycle.7YsT30/native-prereq.jsonl`, and
`/private/tmp/rtk-erlang-stock-precondition-2897229090/`.
The test-only stock broker budget has been extended to five minutes for its
image setup and emulated startup; its 25-second stable readiness, original
owner checks, QUIC application and VM-argument checks are unchanged. A native
retest and a complete lifecycle run are required.

R58: all 70 required prerequisites and both initial and recovery preflights
passed. The official resumed create passed the prior issuer and managed
OpenBao rollout blockers, applied 297/297 resources, then failed during final
PVC verification. While the request was waiting, the original isolated
PostgreSQL PVC was observed as Bound to its recorded synthetic PV. The isolated
wait adapter incorrectly consulted only the generic claim controller, which
explicitly excludes the foundation PostgreSQL PVC. Evidence:
`/private/tmp/rtk-complete-script-lifecycle-r58.log`,
`/private/tmp/rtk-deployment-lifecycle.JVVbpZ/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-1776021029.log`, and
`/private/tmp/rtk-isolated-create-evidence-1996946957`.

A focused test reproduced the missing original foundation binding and foreign
owner acceptance checks. The isolated wait now checks the original foundation
PVC and PV UIDs, binding, CSI identity and StatefulSet owner; other claims keep
the generic controller path. Real Kubernetes is not represented by this
fixture. Separately, the production plan previously reported every PVC wait
error as definitely unbound. It now preserves an existing safe resource rollout
blocker, cancellation, or reports binding unverified when the cause is unknown.
The original owner checks and required Bound state remain. Focused regression
tests passed; full lifecycle and health verification remain outstanding.

R59: all 71 native prerequisites and both storage prerequisites passed, the
initial create and same-generation recovery preflights returned GO, and the
resumed create passed the previous issuer and OpenBao rollout stages and
applied 297/297 resources. The final PVC wait timed out on the isolated
OpenBao audit claim even though the fixture PVC was already Bound to its
original synthetic PV. The generic claim allocator excludes all four
foundation-owned volumes, whereas the R58 wait adapter handled PostgreSQL
alone. As resource verification order varies, this exposed the same gap for
OpenBao data/audit and Redis. Evidence:
`/private/tmp/rtk-complete-script-lifecycle-r59.log`,
`/private/tmp/rtk-deployment-lifecycle.soqMot/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-2571331803.log`, and
`/private/tmp/rtk-isolated-create-evidence-1268154694`.

The isolated adapter now observes the recorded original foundation PVC/PV
identities, binding, CSI handle and, for StatefulSet claims, original owner
for all four foundation volumes. It creates no replacement identity or volume.
The new table-driven test reproduced the missing cases before the fix and
passed after it, including pending and foreign-identity cases. This is evidence
about the isolated fixture, not a real Kubernetes storage failure. The full
lifecycle and health verification remain outstanding.

R60: all 72 required native prerequisites passed, both original and
same-generation recovery preflights returned GO, and resumed create applied
and verified 297/297 resources, including the foundation PVC wait that failed
in R59. The required in-deployment health acceptance then failed with custody
inputs unavailable, four Kubernetes read errors, and a missing shared artifact
bucket. Evidence: `/private/tmp/rtk-complete-script-lifecycle-r60.log`,
`/private/tmp/rtk-deployment-lifecycle.FB6VJX/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-158176135.log`, and
`/private/tmp/rtk-isolated-create-evidence-2057897261`.

Rollout acceptance was rebuilding health context instead of reusing its
qualified release image and selected Kubernetes identity. An unavailable
custody image also caused independent health reads to lose their frozen
identity; the isolated kubectl rejected that alternate flag ordering. The
isolated provider separately omitted the configured, pre-existing shared
artifacts bucket and scoped credentials. Rollout health now reuses the exact
compiled release and Kubernetes identity. Independent health retains its
selected frozen identity even when custody inputs fail, uses an explicit
environment image first, and, absent an override, reads the installed selected
Controller's immutable image for the inspection helper. This does not change
any version or compare it to another release. The provider fixture now models
the selected existing private artifacts bucket, authenticates its scoped key,
and validates signed reads; invalid keys remain rejected. Targeted tests cover
these paths, including actual isolated kubectl and S3 calls. Full lifecycle and
post-closure health validation remain outstanding.

R61: all 78 prerequisites and both create preflights passed. The resumed
execution later stopped during the post-cutover OpenBao custody transport
projection barrier, before final workload deployment. The outer execution was
configured for 360 minutes; the report incorrectly attributed an inner rollout
deadline to that total timeout. The saved synthetic Pod status showed the
original MQTT PKI process running but not Ready, and the test adapter reported
a rejected custody ConfigMap refresh without identifying its specific guard.
These facts do not establish the precise guard that rejected the refresh or a
real Kubernetes failure. Evidence:
`/private/tmp/rtk-complete-script-lifecycle-r61.log`,
`/private/tmp/rtk-deployment-lifecycle.ba3Wtc/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-3693580865.log`, and
`/private/tmp/rtk-isolated-create-evidence-1021021949`.

The barrier now distinguishes its own rollout deadline from an actual parent
cancellation or owner failure. The isolated ConfigMap adapter records fixed,
non-secret rejection boundaries and preserves context cancellation. Its native
atomic projection and idempotent recheck test is now a required lifecycle
prerequisite. Exact original owners and actual mounted snapshots remain
required. Focused tests passed; the intermittent projection failure's precise
cause and the complete lifecycle/health result still require confirmation.

R62: all 80 required native prerequisites and both create preflights passed.
The resumed official create crossed the prior OpenBao transport projection
barrier, applied and verified 39/39 resources in managed issuer completion,
then stopped because the selected stage inventory was unavailable. The complete
isolated lifecycle lasted 5,740 seconds. The last saved native diagnostic was
`original current native child records unavailable`, which did not identify
which native owner or guard failed. The retained status shows MQTT PKI running
but NotReady; matching retained container and image IDs do not prove this was
the owner responsible for the inventory failure. Evidence:
`/private/tmp/rtk-complete-script-lifecycle-r62.log`,
`/private/tmp/rtk-deployment-lifecycle.QbaNDs/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-2459458832.log`, and
`/private/tmp/rtk-isolated-create-evidence-1603691819`.

The isolated native inventory adapter now records bounded workload and input
resource identifiers and identifies the failed parent, captured input, Pod,
process, or ReplicaSet guard without recording Secret data. These are diagnostic
changes only: the existing original-identity checks remain in force. The new
focused test reproduces and distinguishes five failures. The specific R62 guard
is not known from the retained evidence, and the complete lifecycle and health
result remain outstanding.

R63: all 80 native prerequisites passed; fresh-create and same-generation
recovery preflights returned GO. The resumed isolated create stopped after
6,405 seconds waiting for Account Manager readiness in managed issuer
completion. The Account application was serving health requests, but its
management sidecar logged CRL requests to the isolated Controller failing
with deadline, connection-reset and EOF errors. The Controller's saved log
contained TLS handshake failures including timeouts. These observations do not
establish whether the MQTT failures below caused this sidecar transport failure.

The same run independently exposed a concrete resource-setting defect. The
synthetic MQTT primary container was declared with a hard-coded 512 MiB memory
limit and repeatedly lost EMQX children to cgroup OOM: two observed generations
reported 31 and 14 OOM kills respectively. Its PKI sidecar's local readiness
endpoint returned HTTP 200 while MQTT port 8883 was unavailable. The create
and upgrade paths share the renderer that imposed this limit despite the
selected environment specifying MQTT requests and no limit. Preserved evidence:
`/private/tmp/rtk-complete-script-lifecycle-r63.log`,
`/private/tmp/rtk-deployment-lifecycle.aHWblp/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-1133789710.log`, and
`/private/tmp/rtk-isolated-create-evidence-830104172`.

The shared MQTT renderer now reads request CPU, request memory, and optional
memory limit from the selected environment; it does not invent a limit when
unset. The isolated lifecycle explicitly supplies its own 1536 MiB test limit;
no actual environment setting or data was changed. Separately, create-stage
workload acceptance now reads only namespaces containing selected stage
resources, while full preflight, full environment acceptance, and other
recovery inventory callers retain their complete inventories. A focused
regression reproduced an unrelated namespace blocking the selected stage before
the change and verified selected-namespace failures remain blocking after it.
The cause of the Account Manager sidecar connection errors and complete
lifecycle/health success remain to be verified by further execution.

The isolated native transport previously created and removed a utility Docker
container for every TCP connection or readiness probe. This adds process and
container startup to actual TLS requests and probe deadlines; it is a plausible
contributor to test latency, but R63 evidence does not prove it alone caused
the Account Manager failure. For an exact original, running, read-only,
capability-dropped Pod sandbox using the selected immutable utility image, the
fixture now executes the fixed byte relay inside that sandbox under the same
non-root UID. It keeps original target/owner checks and the existing separate
utility-container fallback for other native targets. The real-container test
requires actual response bytes, rejects a foreign or stopped target and a closed
port, verifies the fallback, and checks no new utility container is created
for sandbox probe or forwarding. A single local comparison took 6.20 seconds
before and 5.10 seconds after for the initial real test; this is not a full
lifecycle benchmark.

### 2026-11-26 isolated complete-flow attempt R64

The official shell flow passed both the initial create preflight and the
same-generation resume preflight, resumed after the intentional interruption,
and advanced through Account Manager, issuer, ingress, workload rollout,
resource verification and the execution journal. Post-deploy acceptance did
not pass. The selected synthetic environment had support tickets disabled,
while the checker read the invoking checkout's enabled support setting and
incorrectly required three support Secret bindings. Billing lifecycle flag
resolution had the same separate workspace lookup. The check now carries the
selected resolved configuration into SecretStore checks; a regression uses
opposite settings in the invoking and selected workspaces. This change does
not modify any environment settings or credentials.

The same health attempt also reported that a native custody inspection Job
could not complete admission and its cleanup could not be verified. The
isolated controller retained only its last error, masking the initial cause;
it now records each custody bridge rejection when it happens. PKI runtime was
still waiting on inspection Jobs after the outcome had already become NO-GO, so
the exact isolated create process was interrupted; subsequent cancellation
errors are consequences of that interruption, not independent diagnoses. The
full isolated Go test recorded 7702.73 seconds including interruption and cleanup.
Preserved logs: `/private/tmp/rtk-complete-script-lifecycle-r64.log`,
`/private/tmp/rtk-deployment-lifecycle.EikHoM/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-243668852.log`, and
`/private/tmp/rtk-isolated-create-evidence-26271423`. Full end-to-end health
and closure still require a passing rerun. No live environment was deployed.

### R65 final workload ordering

Both isolated create preflights passed and the second used the same parent plan.
The formal resumed create advanced past the earlier Account Manager issuer
failure and into the final workload rollout. The final Account Manager sidecar
exited when its configured Controller endpoint returned connection refused
while the Controller was being updated; the Account Manager rollout subsequently
exceeded its individual 300-second limit. That is an observed failure in the
isolated runtime, not proof that a real Kubernetes kubelet cannot restart the
sidecar. The attempt did not reach final health. Evidence:
`/private/tmp/rtk-complete-script-lifecycle-r65.log`,
`/private/tmp/rtk-deployment-lifecycle.sLtQhg/events.jsonl`,
`/private/tmp/rtk-isolated-lifecycle-2160669393.log`, and
`/private/tmp/rtk-isolated-create-evidence-81735504`.

Earlier bootstrap definitions explicitly order Controller before the
Account Manager and CertIssuer, but the shared final workload compiler had not
carried those dependencies into its create/upgrade plan. It now uses the
selected workload's explicit service URLs to order Controller and CertIssuer
before their consumers. When the actual OpenBao Pod declares a PKI database,
the selected PostgreSQL is ordered before OpenBao; Controller is ordered after
OpenBao unless its declared dependencies or configured Controller reference
would form a cycle. Unrelated endpoints and unconfigured database dependencies
are not added. Existing native phase execution waits for explicitly declared
workload dependencies before applying their consumers. Regression tests cover
plan order, absent optional dependencies, conflicting root references, and
interruption/resume, and complete compiler tests pass for dev, staging and
prod. A complete official isolated flow and health check are still required.

### R66 isolated test resource cleanup

The formal flow again passed initial and same-generation resume preflights,
but the isolated Docker VM ran out of memory before deployment completed.
Docker's host log recorded its OOM killer and daemon exit 137. Archived logs
showed at least six older isolated test owners still active near the failure;
the test cleanup had used a shared 40-second deadline while inspecting and
removing historical containers one by one. This could leave earlier native
processes running across test runs. The previous failure is therefore evidence
of isolated test resource accumulation, not evidence of a Linode failure.

The isolated harness now performs a final owner-scoped cleanup, verifies the
full random owner label and network identity, and removes matching containers
in a batch. It refuses to remove a network containing a foreign container.
A real Docker test confirmed the foreign container survives, and a 120-container
fixture confirmed batching and rejection of a mismatched owner. The test logs
its owner for diagnosis; if the Docker daemon is already unavailable the
cleanup reports failure and recovery must occur after the daemon returns.
The archived owner/container inventory and logs are retained under
`/private/tmp/rtk-stopped-test-logs-nri74m1y/`; the test run and journal are
`/private/tmp/rtk-complete-script-lifecycle-r66.log` and
`/private/tmp/rtk-deployment-lifecycle.kFJGUO/events.jsonl`. No live cloud
environment was changed. Full isolated closure and health still require a
passing rerun.

### R67 isolated token projection deadline

The full isolated shell flow passed its original create preflight, intentionally
interrupted creation, and passed recovery preflight with the same plan digest
`55099ee1b51d204b2ff75ddf40336ba03aeaf8caec389b9f6420356e718e117a`.
It then progressed through Account Manager, issuer, controller and MQTT PKI
stages, but the isolated harness reported two projected-token writer timeouts
for Log Ingester and CertIssuer. The helper's fixed 20-second Docker process
limit made either timeout a terminal test failure; the isolated deployment was
then safely interrupted and retained its journal. The native test exited FAIL
at 4762.87 seconds. The exact Docker-side cause of the slow writers was not
captured; do not infer a live cloud or storage failure. A transient issuer CRL
GET returned 503 before initial CRL creation and then returned 200. Docker
remained available, and owner-scoped cleanup left no containers, networks or
volumes belonging to this run's random owner. Preserved evidence:
`/private/tmp/rtk-complete-script-lifecycle-r67.log`,
`/private/tmp/rtk-deployment-lifecycle.S0mR7P/events.jsonl`, and
`/private/tmp/rtk-isolated-lifecycle-681995582.log`.

A regression reproduced the fixed deadline rejecting a simulated valid
21-second writer. The test-only helper now permits up to 90 seconds, bounded
by the caller's context, and records slow helper duration and phase without
token contents. It does not retry an uncertain atomic write. The slow-writer
regression, actual native volume and namespace verification, declared token
lifetime, readonly custody volume, concurrent native rotations, and
owner-scoped failure tests passed. Results are retained in
`/private/tmp/rtk-projection-slow-red.log` and
`/private/tmp/rtk-projection-slow-green.log`. A complete official flow must
still pass; the longer test helper allowance does not establish why Docker was
slow or guarantee a successful full run.

### R68 complete rollout and custody admission

The official isolated flow passed initial create and same-generation recovery
preflights with plan `ddace71b1837767aa56ea34df76103bad30177a0972a8b1811b31f66c62e2636`,
then completed rollout of all 297 selected resources. During the final rollout,
Controller and CertIssuer became ready before their dependent workloads, and
Account Manager passed readiness. The subsequent health check failed custody
admission; public CertIssuer, workload runtime and selected-environment secret
bindings passed. PKI runtime and provider checks were not completed because
the already failing isolated deployment was interrupted after preserving its
evidence. They must be rerun; cancellation-related errors do not establish
additional independent failures. The total Go test duration was 6500.58 s.
Evidence: `/private/tmp/rtk-complete-script-lifecycle-r68.log`,
`/private/tmp/rtk-deployment-lifecycle.PPTxrx/events.jsonl`, and
`/private/tmp/rtk-isolated-lifecycle-2622350550.log`. A private synthetic
snapshot of the journal and Kubernetes objects is retained at
`/private/tmp/rtk-r68-custody-investigation/`.

Inspection of that snapshot found the recorded owner scope, matching canonical
receipt digest and active Service Root intact. The isolated controller compared
a JSON-decoded map with a typed nested Go value by raw serialization hash;
equivalent client/server objects serialized fields in different orders. After
normalizing both to JSON objects the actual recorded owner scope passed. A
second pre-rerun check of the five saved health Jobs found that the Factory
Enrollment job correctly used its PKI sidecar security profile, while the test
controller compared only the first application container. It now also uses the
same sidecar selection as the maintained health check, only for an original
journal-owned Deployment and the same generation. All five saved Jobs passed
owner and recipe admission; tests still reject changed scope and a foreign
namespace. Diagnostic logs: `/private/tmp/rtk-r68-custody-red.log`,
`/private/tmp/rtk-r68-sidecar-red.log` and
`/private/tmp/rtk-r68-custody-all-green.log`. These are isolated test-model
corrections; no live configuration, identity or data was changed. Complete
closure and health still require a successful official rerun.

### R69 health check results and foundation discovery

The isolated official create flow again passed both create preflights for the
same parent `638b70ad73dc3bf1c7c5d49b447956f01e9f27d35fe335a14c2bce4c5606ff74`,
completed the 297-resource rollout, and reached final health. Custody admission
now passed along with 15 other required checks. The check ended with two
unresolved results: the public CertIssuer mTLS probe reported `PROBE_TIMEOUT`,
and PKI runtime could not discover the PostgreSQL Pod needed for registry/CRL
queries. Full test result: FAIL after 6682.90 seconds; retained logs:
`/private/tmp/rtk-complete-script-lifecycle-r69.log`,
`/private/tmp/rtk-deployment-lifecycle.oplfxK/events.jsonl`, and
`/private/tmp/rtk-isolated-lifecycle-3336590774.log`.

The prior preserved isolated object snapshot showed PostgreSQL's StatefulSet
template had its selected app label while the native-process Pod published by
the test controller had no labels. Consequently normal Kubernetes label
selection returned no Pod for multiple PKI checks. The isolated controller now
copies the actual template labels for both PostgreSQL and Redis without changing
the original template. A real invocation of the isolated Kubernetes selector
confirmed the health query finds the original PostgreSQL Pod; original owner
and PVC-binding tests still pass. Results:
`/private/tmp/rtk-r69-foundation-labels-red.log`,
`/private/tmp/rtk-r69-foundation-labels-green.log`, and
`/private/tmp/rtk-r69-foundation-selector.log`.

The public probe's earlier generic error discarded which substep had timed out,
so the underlying R69 cause cannot be determined from the retained evidence.
The reporting path now includes only a fixed allowlist of safe timeout stages;
it does not expose raw command output or credentials. Tests cover a recognized
stage and rejection of untrusted text. This diagnostic improvement does not
claim the mTLS timeout has been fixed. A further complete official flow and
health check are still required; no live environment has been changed.

The R70 isolated official create and same-generation resume passed both
preflights, then stopped at the final PostgreSQL StatefulSet rollout. The
preserved objects showed the same Pod and owner, but the final selected template
added `rtk.cloud/pki-consumer`; the test controller incorrectly rejected that
label-only update. The isolated observer now permits only template label changes
when Pod UID, owner, process status and the rest of the Pod still match. Tests
reject changed owner, process, Pod specification and deletion; replay of the
actual retained snapshot passed. Evidence:
`/private/tmp/rtk-isolated-lifecycle-1966826058.log` and
`/private/tmp/rtk-r70-failure/`.

R71 passed both preflights, reached 297/297 and passed the former PostgreSQL
rollout. Final health reported 16/18 required checks passing: custody and
workloads passed, while public CertIssuer timed out during socket-path read and
MQTT committed CRL state was unreadable. The MQTT process logged transient
OpenBao 503 and controller transport failures; those facts do not establish the
cause of the CRL check failure. Evidence:
`/private/tmp/rtk-isolated-lifecycle-3348931534.log`,
`/private/tmp/rtk-deployment-lifecycle.tNG0Db/events.jsonl`, and
`/private/tmp/rtk-r71-failure/`.

A targeted concurrency regression reproduced an unrelated Account Pod exec
blocking on the custody Job lock. The isolated routing now rejects names that
cannot belong to a custody Job before acquiring that lock; same-owner custody
routing remains checked. This removes the demonstrated contention, but does not
alone prove it caused the R71 timeout. The private failure diagnostic collector
also retains nonempty native exec stderr files at mode 0600; previously they
were skipped because their filenames lacked `log`. Focused positive and negative
tests passed. Full isolated script and health must be rerun, and MQTT CRL remains
unresolved until verified. No live environment or automatic rollout was changed.

R72 again completed the same-generation create/resume and all 297 resource
applications. Public CertIssuer health passed after the isolated custody routing
fix; this is a successful outcome, not proof that lock contention was the only
possible cause of its earlier timeout. Required health still failed 2/18:
custody reported that its helper Pod list was not uniquely usable, and the
Log Ingester MQTT-server CRL check reported unreadable durable state. Offline
replay of the retained original Log Ingester Pod, owner and both MQTT CRL paths
confirmed its admitted custody consumer selection; no native OpenBao read was
replayed. Actual Log Ingester logs included temporary OpenBao 503 and transport
errors, but the previous summary did not distinguish consumer lookup, native
readback and running projection. Evidence:
`/private/tmp/rtk-isolated-lifecycle-965865321.log`,
`/private/tmp/rtk-deployment-lifecycle.n7WhNX/events.jsonl`,
`/private/tmp/rtk-r72-final/`, and `/private/tmp/rtk-r72-consumer-snapshot.log`.

The custody Pod-list error now preserves sanitized Kubernetes error classes and
separately reports malformed or multiple-Pod responses, keeping the original
unique-Pod checks. CRL health reports only fixed safe stages for consumer
selection, committed readback and running projection while retaining classified
underlying Kubernetes failures; tests verify no raw error content leaks. These
are diagnostic improvements; neither the custody nor MQTT CRL failure is yet
claimed fixed. Repeat the complete isolated flow to obtain the concrete failure
and retain its diagnostics; do not change any live environment.

The R73 official isolated create, controlled interruption, and same-generation
resume again passed both preflights and applied all 297 resources. The
post-deployment health check passed 17 of 18 required checks; custody and public
CertIssuer passed, while the Log Ingester MQTT CRL readback failed. Evidence is
in `/private/tmp/rtk-deployment-lifecycle.CSsDiC/events.jsonl`, with the isolated
state snapshot in `/private/tmp/rtk-r73-failure`.

An offline replay of that snapshot, using the same OpenBao backend selection,
showed that the original Log Ingester Pod had no pod-level securityContext and
that the custody helper rejected this otherwise valid pod profile before
creating its Job. A regression test reproduced this rejection; the helper now
copies pod-level security settings when present without requiring or inventing
one, and retains the container's original securityContext. Its original owner,
identity, trust, and scoped native readback checks remain in place. Focused
custody/CRL regression tests passed (`/private/tmp/rtk-r73-crl-regression.log`).
The offline replay does not prove live OpenBao readback or full deployment
acceptance; a new complete official isolated lifecycle is still required.

R74 passed both preflights and reached 292/297 resources but the Account
Manager rollout did not verify readiness within its per-resource timeout, so it
did not reach final health. The isolated failure evidence is in
`/private/tmp/rtk-deployment-lifecycle.GpICZG/events.jsonl` and
`/private/tmp/rtk-r74-failure`. The native Account application had started;
its management sidecar logged intermittent Controller timeouts, EOF and one
403. Similar messages also occurred in R73, which passed this rollout, so they
are not by themselves an established root cause.

Investigation found that the isolated rollout controller imposed an extra
HTTP `/v1/health` readiness probe on the Account image even when the Pod did
not declare one. A red/green regression confirmed that this extra condition
could reject an otherwise valid original workload. The isolated controller now
checks original processes and declared startup/readiness probes only, matching
Kubernetes semantics. The separate initial Account runtime still checks its
real HTTP health endpoint. This correction is justified independently; the R74
log lacks enough detail to prove it caused that timeout. A fixed, sanitized TCP
probe classification was added so a future timeout identifies the failed kind
without exposing command output. Focused regressions passed in
`/private/tmp/rtk-r74-final-focused.log`. Complete official-script lifecycle
and health verification are still required.

R75 again passed both preflights but failed at resource 292/297 when the
Account Manager's declared TCP readiness probe did not complete successfully.
The added safe classification recorded `declared TCP connection failed` in
`/private/tmp/rtk-deployment-lifecycle.dVpZey/events.jsonl`; the earlier extra
HTTP probe was not the only possible cause. Synthetic owner/process logs are in
`/private/tmp/rtk-isolated-create-evidence-1908395742`, and a pre-failure
resource snapshot is in `/private/tmp/rtk-r75-rollout-snapshot`. They do not
prove whether the socket was closed or Docker management overhead exhausted
its independent eight-second fixture deadline.

A focused regression reproduced the same generic TCP failure when the local
Docker exec started slowly while the approved rollout remained within its
original deadline. The isolated TCP helper now respects its parent rollout
context for Docker inspection and startup; the actual TCP connect retains its
one-second timeout, and context cancellation still stops the operation. The
same test verifies a slow operation and prompt cancellation. A real isolated
native-container test also passed, including wrong-port, foreign-owner and
stopped-target rejection (`/private/tmp/rtk-r75-tcp-regression.log` and
`/private/tmp/rtk-r75-final-focused.log`). These results eliminate one proven
false failure condition but do not establish that it caused R75; full official
script lifecycle and health must be verified again.

R76 again passed the fresh and same-generation recovery preflights, then the
formal isolated create reached 292/297 resources and failed on Account Manager
readiness within its 300-second resource deadline. The declared TCP probe was
reported as failed; during the wait, a direct TCP connection from the exact
new test-owned Pod sandbox to both ports 8080 and 18443 succeeded. The old
Pod had already been replaced before the second observation, and the new
sandbox's owner and Deployment UID were checked. This shows that the target
was reachable at that observation time; it does not prove every subsequent
probe succeeded or identify the stalled synchronization boundary. The health
check was not reached. Logs are in
`/private/tmp/rtk-isolated-lifecycle-2038286299.log` and
`/private/tmp/rtk-deployment-lifecycle.yVMTvl/events.jsonl`; synthetic snapshots
and failure evidence are in `/private/tmp/rtk-r76-rollout-snapshot` and
`/private/tmp/rtk-isolated-create-evidence-2130729940`. The prior 8-second
fixture timeout correction is therefore insufficient to conclude this issue
is fixed. Investigate the shared isolated-runtime observation, execution, and
transport synchronization with a focused reproducer before another long run.

A focused synthetic concurrency regression independently reproduced a shared
lock problem: while `isolatedDeploymentRuntime.execute` waited for an owned
container command, unrelated native inventory observation could not acquire
its runtime lock. The command can depend on the same modeled API or another
native workload, so this lock scope can create a dependency cycle. The isolated
runtime now releases the lock for the command, then verifies the captured
original generation and resource snapshot before returning its result. The
regression verifies both simultaneous observation and rejection of a replaced
generation. Focused concurrency, probe, and owner regressions passed in
`/private/tmp/rtk-r76-exec-concurrency-focused.log`. R76 evidence alone does
not establish that this lock was responsible for that timeout; the complete
formal isolated lifecycle and health still need a new passing run.

R77 passed prerequisites (393.923 seconds), fresh preflight and recovery
preflight, and exercised the official interrupted and resumed create. It again
failed at 292/297 on Account Manager readiness after 6771.96 seconds in the
lifecycle test; final health did not run. During the failing rollout, the
new test-owned Account sandbox was identified by exact owner and Deployment UID.
Both ports 8080 and 18443 were open, and the same Docker exec/Perl TCP probe
used by the fixture returned success for port 18443 while the formal check was
waiting. This is a point-in-time observation, not evidence that every
concurrent probe succeeded. Factory Enroll also exhibited a slow observation
with its declared port open, but eventually passed. The prior exec lock fix
therefore addresses a reproduced defect and is not sufficient to fix this
full-flow timeout. Logs are in `/private/tmp/rtk-deployment-lifecycle.mTFGHN`,
`/private/tmp/rtk-isolated-lifecycle-956220583.log`, and
`/private/tmp/rtk-isolated-create-evidence-2193773187`; the private synthetic
snapshot is `/private/tmp/rtk-r77-rollout-snapshot`.

R76 and R77 both recorded a pending `video-cloud-api-pki` dependency failing
at the end of the Account Manager's five-minute readiness wait. The native
reconciliation path was found to prepare another deployment's projected
volumes while holding the shared observation mutex; a focused regression
reproduced the resulting unrelated observation blockage. This correlation does
not by itself prove every cause of the original timeout.

The isolated workload runner now prepares native volumes outside that mutex,
with an explicit in-progress generation. The original owner and snapshot are
rechecked before proceeding; concurrent reads cannot claim that generation is
Ready, duplicate launch and execution are rejected or wait, and cleanup waits
for in-progress preparation and prevents new launches. The test-only stalled
Account observation also saves a private goroutine stack for diagnosis without
changing readiness or its deadline. The new regressions are included in the
official isolated lifecycle script. Focused tests, including Go's race detector,
passed (`/private/tmp/rtk-r77-reconcile-final-race.log`). The full isolated
create/interruption/resume/health path has not yet passed with this change.

R78 stopped in the prerequisite suite before preflight: the new preparation
helper assumed the runtime mutex was held, but direct native custody/hostname
fixture callers used the public launch method without that lock, causing an
unlock panic. The complete failure log is
`/private/tmp/rtk-deployment-lifecycle.zpNLmW/native-prereq.jsonl`. The launch
and status-record methods now acquire the lock for direct callers, with
separate explicitly locked methods for the already-locked rollout and OpenBao
OnDelete paths. The actual native custody and hostname tests, run with the
formal pinned PostgreSQL fixture, passed together with the focused concurrency
checks (`/private/tmp/rtk-r78-direct-launch-regression.log`). A complete new
script run is still required.

R79 passed prerequisites, fresh preflight, intentional interruption, and the
same-generation recovery preflight. The resumed official create again returned
NO-GO at Account Manager (292/297); the 6892.646-second lifecycle test did not
reach health. Its new Account application process was running, but the native
PKI management sidecar exited with `controller GET returned HTTP 403`. Thus a
real native process failure is observed in this synthetic execution, separate
from the earlier slow observation. The precise GET endpoint and denial branch
were not logged: it could be a CRL or root-policy GET, and the controller may
deny management identity or consumer scope. The captured synthetic Controller
configuration includes `account-manager` among Service consumers, so absence
from that particular list is not established as the cause. Do not change the
environment or relax authorization based on this incomplete evidence.

The new wait watchdog also captured the Account observation reconciling a
separate generation while waiting for `docker stop` of its old sandbox under
the shared runtime mutex. The volume-preparation lock change is therefore not
sufficient to remove every long shared-lock path. The exact stack and synthetic
snapshots are retained in
`/private/tmp/rtk-isolated-create-evidence-3270063305`,
`/private/tmp/rtk-r79-rollout-snapshot`, and
`/private/tmp/rtk-deployment-lifecycle.G0suKg`; the formal create log is
`/private/tmp/rtk-isolated-lifecycle-2563380705.log`.

The R79 stall stack showed Account readiness reconciling another native
workload while that workload's old sandbox was stopped under the shared mutex.
A focused test reproduced that blockage. The isolated replacement and managed
OpenBao OnDelete paths now fence the exact active generation but release the
shared observation mutex while stopping the original, then recheck the owner
before proceeding. The existing retirement-with-deleted-parent path remains
separate. The stop, original owner, concurrent observation, and Go race tests
passed (`/private/tmp/rtk-r79-stop-final-race.log`).

R79's preserved Service finalization record predates the failed Account
restart, while its rendered deployment still mentions the session. This is not
by itself an established fault: the product explicitly permits a previously
installed subject to repeat its ACK for sealed/expired sessions, and the 403
was logged on GET rather than ACK. A fixed, synthetic-only, read-only registry
summary is now retained on failure. It selects issuer status, Account issuance
metadata and session status only, never keys, tokens, CSRs or certificates.
The query was checked against an isolated PostgreSQL container
(`/private/tmp/rtk-isolated-registry-sql-check.log`). The exact 403 branch and
complete lifecycle/health result remain unverified.

### R80–R81: readiness observation and dependency reconciliation

R80 passed both isolated create preflights (same plan and generation), but the
resumed create timed out waiting for Factory Enroll before health could run.
Its declared TCP port was independently reachable inside the isolated sandbox;
the retained readiness error did not distinguish a failed socket connect from
a failed Docker exec. Evidence: `/private/tmp/rtk-deployment-lifecycle.KTew0M`,
`/private/tmp/rtk-isolated-create-evidence-1173910956`, and
`/private/tmp/rtk-r80-rollout-snapshot`. The fixture's native TCP probe now
requires its fixed success marker and distinguishes socket refusal from
transport failure. Real isolated Docker transport and cancellation tests passed
(`/private/tmp/rtk-r80-tcp-diagnostic-regression-v2.log`). This diagnosis does
not establish that a live Kubernetes service would have the same problem.

R81 again passed both isolated preflights and reached the final 297-resource
plan. Factory Enroll passed near its rollout limit, but Account Manager later
failed at 292/297; no health check ran. The retained test-only watchdog stacks
show Factory Enroll readiness synchronously preparing another generation's
volume and Account readiness synchronously stopping another generation. During
the latter, Account's PKI sidecar exited after a Controller connection reset;
the earlier R79 HTTP 403 remains independently unexplained. Evidence:
`/private/tmp/rtk-deployment-lifecycle.Si64J4`,
`/private/tmp/rtk-isolated-create-evidence-3271560617`,
`/private/tmp/rtk-r81-factory-snapshot`, and
`/private/tmp/rtk-r81-rollout-snapshot`.

The isolated runtime now schedules at most one admitted dependency recovery
scan asynchronously so that the current workload can retry its actual
readiness probe without waiting for another generation's preparation or stop.
The original cancellation, ownership, generation and readiness checks remain.
The focused concurrency, original-owner, cleanup and race tests passed
(`/private/tmp/rtk-r81-scheduled-reconcile-race.log`). This is not yet proof
of the complete create, interruption, resume, finalization and health flow;
the formal isolated lifecycle must be rerun.

R82 passed both isolated preflights but resumed create failed during
`video-cloud-logingester` rollout, before health. The new background scan used
the individual observation request's context. A focused test reproduced that
ending the observation cancels an admitted dependency's ongoing generation
transition. R82's retained log reports an unavailable original Pod namespace
stop and an incomplete native generation, but does not by itself prove that
request cancellation was its only cause. Evidence:
`/private/tmp/rtk-deployment-lifecycle.PXxdnq`,
`/private/tmp/rtk-isolated-create-evidence-3545403747`, and
`/private/tmp/rtk-r82-background-context-red.log`.

The synthetic controller now runs one bounded background recovery scan under
its own test lifecycle and cancels it on controller close; the actual rollout
request retains its original deadline. Focused request-cancellation,
controller-close, generation-owner, concurrent observation and race tests
passed (`/private/tmp/rtk-r82-background-context-race.log`). Complete formal
create, interruption, resume, finalization and health verification remains
required.

R83 passed fresh and original-generation isolated preflights but the resumed
formal create stopped while reading `video-cloud-logingester` with
`KUBE_COMMAND_FAILED`; health did not run. The reported synthetic `empty-dir`
preparation failure occurred after the formal failure while cleanup was
underway, and cannot establish disk exhaustion as its cause. Evidence:
`/private/tmp/rtk-deployment-lifecycle.TAoZoC` and
`/private/tmp/rtk-isolated-create-evidence-1910412977`.

A focused test reproduced that synthetic native-inventory verification returns
an immediate API failure while the matched exact generation is fenced during
preparation. The isolated inventory now waits for that generation's existing
fence within the original read context, then rechecks the current owner and
actual probes. It does not accept the old ready observation or an unfinished
transition. The existing cancellation, owner-change, concurrent recovery and
race checks passed (`/private/tmp/rtk-r83-inventory-transition-race.log`).
This reproduces a compatible failure mode, not conclusive proof that every R83
read error had that cause. The full isolated lifecycle remains to be verified.

R84 passed fresh and recovery preflights and passed the previously failing
logingester and Factory Enroll stages. The final Account Manager rollout failed
at 292/297, before health: its primary process ran, but the PKI sidecar exited
with `OpenBao identity custody transport admission failed: pki issuer
unavailable` and was not restarted before the rollout deadline. The retained
stack shows the isolated background recovery scan working on a different
workload while Account continued probing. Evidence:
`/private/tmp/rtk-deployment-lifecycle.m3qiqz`,
`/private/tmp/rtk-r84-rollout-snapshot`, and the continuation evidence named in
the event log. This is separate from the unexplained R79 403.

The isolated observer now attempts to restart only the current generation's
exited, owner-verified processes before scheduling unrelated recovery, while
retaining the actual readiness probe and original request deadline. It still
rejects foreign owners and unknown restart outcomes. Focused current-process,
foreign-owner, background-scan, generation-fence and race tests passed
(`/private/tmp/rtk-r84-current-restart-race.log`). Complete formal lifecycle
and health verification remains required; the sidecar's issuer failure may
have an independent cause.


R85 passed both fresh and same-generation recovery preflights, but the formal
resumed create ended NO-GO at 292/297 on `video-cloud-api-pki`; final health
was not run. Its native generation record reports the first launch error as
`isolated native Pod volume empty-dir-root unavailable`, with no stderr in the
retained generation log. Its precise underlying cause is not established.
The background recovery scan logged that error before formal failure, so it
cannot be attributed merely to test cleanup. Account Manager and other services
also waited; the Account sidecar was restarted, but its controller requests
returned resets or timed out. Controller logs record Service trust sweep
denials, issuer-unavailable and handshake timeouts. These are symptoms, not
proof of a single underlying failure. Read-only synthetic registry counts
showed active Service root and intermediate, successful unrevoked permanent
Account Manager and Controller issuances, and a sealed bootstrap session with
Account Manager installation recorded. Evidence:
`/private/tmp/rtk-deployment-lifecycle.xH3gf0`,
`/private/tmp/rtk-isolated-create-evidence-1849995831`, and
`/private/tmp/rtk-r85-rollout-snapshot`.

A subsequent standalone test of the actual native emptyDir translator passed
(`/private/tmp/rtk-r85-emptydir-reproduction.log`); it does not reproduce the
long-run failure and does not rule out cancellation or resource contention.
The R85 native owner evidence recorded 10 different Controller Pod templates,
11 CertIssuer templates, and 6 Account Manager templates. These repeated
restarts are observed test behavior and a candidate for lifecycle simplification;
they do not by themselves establish the cause of the R85 failure. The native
background scan has one five-minute deadline shared among its sequential
workloads, so a late workload can inherit little remaining time; whether that
caused the emptyDir command failure is unknown because its context error was
not retained. Do not claim complete lifecycle or health success.

A focused regression reproduced the shared deadline being consumed before a
target was observed (`/private/tmp/rtk-r85-deadline-red.log`). The isolated
controller now uses a controller-cancelled scan with an independent bounded
context for each workload. The original launch deadline and actual readiness
checks remain unchanged. EmptyDir initialization now preserves context or
command failure classification without logging projected data. Focused tests,
including original-owner, cancellation, concurrent observation, real native
emptyDir and the Go race detector, passed
(`/private/tmp/rtk-r85-per-target-deadline-race.log`). The new regression is
required by the formal lifecycle test script. This repairs a reproduced
isolation-runtime risk, but does not prove it caused R85's TLS failures; the
complete lifecycle and final health still need to pass.


R86 passed the prerequisite and fresh/recovery preflights, crossed the previous
292/297 rollout failure and reached the create script's post-deploy health
check. The script ultimately returned NO-GO: 17 of 18 required checks passed;
`pki.runtime` could not read CertIssuer's committed OpenBao CRL state. Health
did not pass. Evidence: `/private/tmp/rtk-deployment-lifecycle.Q4IQgD`,
`/private/tmp/rtk-isolated-create-evidence-108446822`, and
`/private/tmp/rtk-r86-observation`.

An isolated readiness stack captured Account Manager blocked on the test
controller's shared mutex while a background scan called Docker inspect for
another native workload. The final 297-resource child plan placed the OpenBao
StatefulSet after the Controller and dependent services, because its PKI host
references the Controller and the existing graph deliberately avoids a cycle.
OpenBao's final Pod template differed from its bootstrap template in the
consumer label and readiness probe (plus a null/absent initializer envFrom),
and the resulting replacement sealed the old process before the new process
was unsealed. Controller logs recorded OpenBao KV 503 during that interval.
The OpenBao host also logged Controller timeouts. These are observed timing
and dependency facts, not proof that this one restart caused the later CRL
readback error; all isolated Service CRLs observed before shutdown were valid
and the relevant permanent client issuances were unrevoked.

The bootstrap OpenBao template now carries the same PKI-consumer label as the
final template. When the existing selected TLS settings provide the same
loopback address, CA and server name as the bootstrap profile, final rendering
also retains the verified bootstrap readiness command. An exact comparison
against the retained R86 plan showed that these changes remove its template
drift; focused regression results are in
`/private/tmp/rtk-r86-openbao-template-green.log` and
`/private/tmp/rtk-r86-openbao-plan-diagnostic.log`. This comparison does not
establish that R86's later CRL readback failed because of the restart.

The isolated native controller also now releases its shared observation lock
around Docker inspection and restart, while fencing each owner and rechecking
its original generation before publishing results. Confirmed earlier starts
remain recorded if a later restart fails. This addresses the lock contention
observed in R86; it does not change live environment settings or data. The
public CRL health error additionally classifies a small allowlist of helper
failure stages, retaining sensitive-error redaction. These changes require
another full isolated official-script lifecycle and passing health before a
success claim.

R87 completed the native prerequisites and both isolated preflights with GO,
using the same original-generation plan, but the official resumed create
returned NO-GO at 292/297 after Account Manager failed its 300-second readiness
wait. No final health check ran. The complete Go lifecycle took 7342.74 seconds;
evidence is `/private/tmp/rtk-deployment-lifecycle.ByEziA`,
`/private/tmp/rtk-isolated-create-evidence-2355950823`, and
`/private/tmp/rtk-r87-observation`. The isolated Account Manager application
started and listened; its PKI sidecar reported Controller 403, EOF, connection
reset and issuer-unavailable. The Controller also logged Service listener
trust-sweep authorization denials. The synthetic registry snapshot shows the
Account Manager permanent issuance succeeded, was not revoked, and was not a
bootstrap issuance; Service root and intermediate were active. The session was
sealed, but Controller denials also occurred before sealing. These observations
do not prove why admission failed or whether the prior CRL readback error is
related. The final workload plan stopped before reaching OpenBao, so its final
no-restart behavior remains unverified in the complete flow. The captured
readiness stack included a background container stop but does not establish a
causal deadlock; the prior shared-lock regression alone is not a complete fix.

R87 exposed a reproducible cross-stage template regression. During
`transport-managed-hosts`, the fresh Controller recipe was reconstructed from
the earlier managed-Service base and dropped the already prepared OpenBao
bootstrap/managed overlap trust, mount, and revision annotation. The retained
Controller templates and journal place that regression before the OpenBao
replacement; authorization denials were logged shortly afterward, including
before the session was sealed. Timing alone does not prove this caused the
later Account Manager failure. The fresh transport renderer now retains the
same prepared overlap configuration through cutover, while the partial-recovery
path continues to use its admitted original owner. The focused cross-stage test
failed on the missing CA before the fix and passed for dev and staging after
it. Historical owner/partial-recovery and application-finalization regression
tests also passed (`/private/tmp/rtk-r87-trust-cutover-green.log`).

The isolated registry failure summary now includes only public CRL validity,
server/client issuance status and fingerprints for Service and OpenBao TLS;
its query was executed against a network-isolated temporary PostgreSQL fixture
and verified not to return private sentinel data
(`/private/tmp/rtk-r87-diagnostic-sql-check.log`). Production's existing file
backend compatibility rule rejects the synthetic single-writer production
fixture, so the complete prod create path has not been tested here. R87 did not
reach final health, and another complete official-script lifecycle remains
required.

On 2026-11-29, resuming after the host/application restart found the original
workspace disk unmounted, no lifecycle test process, and the R88 `/private/tmp`
logs and fixtures absent. Mounting the original sparsebundle with the existing
operator mount script restored the checkout and all retained modifications.
R88 had fresh and original-generation recovery preflight GO for plan
`30897e715554d6c694925aa858853cf22f1e0ef658a22885a20c45e8c851f759`, and was
last observed in the 59-resource application-owner stage before interruption;
no complete deployment or health result can be established from the surviving
evidence. Docker Desktop was restarted using its existing data disk. Lifecycle
metadata for 112 original synthetic containers and 8 bounded logs were saved
under `/Volumes/RTKGoBuild/tmp/lifecycle-20261129/prior-observation/`.

The same Video Cloud publication (source `2ffaa9027525b3ee955b9b6d5faa3e090495967f`,
run `43638150439`) and clean source fixture were restored under
`/Volumes/RTKGoBuild/tmp/lifecycle-20261129/fixtures/`. Public registry metadata
was fetched anonymously and digest-checked. The three private Video Cloud
manifests remain unavailable: the official Docker credential helper waits, and
anonymous access is denied. A custom GitHub-token fallback was rejected by
automatic approval review; it was not executed. No complete retry has started.
Use this dedicated persistent directory as TMPDIR on the next run so synthetic
state, script logs and fixture inputs survive restart. This directory contains
isolated test data only; real environment settings, identities and data were
not modified, and Dev rollout remains manually triggered.

2026-12-01 continuation: Docker's official private-registry credential flow
recovered. Exact parent/platform OCI manifests for the same selected publication
were restored and SHA-256 verified using Docker's native commands, with no
custom GitHub-token fallback. The isolated fixture checkout remains clean at
`2ffaa9027525b3ee955b9b6d5faa3e090495967f`. R89 was launched through
`scripts/test-deployment-lifecycle.sh` with persistent test TMPDIR
`/Volumes/RTKGoBuild/tmp/lifecycle-20261129`; the top-level log is
`complete-script-lifecycle-r89.log` and native evidence directory is
`rtk-deployment-lifecycle.1JZtzI` under that same root. Completion and health
remain pending. Docker cache older than seven days was pruned (2.299 GB);
existing images, containers and data volumes were retained.


2026-12-01 R89/R90 results: R89 was safely stopped during native prerequisites
because placing tiny runtime fixture files on the external sparsebundle caused
severe I/O stalls. The original persistent-TMPDIR recommendation above is
superseded: synthetic runtime fixtures use `/private/tmp`, while build cache and
build temporary output remain on `/Volumes/RTKGoBuild`. A supervisor copies
logs and evidence to the persistent directory every 20 seconds. Real environment
stores are not used by these fixtures.

R90 exited 1 after 981 seconds, before the complete lifecycle test started.
The storage prerequisite passed. Native prerequisite results identified two
test timing failures: `TestCreateStageAcceptanceWaitsForRealReadiness/recovers`
made only one observation within its 25ms budget under load, and
`TestIsolatedNativeCustodyHolderCleanup` passed its already-consumed cleanup
context to the independent post-retirement API build/inventory check. The
readiness test now allows two seconds while retaining its exact observation and
rejection assertions. The post-retirement check now has its own two-minute
context derived from the test context. No production timeout, environment
setting, identity or data was changed. Focused verification is in progress;
these edits do not establish a complete lifecycle PASS.

R90 logs/status and copied evidence are retained under
`/Volumes/RTKGoBuild/tmp/lifecycle-20261129/` as
`complete-script-lifecycle-r90.log`, `r90-status.json` and `r90-evidence/`.

Focused verification passed on 2026-12-01:
`TestIsolatedNativeCustodyHolderCleanup` (128.20s), and all three
`TestCreateStageAcceptanceWaitsForRealReadiness` scenarios (2.00s total).
The Go test command exited 0; its log is
`/Volumes/RTKGoBuild/tmp/lifecycle-20261129/timing-regression-20261201.log`.
R91 has now started through the unchanged official complete-lifecycle entry,
using local runtime TMPDIR and periodic persistent evidence backup. Logs/status
are `complete-script-lifecycle-r91.log` and `r91-status.json` beneath the same
persistent directory. No complete result is claimed yet.

R91 native prerequisite result: all 99 required root tests passed, with no
failures or required-test skips (Go execution 485.789 seconds). Storage
prerequisites also passed. Evidence is
`/private/tmp/rtk-deployment-lifecycle.XdVcti/`, periodically copied to
`/Volumes/RTKGoBuild/tmp/lifecycle-20261129/r91-evidence/`.
The complete lifecycle test has started; preflight/create/recovery/health
results are still pending. This native prerequisite success is not a complete
lifecycle or live-environment deployment result.

R91 reached both real shell preflight GO decisions for unchanged plan
`638ac555eb0ff600272e046170a087b6146a6b0b6ff09f0f11c2c01f710683ad`:
fresh create and original-generation recovery. The first create reached the
intentional `isolated test stop before custody` boundary after the OpenBao and
PostgreSQL foundation stages. This expected NO-GO is the interruption under
test, not an unexpected deployment failure. The official recovery script has
started; complete finalization and post-closure health are not established yet.
Logs: `/private/tmp/rtk-isolated-fresh-preflight-4101434545.log`,
`/private/tmp/rtk-isolated-fresh-create-885327662.log`,
`/private/tmp/rtk-isolated-lifecycle-4281261620.log` (recovery preflight) and
`/private/tmp/rtk-isolated-lifecycle-1435798677.log` (resume); periodically copied
under the R91 persistent evidence directory.

R91 has now passed the previously regressed `transport-managed-hosts` stage
(2026-12-01 18:40:48–18:44:28 UTC+8), including OpenBao unseal. A read-only
observation of the actual synthetic Controller after its update confirmed the
prepared OpenBao CA path, manifest path, trust mount and bundle revision were
all retained. The public observation is saved as
`/Volumes/RTKGoBuild/tmp/lifecycle-20261129/r91-controller-cutover-observation.json`.
The same directory's `r91-journal-timing.json` retains public phase/state/timing
fields only, without owner tokens or receipts. Subsequent enrollment and
retirement stages remain in progress; the complete lifecycle and health result
is still pending.

R91 official resumed create completed successfully on 2026-12-01 19:41:09
UTC+8, with `GO ... scope=original-generation-recovery completed=true` and
`overall: PASS required=18 pass=18 fail=0 error=0 blocked=0 skipped=6` for its
in-process health acceptance. All 297 resources passed rollout, verification,
acceptance and ownership. Account Manager passed the former R87 failure point.
OpenBao was retained in the final workload plan; the original two OpenBao
container IDs/start times remained unchanged, recorded in
`r91-openbao-final-workload-observation.json`. The bounded MQTT handoff warning
observed during late readiness was not established as a blocker; the workload
and deployment acceptance subsequently passed without changing settings.

The lifecycle test verified the original parent/owner, byte-identical OpenBao
initialization and unchanged selected synthetic settings before starting the
independent official `check-deployment-health.sh`. Its current log is
`/private/tmp/rtk-isolated-lifecycle-2731419536.log`, backed up under R91 evidence.
That independent result remains pending; full test success is not yet claimed.

R91 independent health result: FAIL 17/18, `pki.runtime`, at 2026-12-01
19:49:27 UTC+8 (498.075 seconds). The exact error was
`PKI_MANAGEMENT_CONTROLLER_SERVER_CRL_MANIFEST issuer
715cfea2-db19-4ee4-81c8-a9c3a393858a: current durable CRL state is unreadable
at consumer-discovery`. Thus R91 is NOT a complete lifecycle PASS, despite the
resumed create's earlier completed=true and in-process 18/18 acceptance.
The complete Go lifecycle exited 1 (7849.146 seconds); supervisor exit 1,
8961 seconds. Final failure metadata/native diagnostics were retained in
`rtk-isolated-create-evidence-881071924`, copied under persistent R91 evidence.

The previous broad error grouped owner, Pod, original binding, cache placement
and enrollment-purpose failures together. Safe allowlisted detail classifications
and focused redaction/error-propagation tests are being added before another
complete run. No verification condition, identity, version or environment
setting is relaxed. Multiple-purpose ambiguity is an unconfirmed hypothesis,
not an established cause; the retained Account Manager binding recipe contains
one Service client purpose. An exact root cause is still required.

R92 diagnostic continuation: fixed allowlisted discovery details now distinguish
original binding, Pod binding, owner chain, cache placement and enrollment
purpose without printing backend messages or credentials. Focused diagnostic,
public reload and sanitized-retention tests passed (4.148 seconds), log
`discovery-evidence-20261201.log` in the persistent lifecycle directory.
These are diagnostic improvements, not a claimed fix for R91's remaining cause.
Failure evidence now retains selected Pod/owner discovery inputs and original
`workload_custody` scopes, excluding Secret data, private keys, general process
environment and arguments. An independent read-only tracker saves Account
Manager declaration/Pod/scope changes to
`r92-account-discovery-observations.jsonl` while the same official full entry
runs. R92 main log/status are `complete-script-lifecycle-r92.log` and
`r92-status.json`; runtime evidence is
`/private/tmp/rtk-deployment-lifecycle.y1b92q/` with periodic persistent backup.
No actual dev/staging rollout or environment setting change has been made.

R92 stopped before complete lifecycle execution: native prerequisites finished
98 passes and one failure. The repeated failure was
`TestIsolatedNativeCustodyHolderCleanup` (142.85s): compilation of the synthetic
Kubernetes API exhausted its independent post-retirement two-minute context.
Supervisor exited 1 after 1020 seconds. Resetting that context (R90 fix) was not
sufficient under cold external-cache I/O. This is a fixture preparation ordering
problem; no real deployment was attempted.

The API fixture now supports preparing its binary under the test context before
starting a bounded native operation, and verifies the same private executable's
hash/mode before launch. All bounded API callers (custody retirement, native
API TLS and native OpenBao auth) prepare it first. The complete lifecycle also
prepares it before initial preflight, rather than building infrastructure after
GO. Operation deadlines were retained. Focused native verification is running
in `prepared-api-regression-20261201.log`; a full lifecycle success is still
outstanding, as is the root cause of R91's standalone consumer-discovery error.

Prepared-API regression verification passed: native custody cleanup and actual
post-retirement TLS/API/inventory path passed in 146.06 seconds, with fixture
compilation before the operation contexts. Diagnostic and privacy/retention
checks also passed; Go command exited 0 (147.593 seconds).
Log: `prepared-api-regression-20261201.log` in the persistent lifecycle directory.
R93 started through the unchanged official complete entry with all API fixture
callers preparing infrastructure before bounded operations. Logs/status:
`complete-script-lifecycle-r93.log`, `r93-status.json`; read-only Account Manager
trace: `r93-account-discovery-observations.jsonl`. Remaining R91 standalone
consumer-discovery cause remains unproven; R93 success is not yet established.

R93 continuation observation (2026-12-01, UTC+8): all 99 native prerequisites
passed. Fresh and same-generation recovery preflight both returned GO for
`a9b859cfe8b82dffdd69b196d409c2d849ee55ff945182471c86c16d6864b541`.
Controlled interruption was preserved, and resumed create advanced through
Device/App trust and transport enrollment to managed host transport. Selected
Account Manager scope, original client path, ServiceAccount and memory cache
placement match. This is intermediate progress; standalone health has not yet
passed. Read-only process observations are additionally retained in
`r93-account-process-observations.jsonl` (IDs/start times/ownership only).

R91's final native diagnostic mentioned email-worker process identity. That
alone does not establish an unrelated-worker readiness dependency: current
inventory observation already publishes unready status for verified stopped or
probe-failing original processes. Process identity failure also covers failed
Docker inspection; no relaxation or speculative metadata-read patch has been
applied. The new classified discovery failure and actual process observations
are required to distinguish these cases.

R93 complete-plan observation: bootstrap completed through ingress/public TLS
and wrote the original-generation bindings with 9 custody owners. The binding
OpenBao Root matches the managed-only transport snapshot. Complete-plan
admission passed all 297 resources; final workload execution advanced through
Account Manager and its email/outbox workers, each ready 1/1. The selected
Account Pod still matches its original custody scope/client path and memory
cache placement. Official workload output records OpenBao `action=retain`.
`r93-openbao-before-complete-plan.json` and
`r93-openbao-during-complete-plan.json` confirm the same StatefulSet UID and all
three running sandbox/application IDs with unchanged start times. Controller
successor rollout completed. These verify the previous transport-cutover fix;
final independent post-closure health remains outstanding.

R93 result: official resumed create completed the original plan, ownership and
unchanged-settings/OpenBao checks; in-process health passed 18/18. Parent closed
at 2026-12-01T15:08:46.813471Z. Independent official health failed 17/18 in
346.239s: CertIssuer OpenBao CRL discovery `consumer-pod`, and Account Manager
Controller CRL discovery `pod-inventory`. Supervisor exited 1 after 9084s; full
Go lifecycle 7803.225s. Exact selected discovery evidence is retained in
`r93-evidence/rtk-isolated-create-evidence-3112457245/` and local equivalent.
Actual Pod/ReplicaSet UID chains remain present; Account scope/path matches.
Read-only process observations show no Account/worker process changes during
health, while native metadata verification reported failures before teardown.

The bridge currently gives GET verification a detached five-minute context even
when kubectl's 45-second process/read budget expires and its socket disconnects.
A regression is being run to reproduce a disconnected inventory request retaining
its generation wait. Cancellation propagation is a concrete fixture defect to
verify/fix; it is not yet claimed as the complete cause of the R93 failures.
No live environment deployment or settings/identity/data change was made.

Inventory disconnect regression reproduced the defect: with an original native
generation waiting, closing the read socket left the server waiting (1.01s test
failure, `inventory-disconnect-red-20261201.log`). Read-only inventory handlers
now cancel their existing context when the peer disconnects. Mutation handlers
retain their existing original-owner execution contract. Normal connected read,
disconnect, generation preparation, bridge/probe independence and selected
privacy/diagnostic checks passed (Go 2.978s,
`inventory-disconnect-green-20261201.log`). Both new cases are required by the
official complete entry; its shell syntax passed.

R94 starts the same official full script with these 101 native prerequisites.
Go cache remains external; this run uses private local Go scratch for the build
(20GiB local free) to avoid external temporary-build I/O. Real environment
settings, identities and data remain untouched, and Dev rollout stays manual.
Logs/status: `complete-script-lifecycle-r94.log`, `r94-status.json`;
read-only scope tracker: `r94-account-discovery-observations.jsonl`.
Full R94 success is not yet established.

R94 prerequisites passed: storage 2/2 and native runtime/admission 101/101,
including both disconnect and connected-read regressions through the official
entry. Complete official script lifecycle is now running; no full success claim
is made until its post-closure standalone health and Go test exit pass.

R94 initial full preflight GO:
`3b8964542d6b9f56bdad260046438f770d590f501f02df22cc586142b532c121`.
Log `rtk-isolated-fresh-preflight-3174268109.log`; initial create log
`rtk-isolated-fresh-create-2255733600.log` is executing OpenBao foundation.
Synthetic root: `/private/tmp/TestIsolatedFreshShellPreflightReportsRealNoGo2721014674`.
The same-generation interruption/recovery and final health are still pending.

R94 initial create reached its declared test-only stop before custody after
foundation services completed. Recovery full preflight also returned GO for
the identical `3b8964542d6b9f56bdad260046438f770d590f501f02df22cc586142b532c121`.
Recovery preflight log: `rtk-isolated-lifecycle-3867424135.log`; active resumed
create: `rtk-isolated-lifecycle-4249261227.log`. Main synthetic generation and
original state are retained; final create/closure/standalone health are pending.

R94 real continuation exercised the new cancellation path: at
2026-12-02T00:40:14.461474+08:00 the native inventory verification for
Deployment/video-cloud-dev-video-cloud/video-cloud-api returned `context
canceled` after reader disconnect. Subsequent original stages continued without
a new NO-GO; application initial CRLs advanced to 31/38. This confirms the fix
is exercised outside the unit reproducer, not a claim of final health success.
Managed OpenBao cutover/unseal completed; original running-process snapshot is
`r94-openbao-after-managed-transport.json`. Account custody scope/client path and
memory CRL placement observations continue to match.

R94 stopped at final workload 278/297, before closure or standard health.
Supervisor exited 1 after 7921s. `Deployment/.../certissuer` rollout reported
"resource readiness could not be verified" even while fresh progress observed
ready=1/1, updated=1/1. Current native CertIssuer logs contain only expected TLS
probe EOFs; its captured launch error is empty. Evidence is
`r94-evidence/rtk-isolated-create-evidence-4071390128/` and local equivalent.
Cancellation propagation is exercised but has not established full success.

Read-side architecture audit found another concrete desired/current coupling:
`isolatedDeploymentRuntime.endpoint` requires `unchanged(g)` (entire desired
controller and input contents) even for an already-running original Pod before
its pending rollout. Thus updating the next desired image can hide a retained
original service endpoint from other actors while the actual owner/process is
still unchanged. A focused regression now expects the original endpoint to
remain reachable during a pending target-image update. Existing owner, process,
namespace and published Pod/ReplicaSet checks must remain; launching a successor
still requires its exact admitted write. This is a fixture semantics correction,
not permission to qualify a successor using the old Pod's readiness.

The workload RPC also discarded concrete observation errors. Before another
full run, retain bounded private boundary failure causes and safe public action /
resource / stage summaries, so transport, original-owner, readiness, timeout and
snapshot failures can be distinguished after fixture teardown.

R94 concrete final diagnostic was recovered from the retained Go output:
`native Deployment readiness recheck: native original Pod processes are not
ready`. The second readiness observation, after an initially successful probe,
was classified terminal because only declared-probe failures were retryable.
Known stopped-original readiness now has its own sentinel and is retried within
the original request deadline. Identity/source/inspection errors are preserved
rather than collapsed into generic not-ready; every retry rechecks actual
original owner, image, start and network. Explicit mismatches remain terminal at
recording. Regression cases cover this post-probe readiness loss.

Pending-desired endpoint regression failed against the old rule (1.28s,
`retained-endpoint-red-20261202.log`). Active read endpoints now verify the
original parent/input identities and, once published, exact original Pod/RS
records, plus actual running original process/sandbox. They no longer require a
pending desired image/template to match the retained process. New launch
admission is unchanged. Foreign controller, replaced Pod and foreign/stopped
process cases remain covered.

Native inventory/workload RPC failures now retain bounded exact private causes
and command stderr in per-request 0600 `native-boundary-*.log` files. Public
summaries include action, resource and fixed classification only. Transport,
claim and native observation stages are distinguished. This addresses the
previous loss of concrete rollout errors; private data is not a deployment
proof or release artifact.

The official lifecycle test entry now compiles its shared test program once and
uses Go's `test2json` for both native and full runs, retaining their selectors,
separate environments, original 15m/360m test deadlines and required-event
checks. Tiny real pass/fail/skip runner smoke passed and preserved exit statuses
(`test2json-runner-smoke-20261202.json`); shell syntax passed. Binary scratch is
outside the periodically copied evidence directory and removed on exit.
Focused/current full verification remains to be completed before success.

R95 started through the revised official complete entry after all source changes
were fixed. It builds the shared test program once, then requires 103 native
prerequisites (including published-original endpoint and private boundary cause
retention) before the full script flow. Logs/status are
`complete-script-lifecycle-r95.log`, `r95-status.json`; evidence root is
`/private/tmp/rtk-deployment-lifecycle.6FfMi8/`. Discovery and process trackers use
`r95-account-discovery-observations.jsonl` and
`r95-account-process-observations.jsonl`. No live deployment was attempted.
Full success remains outstanding.

R95 focused verification found a test-fixture setup error before the full
lifecycle started: `t.TempDir()` creates its numbered child with mode 0777
subject to umask (0755 under the current 0022), while private boundary evidence
correctly requires 0700. The same compiled boundary test failed under 0022 and
passed under 0077 (0.079s), proving the directory mode cause. The new boundary
test now explicitly chmods its own synthetic root to 0700, matching the existing
controller installer; writer protections remain unchanged. This test-only source
edit occurred during R95 prerequisites after compilation; R95 cannot establish
verification of the corrected source and its required boundary case will fail
with the old compiled fixture. No main lifecycle or live environment was active.

R95 official native suite completed **103/103 PASS**, exit 0 (557.513s). Unlike
the isolated 8-case subset under default umask, the official shell entry explicitly sets `umask 077`, so the old compiled
boundary case passed with its inherited private child directory. The focused
watcher inherited `0022`; this was a caller-umask dependency, not a Go suite-order
mutation or a missing production log. The explicit test-root chmod remains necessary for standalone execution.
The earlier prediction that R95 would fail the native gate was incorrect.
The queued R96 supervisor was stopped before it started any child, preventing
a redundant full rerun. R95 now continues its official full flow with unchanged
production code; the sole post-build source edit was the boundary test setup.
The corrected test source still requires a direct compiled verification after
this run. No Go source will change during the complete flow.

R95 initial full script preflight GO; main create is running. Log
`rtk-isolated-fresh-preflight-541503207.log`; create
`rtk-isolated-fresh-create-325815537.log`. Synthetic root
`/private/tmp/TestIsolatedFreshShellPreflightReportsRealNoGo2063865392`,
original plan `25b76c8792981aaf30a8205b72b1a1691a08ca8a1a353f13ce1d3610bbae36f7`. Final health remains pending.

R95 reached the declared test-only stop before custody after foundation
services completed. Recovery full preflight GO (`rtk-isolated-lifecycle-4137817192.log`);
resumed original create is `rtk-isolated-lifecycle-3161907379.log`. Original
plan remains `25b76c8792981aaf30a8205b72b1a1691a08ca8a1a353f13ce1d3610bbae36f7`.
Closure and standalone health remain pending.

R95 continued through managed OpenBao/unseal, application identity enrollment,
initial CRLs, managed application owners, complete issuer, temporary custody
retirement, ingress and public TLS. Original managed-root snapshots:
`r95-openbao-after-managed-hosts.json` and
`r95-openbao-before-complete-plan.json` (three OpenBao processes running).
Account scope/role/mount/ServiceAccount and memory CRL cache paths still match.
The main complete plan, original closure and standalone health remain pending.

R95 completed all 297 main resource rollouts and verification, including the
previous R94 CertIssuer failure position, but final acceptance returned NO-GO
`deployment.post-deploy.workloads` for Account Manager. Supervisor exit 1 after
8671s; original closure and standalone health were not reached. Retained evidence
`r95-evidence/rtk-isolated-create-evidence-1979678299/` (also original local path).
Current Account Pod `fb6e673f-b3d0-4abd-84ff-049e008ecd67` has app running and
pkimanagement terminated with exit 1. Native sidecar log
`native-55690d5a995fe96373481b328690f4fe8037048a1f18275ffdf930fe08de8a60.log`
ends `identity owner lease lost`, preceded by Controller 403 / OpenBao KV
unavailable. Its original native launch error is empty. This is a concrete
post-rollout loss, not an immutable image mismatch or a complete PASS.

Next investigation before another full run: the file-backed Kubernetes API
uses an unconditional global LOCK_EX even for GET/TokenReview and waits for
it without request-context cancellation. This can serialize renewal reads with
all other clients and retain work after disconnected callers; the environment
identity Lease remains 30s. Short regressions first exercise concurrent readers
and canceled queued GET/PUT (including no late Lease mutation). Exact R95 Lease
HTTP error/timing was not logged, so queue starvation remains a hypothesis until
further bounded/native load evidence; do not assert a unique proven cause yet.

API lock regressions reproduced the old behavior in 1.431s: a renewal GET
blocked behind another reader; canceled GET/PUT remained queued; the canceled
PUT subsequently changed the original Lease. The fixed API uses shared locks
for GET/TokenReview, retains exclusive mutation/CAS fencing and stops queued
requests on context cancellation before serving. All original API tests plus
the first regressions passed (1.571s). Added peer TokenReview and bounded
concurrent-read/renewal-write safety cases; their complete result is pending.
Lease HTTP failures and slow calls now emit fixed, private-safe classifications
without tokens, state keys or request bodies. The official complete test entry
requires these API boundary tests before starting its native/full lifecycle.

The corrected root test source (explicit private directory setup) also passed
all 8 focused tests under the caller's default umask, exit 0, in
`r95-corrected-source-focused.jsonl`; no repeated full deployment was used to
verify this test-only setup fix.

All 13 standalone Kubernetes API boundary tests passed, 2.528s, exit 0:
`kubernetes-read-lease-complete-20261202.jsonl`. This includes original full
resource CAS, shared peer GET/TokenReview, canceled queued GET/PUT without late
mutation, and three renewal writes under eight concurrent readers. The native
30s Lease policy, credentials and permanent identities were not changed. R96
will now run the required API stage and the complete official isolated lifecycle.
Go sources remain fixed throughout that run; actual R95 Lease HTTP timing was
unobserved, so original queue starvation attribution is not claimed as uniquely
proven solely by these tests.

R96 official storage 2/2 and API 13/13 passed. Its root Go test-program build
spent over nine minutes in external Go-cache metadata I/O (no native/full
lifecycle had started). Only verified Go build PID 58031 was interrupted;
supervisor exit 130 after 961s is an intentional local-build interruption, not
an environment NO-GO. Note: `r96-build-interruption-note.json`.

R97 restarts the identical official entry/code with process-local temporary
GOCACHE `/private/tmp/rtk-lifecycle-go-cache-2w7099k0`; persistent external cache
and all real environment stores remain untouched. Initial local cold build
reached the API stage in about 40s, cache 650MiB with about 16GiB local free.
Keep the temporary cache only through verification, then remove it. Main status:
`r97-status.json`; output `complete-script-lifecycle-r97.log`; required evidence
`/private/tmp/rtk-deployment-lifecycle.Spw6SO/`. Safe Lease history:
`r97-identity-lease-observations.jsonl` (renew time, duration, UID, transitions,
holder hash; no JWT or holder capability). Full lifecycle remains outstanding.

R97 official prerequisites passed: storage 2/2, API 13/13 and native 103/103.
Initial full preflight GO; same-GO create is `rtk-isolated-fresh-create-3360429358.log`,
plan `4ab1a0ecfa4a629503a56bbc7f280998651b4ba33ea952e5c7f6400146ea3894`.
Synthetic root `/private/tmp/TestIsolatedFreshShellPreflightReportsRealNoGo4011713711`. Local temporary-cache build
removed the prior multi-minute metadata/link delays; full lifecycle still pending.

R97 reached its controlled stop after foundation services. Recovery complete
preflight also GO (`rtk-isolated-lifecycle-2413673856.log`); same-generation
resume log `rtk-isolated-lifecycle-243170530.log`, original plan
`4ab1a0ecfa4a629503a56bbc7f280998651b4ba33ea952e5c7f6400146ea3894`.
Subsequent deployment/closure/standalone health remain outstanding.

R97 continued through enrollment, initial CRLs, managed identity owners,
OpenBao managed hosts/unseal, complete issuer, temporary bootstrap holder
retirement, ingress and public TLS. Original managed-root snapshots are
`r97-openbao-after-managed-hosts.json` and
`r97-openbao-before-complete-plan.json` (three running OpenBao processes).
At one captured managed-application point, 13 current Pod identity Leases had
maximum renewal age 9.86s under the unchanged 30s policy; this is an observation,
not a new gate or a claim of final health. Main complete plan/closure/standalone
health are still pending. Temporary build cache is about 849MiB, with about
14GiB local free; remove the unique temporary cache after final verification.


R97 final result: FAIL, not completed. All 297 main resource rollouts and
verification finished, then workload acceptance failed for
`Deployment/video-cloud-dev-video-cloud/mqtt-pki` (container not running/ready).
The resume log is `rtk-isolated-lifecycle-243170530.log`; retained private native
evidence is `/private/tmp/rtk-isolated-create-evidence-3754234217/`.
The test exited 1 after 7117s (supervisor 7601s). No original closure or independent
health PASS was produced. Both initial and recovery preflight had GO for the
same plan. Account Manager identity Leases renewed normally through acceptance;
this is distinct from R95's observed identity-owner lease loss. MQTT broker-side
startup reported a Controller Service CRL ACK POST timeout. Controller logs show
Service TLS denials/timeouts after Service intermediate CRL publication #5.
Docker exit/OOM state was not retained, so no OOM or unique crash attribution is
claimed. Real environment settings, identities and data remain untouched.

A short reproducer now confirms a concrete service trust-refresh ordering bug:
`RegistryServerConsumer.Prepare` asks the self-hosted HTTPS endpoint for Root
policy before importing its locally readable signed registry CRLs. A policy
request blocked behind stale listener trust can consume the shared deadline,
preventing both local fallback and CRL import. The new real-TLS test
`TestServiceConsumerRefreshesCRLBeforeSelfHostedPolicy` failed in 0.31s with
`installed=false: context deadline exceeded`. Moving only Service registry CRL
preparation ahead of the policy request passes that test and four existing
related regressions (package 0.540s). Signature, issuer pin, monotonic floor,
current-registry matching and authenticated ACK requirements remain unchanged.
This proves the ordering defect, not unique causality for every R97 timeout.

The service change is in `repos/rtk_video_cloud/internal/pkitrust/registry_server.go`
and the new `registry_refresh_order_test.go`. A complete pkitrust package run
with a new loopback-only isolated PostgreSQL passed: 82 top-level tests passed,
no failures, one explicit isolated-OpenBao device-discovery prerequisite
skip, 17.576s. Related PKI/broker package verification is in progress. These local
source results do not mean the pinned published CI image includes the fix. The
full official native lifecycle must consume a genuine release containing it;
never relabel an old CI digest or fabricate a release manifest. No PR, push,
real environment version change or live deployment has been performed here.


Related complete package verification exited 0: PKI 128 PASS (183.162s),
pkitrust 82 PASS (20.341s), pkibrokerapp 8 PASS. Four prerequisite skips were
explicit: App provider, native provider recovery, automatic device hierarchy,
and automatic device discovery. A separate loopback-only real OpenBao run
then passed all 5 selected automatic/device cases with no skips (including the
hierarchy and discovery cases); the App/native provider-recovery integration
flags remained unselected. No skipped item is represented as full lifecycle
acceptance. Local test logs and the service patch are preserved privately in
`/private/tmp/rtk-lifecycle-crl-repair-evidence/`.

The refresh regression now starts from an installed original CRL #1 and Root
policy and advances to signed CRL #2 under a bounded 2s operation context. It
passes in 0.06s with the ordering fix; the normal Root policy request succeeds,
not merely a fallback or an ACK assertion. The initial RED reproduced an
uninstalled successor at the shared deadline in 0.31s. No CRL/key is regenerated
for any real environment. A scoped user decision is pending for a Video Cloud
PR and genuine CI/Release before the next complete official native lifecycle;
no release or environment-version mutation has been performed.


Failure evidence retention now also records an allowlist of Docker state for
an exact original container ID/owner/deployment/template: running/status,
exit code, OOMKilled, start/end timestamps and restart count. It never copies
Config.Env, command arguments, arbitrary State.Error, or unrelated JSON keys.
The new whole-retainer regression failed before this addition because original
exit/OOM evidence was absent, then passed after it; foreign owner data is not
retained. All 5 selected evidence-retention regressions passed, exit 0 (2.215s).
The official lifecycle entry requires this new regression before the full run
(native prerequisites now 104); that expanded entire native/full run has not yet
executed. RED/GREEN evidence: `rtk-native-exit-state-red.log` and
`rtk-native-exit-state-green.log` in the private repair evidence directory.

Both loopback-only temporary test services (PostgreSQL and OpenBao), their
original container volumes and their private generated test credentials have
been removed after verification. Existing Docker workloads, real environment
stores and all pre-existing source changes remain preserved. The temporary
process-local Go cache is retained while release/full verification is pending;
it is not a permanent environment setting or global Go cache configuration.


User authorized the service PR, genuine CI/Release and then complete isolated
script lifecycle, preserving real environment settings/identities/data and
manual-only Dev rollout. Video Cloud branch `codex/service-crl-refresh-order`
starts from freshly fetched main `e7ca096b3680e8eb8d75cffa00dfd3a0aaec8666`;
commit `ab49f981296c83142e1c6a7ebaa6b2268b23bc73` contains the trust order fix,
one regression and its documentation. PR: https://github.com/hkt999rtk/rtk_video_cloud/pull/785.
All recursive repository remotes were checked (EMQX uses main); unrelated missing
submodules were initialized at their original pinned revisions, without pointer
upgrades. Current-main focused trust regression run passed, 0.712s. CI runs:
46790859967 (CI), 46790860127 (Image CI), 46790859968 (PKI CRL recovery).
New isolated fixture root `/private/tmp/rtk-lifecycle-service-refresh-785` retains
separate OCI metadata/source from the previous R97 fixture; no manifest or
published digest is fabricated and no live environment is selected for rollout.


PR #785 passed all four GitHub checks on head ab49f981296c83142e1c6a7ebaa6b2268b23bc73:
Test and build (including full tests/race/coverage/build), deployable Image CI,
PostgreSQL PKI CRL recovery and registration CRL export with OpenBao. GitHub
reported CLEAN/MERGEABLE with no pending reviews before expected-head squash
merge. Verified merged main commit d451ac03f78189abd53d27919e9c875879755df3.
Formal main Release run 46793021721 has started; main CI 46793021978 and CRL
recovery 46793021581 are separate post-merge results. Current service checkout
and new isolated source fixture select the exact merged commit; all real
environment intent/digests remain unchanged. R98 will start only after actual
Release image-manifest, immutable images and source evidence are ready.


Formal Release 46793021721 succeeded. Genuine artifact image-manifest ID
15564193418 pins source d451ac03f78189abd53d27919e9c875879755df3 and images:
API sha256:df09bc193bdf3352b210e8209948451734d6a0a0170a6190807e0af328501426;
MQTT sha256:36116e37c41a128c77369591854e7ef0b4cedfe076dc153cd0877ff2441bc28b;
OpenBao PKI sha256:d7e318cbea5b293badc2f552141ab377b947c0390ead2431d14b5ab5d6fa4128.
OCI response digests (including selected linux/amd64 children) were verified
against registry bytes in the new temporary fixture. Image pulls/config-ID
verification and mechanical test-only native pins update precede R98. No real
environment digest is changed. ci-0 Release I/O observations are retained in
`/private/tmp/rtk-lifecycle-crl-repair-evidence/ci-0-release-io.log`; sampling found
high I/O wait during BuildKit image/cache work, separate from passing Go tests.


R98 complete official entry started with genuine release fixture
`/private/tmp/rtk-lifecycle-service-refresh-785`. Native OCI/pull/config/source
verification succeeded; `verified-native-pins.json` records exact proof. Three
test-only native fixture files now use the new API/MQTT references/config IDs
and OpenBao PKI reference, with no production setting changes. Main supervisor
`/private/tmp/rtk-run-r98.py` (PTY 25013) runs
`scripts/test-deployment-lifecycle.sh --fixtures /private/tmp/rtk-lifecycle-service-refresh-785`.
Status `r98-status.json`; log `complete-script-lifecycle-r98.log`; private backups
`r98-evidence/` under `/Volumes/RTKGoBuild/tmp/lifecycle-20261129/`. Backups copy
only changed evidence files. Go sources stay fixed during the complete run.
All create/interruption/resume/finalization/independent health results remain
pending until this invocation exits successfully and exact evidence is checked.


R98 storage 2/2, API 13/13 and native 104/104 passed. The full test then failed
before preflight/resource creation, after 4.01s, because the native OCI bridge
inspects exact linux/amd64 child digest references. Docker had the new published
index references, but none of the three new child references was registered in
its local image store. This was a fixture-preparation omission, not changed
image contents: OCI hash/config verification by index had already passed.
R98 complete supervisor exit 1 after 480s; original logs/prerequisites preserved
under r98-evidence. No preflight GO, create or health result is claimed.

Preparation now explicitly pulls and verifies both index and linux/amd64 child
references for all three selected Release images, proving the same original
config IDs through both references; the updated private verified-native-pins
records child_reference. Images/version/manifest remain the exact same Release.
The existing native OCI bridge guard is rerun first, including foreign/tampered
metadata rejection, before R99 uses the unchanged complete official entry.


OCI bridge guard passed, including selected child binding and foreign/tampered
rejection (1.36s, exit 0). R99 complete official entry is now active, PTY 48630,
shell PID 42052; safe Lease observer PTY 85015. Exact evidence root
`/private/tmp/rtk-deployment-lifecycle.iH6eeo/`; supervisor/status/output and
private backups use the r99 prefix under the same external evidence directory.
Helper `/private/tmp/report-r99.py` reports only safe stage/status metadata.
No production Go source or test-policy change was needed for the R98 cache
alias omission; both index and child now bind the same verified CI config.


R99 prerequisites all passed: storage 2/2, Kubernetes API 13/13, native 104/104.
The full test began at 10:56:13 UTC+8; the initial actual shell preflight reached
GO at 10:57:06 (about 49s after CLI setup). Full preflight log:
`/private/tmp/rtk-isolated-fresh-preflight-638005687.log`. Same-GO formal create
started 10:57:07; log `/private/tmp/rtk-isolated-fresh-create-3863196187.log`;
plan 7c45ec9314e81f28a3e65992003759d070e28ffc947dae1be39aeffae5448424.
`completed=false` is the preflight qualification, not deployment completion.
Create/foundation then controlled interruption, recovery preflight/resume,
original finalization and independent health remain pending in this run.


R99 controlled foundation stop completed; recovery preflight GO for the same
plan 7c45ec9314e81f28a3e65992003759d070e28ffc947dae1be39aeffae5448424.
Recovery preflight log `rtk-isolated-lifecycle-1855542172.log` returned at
11:02:09 UTC+8; initial create was stopped/retained at 11:00:22. Same-generation
resume log `/private/tmp/rtk-isolated-lifecycle-3547642379.log`. Current synthetic
root `/private/tmp/TestIsolatedFreshShellPreflightReportsRealNoGo879131276`.
Resume has completed Service enrollment/current CRLs/managed core, application
and transport enrollment, MQTT Root/intermediate trust and OpenBao Root trust;
OpenBao intermediate trust is active. Original source/Go code remain fixed.
Safe Lease observations continue; one 8-Lease sample showed maximum renewal age
14.32s under the unchanged 30s policy. No complete deployment/closure/independent
health claim is made until the final results are checked.


R99 continued through OpenBao intermediate and App Root/intermediate trust;
MQTT PKI rollout succeeded in the App trust stage. Transport enrollment issuer,
server enrollment and managed hosts completed; API server enrollment is active.
Safe OpenBao/Controller continuity snapshot:
`r99-openbao-after-managed-hosts.json`. Same original parent is still active;
final application rollout, bootstrap retirement, closure and independent health
remain pending. No changes to Go sources, real environment settings or live
cloud resources were made during this invocation.


R99 managed application-owner rollout passed, including MQTT PKI and API App
PKI. The subsequent native routing, Service/OpenBao public CRL installation,
complete issuer, temporary bootstrap custody retirement, ingress and public TLS
phases completed. Main complete 297-resource plan is active; admission and
foundation phases passed, configuration application is progressing. Resume log
remains `rtk-isolated-lifecycle-3547642379.log`. Current root continuity snapshots
`r99-openbao-before-complete-plan.json` and `r99-openbao-before-main-rollout.json`
show three running OpenBao processes. This is past bootstrap retirement, but
main acceptance/closure/independent health remain pending; do not infer PASS.


R99 final result FAIL. Main 297 resource rollout and verification completed, but
post-deploy workload acceptance failed. Printed resource was Account Manager
email worker with Docker plugin inventory unavailable. New exact Docker-state
evidence instead also proves the current MQTT pkibroker exited 1 (not OOM):
CID c10ee28840f2e8678f3ca32b3cfb1f6da3af3cd001e70b36d6c5eb343b34eac6,
start 04:43:07Z, end 04:43:49Z; last error is exactly the canonical Controller
GET HTTP 403 error (not POST). No unique forbidden route is retained yet.
Private evidence `/private/tmp/rtk-isolated-create-evidence-327318026/`, copied
under r99-evidence. Complete test failed after 7066.40s; supervisor exit 1 after
7492s. No original closure or independent health PASS was produced.

The new short permanent-renderer contract passed: all five final Controller
consumer policies match the selected settings and admitted managed Service
extension. Public broker Controller/renewal-policy origins point to Controller
18446; renewal enrollment endpoint points to CertIssuer 18445. This rules out
those static render hypotheses in the exact fixture, not runtime authorization.
The initial source fix in merged PR785 remains a proven ordering repair; R99
shows it is insufficient to explain/remove this additional GET authorization
failure. Do not describe the whole flow as fixed or rerun blindly.

Test-only opt-in failure runtime retention is being verified so a future failed
isolated attempt can be queried before cleanup; it neither accepts a failure
nor alters a real environment. Native public registry diagnostics now include
all service:<id> issuances, not only Account Manager/Controller, so broker
revocation/issuance state can be examined without retaining private keys.
A separate short deadline regression checks whether expired qualification is
misreported as Docker plugin installation failure and hides earlier readiness.


R99 diagnostic changes verified: 11 focused tests passed (6.220s), including
canonical parent cancellation through Docker/OCI evidence and preservation of
the last real readiness failure. The RED tests reproduced false Docker-plugin
failure and lost readiness in 0.01/0.03s. No required readiness/identity/image
predicate or environment timeout value was relaxed. The permanent selected
Controller/broker policy, origin and PKI environment-scope contract passed
(4.427s). Failure hold RED/GREEN verified exact explicit release before cleanup;
normal runs do not hold. The test-only all-service registry summary additionally
records the public issuer service-client roster.

R100 is active with the same genuine Release/fixtures and unchanged real
settings, identities/data: supervisor PTY 90496, safe Lease observer PTY 88992;
`RTK_TEST_LIFECYCLE_FAILURE_HOLD=1` affects only a failed full isolated test.
At failure the runtime is retained before cleanup for up to 30 minutes; create
a regular 0600 `diagnostic-release` file in the logged retained-evidence directory
to release it. This never converts failure into acceptance. All 107 native
prerequisites run first. Source remains fixed during the run. New safe observer
`/private/tmp/observe-r100-public-policy.py` records only explicit public policy/
origin/root-ID allowlist fields from original controller and MQTT objects and
running Docker environments; no credentials or arbitrary env values are saved.
Status, main output, backups and observers use r100 prefixes under the existing
external evidence directory. Whole flow remains NOT complete.

R100 prerequisites PASS: storage 2, Kubernetes API 13, native 107. Full official
script completed both create/recovery preflight qualifications and the controlled
foundation stop; same-generation resume is active. No source edits are made
while this invocation runs. The external duplicate-env overlay also passed;
duplicate environment names are not a demonstrated explanation of R99.

Read-only runtime diagnosis is prepared outside the frozen source/fixture:
`/private/tmp/rtk-service-policy-diagnostic-source` is a separate clone at the
exact merged d451ac0 source. Its temporary diagnostic binary reads only the
original scoped custody credential (no writer Lease, enrollment, KV write, key
export or ACK), verifies Controller TLS/registry identity, and performs bounded
GETs for public CRL/root-policy routes. The wrapper binds the exact R100 original
MQTT UID, Release config digest, mounts and network; response output is limited
to explicit public metadata and canonical denial categories. This diagnostic
binary is not a Release image or acceptance evidence. Watcher detects the exact
GET403 immediately, before the unchanged overall acceptance deadline.

`r100-public-registry-*.json` additionally records every synthetic service
issuance/revocation, public issuer rosters/CRLs and session status from the exact
original native PostgreSQL container. This external collection is needed because
the frozen Go diagnostic SQL still selects only Controller/Account Manager in
its service_issuances subsection; the earlier statement that it already selected
all subjects was inaccurate. No inference about broker revocation is justified
from that limited old subsection. Private directories/files retain 0700/0600.

R99 retained retired-Pod records contain complete original Pod specs, unlike the
separately sanitized native-owner descriptor. Allowlisted public policy extraction
shows intermediate Controller generations with Service consumer rosters of 6,
9 and 7; those are different deployment phases, so none alone proves the final
Controller policy or a forbidden route. R100's live declared/actual policy
observer and native read-only route probe will resolve that distinction.

R100 native application owners passed and the bootstrap session is now sealed.
Original broker fingerprint `31721dd09f4f2b956779b6c258a4a5aa39a0f180f23ded4bcc92bb7d96efe84a`
was registry-admitted before and after seal. The pre-retirement and post-seal
read-only probes each returned HTTP 200 for all 8 Device/App/Service CRL and
root-policy GETs; all configured manifest issuer IDs/domains/fingerprints matched
the native registry. Evidence: `r100-policy-probe-*.json` under the external
evidence directory, plus `/private/tmp/rtk-r100-pre-retirement-probe-output.json`
and `/private/tmp/rtk-r100-post-seal-probe-output.json`. Active Controller Service
roster at seal includes all 9 admitted managed consumers. Registry observations
show 35–37 PostgreSQL connections with configured maximum 800; connection
exhaustion is not supported at these boundaries. These observations do not
explain R99's later GET403 or establish R100 closure/independent health PASS.

The auxiliary diagnostic container cannot see native token/CA files injected
into the original container filesystem; that diagnostic limitation produced
`original custody transport unavailable`, not a deployment failure. Running
the same read-only helper inside the exact live original broker resolves it.
Only a temporary diagnostic executable is copied into original `/tmp` and
removed afterwards; no original config, identity, credential, registry, Lease,
ACK or application binary is changed. The helper reads original PID 1's PKI/
OpenBao environment in memory, never printing/exporting secret values or keys.
The live-broker watcher `/private/tmp/watch-r100-live-broker.py` (PTY 81472)
will probe a new final broker immediately before a fatal startup can erase its
projected token files. Existing exited-broker watcher is PTY 59165. Go/source
inputs of R100 remain unchanged.

R100 completed with FAIL: overall health required=18, pass=17, fail=1. The sole
failed gate is `pki.custody`: native custody helper Pod list failed. MQTT's final
normal `pkibroker watch` remained running and the new broker preserved the
original fingerprint above; its 8 GETs returned 200 and 9 manifest/root bindings
matched. The prior GET403 was not reproduced and is not claimed explained.
All 297-resource rollout/acceptance/ownership phases passed, but failed health
prevented original closure and the subsequent independent health invocation.
Full test elapsed 7938.74s (including diagnostic retention); supervisor exited 1
after 8410s. Evidence `/private/tmp/rtk-isolated-create-evidence-1156505678`,
backed up under r100-evidence; diagnostic hold was explicitly released after
archiving. Real settings, identities/data and Dev manual rollout are unchanged.

Root cause of this health failure is the isolated Kubernetes read adapter:
`get pods --selector batch.kubernetes.io/controller-uid=<original Job UID>`
performed native observation for every Pod owner in its namespace before
calling the original filtered API. The exact failed namespace-wide observation
took 4992ms and exhausted the caller's 5s read deadline. The generated-wrapper
RED reproduction returned exit 75 and captured name=""; the maintained Go RED
test independently reproduced matched/empty/foreign scope failures (2.512s).

The repair obtains the unchanged original API's filtered list first, then
checks each returned native actor by exact kind/namespace/name before returning
any response. Empty lists stay empty; foreign actors and wrong namespaces stay
rejected. It changes no readiness predicate, image, identity, timeout or real
environment setting. Three focused maintained regressions PASS (4.035s), and
the direct wrapper cases matched/empty/foreign/wrong-namespace also PASS. The
complete entry point now requires this regression (108 native prerequisites).
The same formal d451ac0 Release remains selected; no additional service image
release is justified by this test-adapter-only repair. Workspace delivery and a
fresh complete isolated R101 run remain pending; do not report full PASS yet.
