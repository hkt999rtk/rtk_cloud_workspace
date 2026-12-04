#!/usr/bin/env bash
set -euo pipefail
umask 077

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ $# != 2 || "$1" != --fixtures ]]; then
  echo "Usage: $0 --fixtures /absolute/path/to/native-fixtures" >&2
  echo "Requires image-manifest.json, a clean Video Cloud source/ checkout, and digest-named public registry responses in oci/." >&2
  exit 2
fi
FIXTURES="$2"
[[ "$FIXTURES" = /* && -f "$FIXTURES/image-manifest.json" && -d "$FIXTURES/source/.git" && -d "$FIXTURES/oci" ]] || { echo "FAIL: incomplete native fixtures" >&2; exit 2; }
[[ "$(uname -s)" = Darwin && -x /usr/bin/sandbox-exec ]] || { echo "FAIL: the native script fixture requires macOS network isolation" >&2; exit 2; }
LIFECYCLE_TMP="$(cd "${TMPDIR:-/tmp}" && pwd -P)"
LIFECYCLE_FIXTURES="$(cd "$FIXTURES" && pwd -P)"
case "$LIFECYCLE_FIXTURES/" in
  "$LIFECYCLE_TMP/"*) ;;
  *) echo "FAIL: fixtures must be inside TMPDIR ($LIFECYCLE_TMP); select their temporary root before running." >&2; exit 2 ;;
esac
docker info >/dev/null
EVIDENCE="$(mktemp -d "${TMPDIR:-/tmp}/rtk-deployment-lifecycle.XXXXXX")"
echo "Running official preflight -> create -> controlled interruption -> preflight -> resume -> health."
echo "Evidence: $EVIDENCE/events.jsonl"
cd "$ROOT/scripts/go"
status=0
# Qualify original/recovery admission and native runtime envelopes before create.
# Checks use selected native fixtures and never initialize a real environment.
GOWORK=off GOPROXY=off go test ./rtk-cloud/internal/deploymentplan -run '^(TestStorageWaitPreservesReadinessFailure|TestDelayedVolumeBindingWaitsAfterConsumerAndBlocksIncompleteStorage)$' -count=1 -timeout=2m -json >"$EVIDENCE/storage-prereq.jsonl" 2>&1 || status=$?
if [[ $status -ne 0 ]]; then
  tail -n 20 "$EVIDENCE/storage-prereq.jsonl"
  echo "FAIL: storage lifecycle prerequisite; preserved evidence: $EVIDENCE" >&2
  exit "$status"
fi
python3 - "$EVIDENCE/storage-prereq.jsonl" <<'PY_STORAGE'
import json, sys
required = {"TestStorageWaitPreservesReadinessFailure", "TestDelayedVolumeBindingWaitsAfterConsumerAndBlocksIncompleteStorage"}
with open(sys.argv[1]) as stream:
    events = [json.loads(line) for line in stream]
passed = {e.get("Test") for e in events if e.get("Action") == "pass"}
if not required.issubset(passed) or any(e.get("Test") in required and e.get("Action") in ("fail", "skip") for e in events):
    raise SystemExit("FAIL: storage lifecycle prerequisites did not execute and pass")
PY_STORAGE
# Native owner Leases must remain live while read-only inventory runs.
echo "Checking isolated Kubernetes API ownership and request concurrency."
GOWORK=off GOPROXY=off go test ./rtk-cloud/testdata -run '^TestIsolatedKubernetes' -count=1 -timeout=2m -json >"$EVIDENCE/kubernetes-api-prereq.jsonl" 2>&1 || status=$?
if [[ $status -ne 0 ]]; then
  tail -n 20 "$EVIDENCE/kubernetes-api-prereq.jsonl"
  echo "FAIL: isolated Kubernetes API prerequisite; preserved evidence: $EVIDENCE" >&2
  exit "$status"
fi
python3 - "$EVIDENCE/kubernetes-api-prereq.jsonl" <<'PY_API'
import json, sys
required = {"TestIsolatedKubernetesLeasePreservesOriginalUIDAndFullResourceCAS", "TestIsolatedKubernetesLeaseReadAllowsPeerReaders", "TestIsolatedKubernetesCanceledLeaseRequestLeavesNoQueuedWork", "TestIsolatedKubernetesTokenReviewAllowsPeerReaders", "TestIsolatedKubernetesLeaseWritesProgressWithConcurrentReaders"}
with open(sys.argv[1]) as stream:
    events = [json.loads(line) for line in stream]
passed = {e.get("Test") for e in events if e.get("Action") == "pass"}
if not required.issubset(passed) or any(e.get("Test") in required and e.get("Action") in ("fail", "skip") for e in events):
    raise SystemExit("FAIL: original owner, read concurrency and canceled request boundaries did not execute and pass")
PY_API
# Compile the shared native test program once. Both invocations retain separate
# environments, exact selectors, test deadlines and independently checked JSON.
LIFECYCLE_BUILD_DIR="$(mktemp -d "$LIFECYCLE_TMP/rtk-lifecycle-build.XXXXXX")"
trap 'rm -f "$LIFECYCLE_BUILD_DIR/rtk-cloud.test"; rmdir "$LIFECYCLE_BUILD_DIR" 2>/dev/null || true' EXIT
GOWORK=off GOPROXY=off go test -c -o "$LIFECYCLE_BUILD_DIR/rtk-cloud.test" ./rtk-cloud >"$EVIDENCE/build.log" 2>&1 || status=$?
if [[ $status -ne 0 ]]; then
  tail -n 20 "$EVIDENCE/build.log"
  echo "FAIL: lifecycle test program build; preserved evidence: $EVIDENCE" >&2
  exit "$status"
fi
run_lifecycle_tests() {
  (
    cd "$ROOT/scripts/go/rtk-cloud"
    GOWORK=off GOPROXY=off go tool test2json -t -p rtk-cloud-workspace/scripts/go/rtk-cloud \
      "$LIFECYCLE_BUILD_DIR/rtk-cloud.test" -test.v=test2json "$@"
  )
}
RTK_TEST_REAL_MQTT_LAUNCHER=1 RTK_TEST_REAL_NATIVE_JOB_SECURITY=1 RTK_TEST_REAL_NATIVE_MQTT_BROKER=1 RTK_TEST_REAL_NATIVE_FINAL_CONFIG=1 \
RTK_TEST_REAL_NATIVE_CUSTODY_CLEANUP=1 RTK_TEST_REAL_NATIVE_BILLING=1 RTK_TEST_REAL_TOKEN_PROJECTION=1 \
RTK_TEST_FOUNDATION_OCI_INPUT_DIR="$FIXTURES/oci" \
RTK_TEST_REAL_CONFIGMAP_REFRESH=1 \
RTK_TEST_POSTGRES_IMAGE=docker.io/library/postgres@sha256:075f7ba66bc9b3ce7d6b8b635208ff61cd7cf1a67d71ec530eec5d7ae0cbe571 \
RTK_TEST_VIDEO_RELEASE_MANIFEST="$FIXTURES/image-manifest.json" \
GOWORK=off GOPROXY=off \
run_lifecycle_tests -test.run '^(TestIsolatedNativeBillingReleaseSelection|TestIsolatedNativeBillingFixtureOCI|TestIsolatedNativeBillingMigration|TestIsolatedNativeErlangRuntimePrecondition|TestIsolatedNativeApplicationCRLJobEnvelopes|TestIsolatedNativeMQTTBrokerCredentialStartup|TestIsolatedNativeFinalApplicationConfiguration|TestAuthenticatedCreateOperatorPlanRetainsOriginalAdmission|TestAuthenticatedCreateOperatorPlanRetainsProviderRecoveryAdmission|TestCreateRetainedCustodyHoldersWaitForExplicitRetirement|TestCompletedCustodyReaderAcceptsHistoricalAndRetainedCommands|TestIsolatedNativeExecRetainsMatchedOwnerFailure|TestIsolatedNativeExecAllowsConcurrentObservation|TestIsolatedNativeTCPProbeDistinguishesTransportFromSocket|TestIsolatedNativeStopAllowsOtherObservations|TestIsolatedReconcilePendingDependencyAllowsOtherObservation|TestIsolatedReadinessDoesNotWaitForDependencyReconcile|TestIsolatedDependencyReconcileOutlivesObservation|TestIsolatedDependencyReconcileStopsOnClose|TestIsolatedInventoryWaitsForGenerationPreparation|TestIsolatedDependencyRecoveryDeadlineStartsWithTarget|TestIsolatedDependencyInspectionAllowsOtherObservation|TestIsolatedPreparingGenerationCannotBeObservedOrReplaced|TestIsolatedVolumePreparationRejectsChangedOriginal|TestIsolatedCloseWaitsForOriginalVolumePreparation|TestIsolatedReadinessStallDiagnostic|TestIsolatedNativeCustodyHolderCleanup|TestIsolatedWaitClaimUsesOriginalFoundationPostgresBinding|TestIsolatedWaitClaimUsesAllOriginalFoundationBindings|TestHealthFreezesSelectedKubernetesIdentityWithoutControllerImage|TestRolloutHealthUsesQualifiedReleaseAndSelectedKubernetesIdentity|TestHealthControllerImageReadsOnlySelectedExistingWorkload|TestHealthUsesExplicitEnvironmentControllerImage|TestCustodyProjectionWaitDistinguishesInnerDeadlineAndParentCancellation|TestIsolatedCustodyConfigMapNativeAtomicRefresh|TestStandaloneHealthUsesInstalledControllerThroughFrozenKubectl|TestIsolatedProviderHasExistingPrivateArtifactsForReadOnlyHealth|TestIsolatedClaimInventoryIgnoresUnrelatedFiles|TestIsolatedClaimInventoryRejectsUnsafeRelevantFiles|TestIsolatedClaimInventoryPreservesMissingAllocatedOwners|TestIsolatedClaimInventoryDeletedUnallocatedConsumerStaysPending|TestIsolatedAccountHTTPFailureDiagnosticsPreserveNativeResponse|TestIsolatedAccountHTTPFailureDiagnosticsBoundOnlyThePrivateCopy|TestIsolatedAccountHTTPDiagnosticsSkipSuccessfulAndUnrelatedResponses|TestCreatePKITrustRejectionPreservesOriginalRequest|TestCreatePKITrustRejectionNeverReplaysUnknownMutation|TestCreatePKITrustRejectionChecksCancellationAndOriginalOwner|TestCreateFinalizerRevocationRequiresOriginalCoveringCRL|TestFinalizationConflictExecutionContractResumesOnlyConfirmedSealedProgress|TestIsolatedPublicTLSTailUsesQualifiedHostsAndSameDNS|TestIsolatedLifecycleCLICachePreservesCanonicalSnapshot|TestIsolatedFreshConfigurationReachesPermanentControllerRenderer|TestCreateBootstrapQualifiesControllerPolicyBeforeNativeOutputs|TestCreateOpenBaoTransportMatchesFinalConsumerAndProbe|TestManagedTransportRetainsPreparedOpenBaoControllerTrust|TestIsolatedNamespaceCAPublishesOriginalCAOnlyOnCreate|TestIsolatedNamespaceCAProjectionRejectsMissingInventory|TestIsolatedNamespaceCAProjectionRejectsChangedOriginalOwners|TestCreateFailureDistinguishesTransportFromOverallDeadline|TestCreateFailureReportsAllSafeDependencyIDs|TestIsolatedNativeReadinessUsesRolloutDeadline|TestIsolatedNativeBridgeEndpointsCanInspectConcurrently|TestIsolatedNativeBridgeRejectsReplacedGeneration|TestIsolatedInventoryDisconnectCancelsOriginalRead|TestIsolatedInventoryBridgeKeepsConnectedRead|TestIsolatedInventoryProbeAllowsNativeBridge|TestIsolatedProbeAllowsSameGenerationPublication|TestIsolatedProbeRejectsChangedGenerationDuringBridge|TestIsolatedNativeRolloutWaitAllowsOtherObservations|TestIsolatedNativeReadinessTimeoutReportsSafeLastFailure|TestIsolatedNativeRecordReadinessClassification|TestIsolatedNativeRecordRetriesOnlyTransientReadiness|TestIsolatedRenderedEnvironmentMatchesKubernetesNulls|TestIsolatedWorkloadModelUsesMaintainedFullCatalog|TestIsolatedNativeDeploymentMaintainedAccountWorkerProbes|TestIsolatedNativeDeploymentWrittenOwnerRequiresExactChild|TestIsolatedNativeDeploymentReplacesOriginalExitedContainer|TestWorkloadWaitPreservesLastReadinessAtDeadline|TestWorkloadWaitPreservesConcreteFailureAtDeadline|TestWorkloadWaitPreservesParentCancellation|TestTargetWorkloadAcceptanceWaitsForActualReadiness|TestTargetWorkloadAcceptanceRechecksRealInventory|TestCreateStageAcceptanceWaitsForRealReadiness|TestIsolatedOpenBaoManagedSuccessorAdmission|TestIsolatedOpenBaoManagedStopRequiresObservedDeletion|TestIsolatedProjectionFailureIsScopedToItsOwner|TestIsolatedProjectionFailureBlocksOnlyAffectedNativeGeneration|TestIsolatedProjectionDiagnosticRedactsUnexpectedErrors|TestIsolatedProjectedTokenRotationNativeVolumeAndOriginalNamespace|TestIsolatedProjectedTokenRotationNativeAdmissionLifetime|TestIsolatedProjectedTokenRotationMaintainedAccountCustodyVolume|TestIsolatedProjectedTokenConcurrentRotation|TestIsolatedAccountRuntimeRejectsMissingProcessAndForeignConfiguration|TestIsolatedRuntimeInputDifferenceNamesOnly|TestIsolatedNativeContainerRestartRequiresOriginalOwnership|TestIsolatedNativeReconcileRestartsExitedDependency|TestIsolatedCurrentProcessRecoversDuringDependencyScan|TestIsolatedRecoveryRetainsConfirmedStartsAfterLaterFailure|TestCustodyCRLReadDiagnosticsClassifyKnownHelperFailures|TestIsolatedNativeEndpointRetainsPublishedOriginalPod|TestIsolatedNativeBoundaryFailureRetainsPrivateCause|TestIsolatedNativeEndpointDoesNotRequireUnrelatedContainerReadiness|TestIsolatedAccountHTTPBridgeFailureDoesNotReplay|TestIsolatedFilteredPodReadUsesOnlyReturnedOriginalActor|TestIsolatedFailureRetainsOnlyOriginalContainerExitState|TestIsolatedFailureDiagnosticsWaitForExplicitRelease|TestRuntimeImageAccessPreservesCanceledParent|TestTargetWorkloadImageCancellationPreservesReadinessCause)$' -test.count=1 -test.timeout=15m >"$EVIDENCE/native-prereq.jsonl" 2>&1 || status=$?
if [[ $status -ne 0 ]]; then
  tail -n 20 "$EVIDENCE/native-prereq.jsonl"
  echo "FAIL: runtime/admission prerequisite; preserved evidence: $EVIDENCE" >&2
  exit "$status"
fi
python3 - "$EVIDENCE/native-prereq.jsonl" <<'PY_NATIVE'
import json, sys
required = {"TestIsolatedNativeBillingReleaseSelection", "TestIsolatedNativeBillingFixtureOCI", "TestIsolatedNativeBillingMigration", "TestIsolatedNativeErlangRuntimePrecondition", "TestIsolatedNativeApplicationCRLJobEnvelopes", "TestIsolatedNativeMQTTBrokerCredentialStartup", "TestIsolatedNativeFinalApplicationConfiguration", "TestAuthenticatedCreateOperatorPlanRetainsOriginalAdmission", "TestAuthenticatedCreateOperatorPlanRetainsProviderRecoveryAdmission", "TestCreateRetainedCustodyHoldersWaitForExplicitRetirement", "TestCompletedCustodyReaderAcceptsHistoricalAndRetainedCommands", "TestIsolatedNativeExecRetainsMatchedOwnerFailure", "TestIsolatedNativeExecAllowsConcurrentObservation", "TestIsolatedNativeTCPProbeDistinguishesTransportFromSocket", "TestIsolatedNativeStopAllowsOtherObservations", "TestIsolatedReconcilePendingDependencyAllowsOtherObservation", "TestIsolatedReadinessDoesNotWaitForDependencyReconcile", "TestIsolatedDependencyReconcileOutlivesObservation", "TestIsolatedDependencyReconcileStopsOnClose", "TestIsolatedInventoryWaitsForGenerationPreparation", "TestIsolatedDependencyRecoveryDeadlineStartsWithTarget", "TestIsolatedDependencyInspectionAllowsOtherObservation", "TestIsolatedPreparingGenerationCannotBeObservedOrReplaced", "TestIsolatedVolumePreparationRejectsChangedOriginal", "TestIsolatedCloseWaitsForOriginalVolumePreparation", "TestIsolatedReadinessStallDiagnostic", "TestIsolatedNativeCustodyHolderCleanup", "TestIsolatedWaitClaimUsesOriginalFoundationPostgresBinding", "TestIsolatedWaitClaimUsesAllOriginalFoundationBindings", "TestHealthFreezesSelectedKubernetesIdentityWithoutControllerImage", "TestRolloutHealthUsesQualifiedReleaseAndSelectedKubernetesIdentity", "TestHealthControllerImageReadsOnlySelectedExistingWorkload", "TestHealthUsesExplicitEnvironmentControllerImage", "TestCustodyProjectionWaitDistinguishesInnerDeadlineAndParentCancellation", "TestIsolatedCustodyConfigMapNativeAtomicRefresh", "TestStandaloneHealthUsesInstalledControllerThroughFrozenKubectl", "TestIsolatedProviderHasExistingPrivateArtifactsForReadOnlyHealth", "TestIsolatedClaimInventoryIgnoresUnrelatedFiles", "TestIsolatedClaimInventoryRejectsUnsafeRelevantFiles", "TestIsolatedClaimInventoryPreservesMissingAllocatedOwners", "TestIsolatedClaimInventoryDeletedUnallocatedConsumerStaysPending", "TestIsolatedAccountHTTPFailureDiagnosticsPreserveNativeResponse", "TestIsolatedAccountHTTPFailureDiagnosticsBoundOnlyThePrivateCopy", "TestIsolatedAccountHTTPDiagnosticsSkipSuccessfulAndUnrelatedResponses", "TestCreatePKITrustRejectionPreservesOriginalRequest", "TestCreatePKITrustRejectionNeverReplaysUnknownMutation", "TestCreatePKITrustRejectionChecksCancellationAndOriginalOwner", "TestCreateFinalizerRevocationRequiresOriginalCoveringCRL", "TestFinalizationConflictExecutionContractResumesOnlyConfirmedSealedProgress", "TestIsolatedPublicTLSTailUsesQualifiedHostsAndSameDNS", "TestIsolatedLifecycleCLICachePreservesCanonicalSnapshot", "TestIsolatedFreshConfigurationReachesPermanentControllerRenderer", "TestCreateBootstrapQualifiesControllerPolicyBeforeNativeOutputs", "TestCreateOpenBaoTransportMatchesFinalConsumerAndProbe", "TestManagedTransportRetainsPreparedOpenBaoControllerTrust", "TestIsolatedNamespaceCAPublishesOriginalCAOnlyOnCreate", "TestIsolatedNamespaceCAProjectionRejectsMissingInventory", "TestIsolatedNamespaceCAProjectionRejectsChangedOriginalOwners", "TestCreateFailureDistinguishesTransportFromOverallDeadline", "TestCreateFailureReportsAllSafeDependencyIDs", "TestIsolatedNativeReadinessUsesRolloutDeadline", "TestIsolatedNativeBridgeEndpointsCanInspectConcurrently", "TestIsolatedNativeBridgeRejectsReplacedGeneration", "TestIsolatedInventoryDisconnectCancelsOriginalRead", "TestIsolatedInventoryBridgeKeepsConnectedRead", "TestIsolatedInventoryProbeAllowsNativeBridge", "TestIsolatedProbeAllowsSameGenerationPublication", "TestIsolatedProbeRejectsChangedGenerationDuringBridge", "TestIsolatedNativeRolloutWaitAllowsOtherObservations", "TestIsolatedNativeReadinessTimeoutReportsSafeLastFailure", "TestIsolatedNativeRecordReadinessClassification", "TestIsolatedNativeRecordRetriesOnlyTransientReadiness", "TestIsolatedRenderedEnvironmentMatchesKubernetesNulls", "TestIsolatedWorkloadModelUsesMaintainedFullCatalog", "TestIsolatedNativeDeploymentMaintainedAccountWorkerProbes", "TestIsolatedNativeDeploymentWrittenOwnerRequiresExactChild", "TestIsolatedNativeDeploymentReplacesOriginalExitedContainer", "TestWorkloadWaitPreservesLastReadinessAtDeadline", "TestWorkloadWaitPreservesConcreteFailureAtDeadline", "TestWorkloadWaitPreservesParentCancellation", "TestTargetWorkloadAcceptanceWaitsForActualReadiness", "TestTargetWorkloadAcceptanceRechecksRealInventory", "TestCreateStageAcceptanceWaitsForRealReadiness", "TestIsolatedOpenBaoManagedSuccessorAdmission", "TestIsolatedOpenBaoManagedStopRequiresObservedDeletion", "TestIsolatedProjectionFailureIsScopedToItsOwner", "TestIsolatedProjectionFailureBlocksOnlyAffectedNativeGeneration", "TestIsolatedProjectionDiagnosticRedactsUnexpectedErrors", "TestIsolatedProjectedTokenRotationNativeVolumeAndOriginalNamespace", "TestIsolatedProjectedTokenRotationNativeAdmissionLifetime", "TestIsolatedProjectedTokenRotationMaintainedAccountCustodyVolume", "TestIsolatedProjectedTokenConcurrentRotation", "TestIsolatedAccountRuntimeRejectsMissingProcessAndForeignConfiguration", "TestIsolatedRuntimeInputDifferenceNamesOnly", "TestIsolatedNativeContainerRestartRequiresOriginalOwnership", "TestIsolatedNativeReconcileRestartsExitedDependency", "TestIsolatedCurrentProcessRecoversDuringDependencyScan", "TestIsolatedRecoveryRetainsConfirmedStartsAfterLaterFailure", "TestCustodyCRLReadDiagnosticsClassifyKnownHelperFailures", "TestIsolatedNativeEndpointRetainsPublishedOriginalPod", "TestIsolatedNativeBoundaryFailureRetainsPrivateCause", "TestIsolatedNativeEndpointDoesNotRequireUnrelatedContainerReadiness", "TestIsolatedAccountHTTPBridgeFailureDoesNotReplay", "TestIsolatedFilteredPodReadUsesOnlyReturnedOriginalActor", "TestIsolatedFailureRetainsOnlyOriginalContainerExitState", "TestIsolatedFailureDiagnosticsWaitForExplicitRelease", "TestRuntimeImageAccessPreservesCanceledParent", "TestTargetWorkloadImageCancellationPreservesReadinessCause"}
with open(sys.argv[1]) as stream:
    events = [json.loads(line) for line in stream]
passed = {e.get("Test") for e in events if e.get("Action") == "pass"}
if not required.issubset(passed) or any(e.get("Test") in required and e.get("Action") in ("fail", "skip") for e in events):
    raise SystemExit("FAIL: runtime/admission prerequisites did not execute and pass")
PY_NATIVE
RTK_TEST_LIFECYCLE_COMPLETE=1 \
RTK_TEST_FRESH_SHELL=1 RTK_TEST_FRESH_CREATE=1 RTK_TEST_OPENBAO_FIRST=1 \
RTK_TEST_REAL_REGISTRAR=1 RTK_TEST_FOUNDATION_JOBS=1 \
RTK_TEST_STOP_BEFORE_CUSTODY=1 RTK_TEST_OPENBAO_FIRST_PROOF=0 \
RTK_TEST_VIDEO_RELEASE_MANIFEST="$FIXTURES/image-manifest.json" \
RTK_TEST_RELEASE_SOURCE="$FIXTURES/source" \
RTK_TEST_FOUNDATION_OCI_INPUT_DIR="$FIXTURES/oci" \
RTK_TEST_OPENBAO_OCI_INPUT_DIR="$FIXTURES/oci" \
GOWORK=off GOPROXY=off \
run_lifecycle_tests -test.run '^TestIsolatedFreshShellPreflightReportsRealNoGo$' -test.count=1 -test.timeout=360m >"$EVIDENCE/events.jsonl" 2>&1 || status=$?
if [[ $status -ne 0 ]]; then
  tail -n 20 "$EVIDENCE/events.jsonl"
  echo "FAIL: complete script lifecycle; preserved evidence: $EVIDENCE" >&2
  exit "$status"
fi
python3 - "$EVIDENCE/events.jsonl" <<'PY_COMPLETE'
import json, sys
name = "TestIsolatedFreshShellPreflightReportsRealNoGo"
with open(sys.argv[1]) as stream:
    events = [json.loads(line) for line in stream]
results = [e.get("Action") for e in events if e.get("Test") == name and e.get("Action") in ("pass", "fail", "skip")]
if results != ["pass"]:
    raise SystemExit("FAIL: complete lifecycle test did not execute and pass")
PY_COMPLETE
echo "PASS: complete isolated official-script lifecycle; evidence: $EVIDENCE"
