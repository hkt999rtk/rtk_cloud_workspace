package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestCustodyCRLDiscoveryPreservesSafeFailureReason(t *testing.T) {
	for _, missing := range []string{"deployment-owner", "pod-inventory"} {
		t.Run(missing, func(t *testing.T) {
			r := &maintenanceRuntime{
				readOverride: func(context.Context, string) (deploymentplan.Object, error) {
					if missing == "deployment-owner" {
						return nil, errors.New("PRIVATE_DISCOVERY_CANARY")
					}
					return deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "original"}}, nil
				},
				commandOverride: func(context.Context, []byte, ...string) ([]byte, error) {
					return nil, errors.New("PRIVATE_DISCOVERY_CANARY")
				},
			}
			_, _, err := r.checkConsumerCRL(t.Context(), "video-cloud-dev-account-manager", "account-manager", "pkimanagement", livePKICRLManifestEntry{})
			if err == nil {
				t.Fatal("missing original discovery input was accepted")
			}
			message := custodyCRLReadFailure(err).Error()
			if !strings.Contains(message, "consumer-discovery ("+missing+")") || strings.Contains(message, "PRIVATE_DISCOVERY_CANARY") {
				t.Fatal("discovery failed without a safe actionable reason", message)
			}
		})
	}
}

func TestCustodyCRLDiscoveryNeverPrintsUnrecognizedDetail(t *testing.T) {
	err := custodyConsumerDiscoveryFailure("PRIVATE_DETAIL_CANARY", errors.New("PRIVATE_CAUSE_CANARY"))
	message := custodyCRLReadFailure(err).Error()
	if !strings.Contains(message, "at consumer-discovery") || strings.Contains(message, "PRIVATE_") {
		t.Fatal("unrecognized discovery diagnostic leaked", message)
	}
}
