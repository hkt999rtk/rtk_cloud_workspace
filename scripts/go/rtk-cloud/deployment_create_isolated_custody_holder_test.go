package main

import (
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestCreateRetainedCustodyHoldersWaitForExplicitRetirement(t *testing.T) {
	cfg, plan, runtime, service := createServiceRecipeFixture(t, "dev")
	service.CustodyReader = "pki-bootstrap-custody-0123456789ab"
	service.BootstrapClaim = "pki-service-bootstrap-state"
	namespace := plan.Stack + "-account-manager"
	claim := environmentCreateServiceOwnerClaim("account-manager")
	client := environmentCreateServiceOwnerIdentityPath("account-manager", "client.json")
	server := environmentCreateServiceOwnerIdentityPath("account-manager", "server.json")
	product := environmentCreateProductIdentity{Subject: "service:factory-enroll", Claim: "original-product-state"}
	enrollment, err := productIdentityEnrollmentOwner(cfg, plan, runtime, service, product)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		definition deploymentplan.Definition
		command    string
	}{
		{"bootstrap-custody", renderEnvironmentCreateCustodyReader(cfg, plan, service), "exec sleep infinity"},
		{"server-export", environmentCreateOwnedServerReader(plan, service, namespace, "pki-export-account-manager-0123456789ab", "account-manager", claim, environmentCreateServiceState, client, server, "account-manager."+namespace+".svc.cluster.local", true), "exec sleep infinity"},
		{"product-enrollment", enrollment, "/app/serviceidentity-bootstrap " + product.Subject + " && exec sleep infinity"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			containers := certIssuerObjectList(environmentPKIPod(tc.definition.Object)["containers"])
			if len(containers) != 1 {
				t.Fatal("maintained retained holder must have one original container")
			}
			actual := deploymentplan.Map(containers[0])["command"]
			if deploymentplan.Digest(actual) != deploymentplan.Digest([]any{"/bin/sh", "-ec", tc.command}) {
				t.Fatalf("retained original holder must remain available until explicit retirement; command=%v", actual)
			}
		})
	}
}

func TestCompletedCustodyReaderAcceptsHistoricalAndRetainedCommands(t *testing.T) {
	_, plan, _, service := createServiceRecipeFixture(t, "dev")
	namespace := plan.Stack + "-account-manager"
	claim := environmentCreateServiceOwnerClaim("account-manager")
	client := environmentCreateServiceOwnerIdentityPath("account-manager", "client.json")
	server := environmentCreateServiceOwnerIdentityPath("account-manager", "server.json")
	name := "account-manager." + namespace + ".svc.cluster.local"
	original := environmentCreateOwnedServerReader(plan, service, namespace, "pki-export-account-manager-0123456789ab", "account-manager", claim, environmentCreateServiceState, client, server, name, true).Object
	for _, tc := range []struct {
		name, command string
		accepted      bool
	}{
		{"historical", "exec sleep 3600", true},
		{"retained", "exec sleep infinity", true},
		{"different-finite-command", "exec sleep 7200", false},
		{"different-program", "exec tail -f /dev/null", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := deploymentplan.Clone(original)
			container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(current)["containers"])[0])
			container["command"] = []any{"/bin/sh", "-ec", tc.command}
			if actual := managedLateCompletedExportReaderMatches(current, plan, service, namespace, claim, environmentCreateServiceState, client, name); actual != tc.accepted {
				t.Fatalf("exact historical/retained command compatibility=%v, want %v", actual, tc.accepted)
			}
		})
	}
	for _, tc := range []string{"foreign-image", "foreign-claim"} {
		t.Run(tc, func(t *testing.T) {
			current := deploymentplan.Clone(original)
			container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(current)["containers"])[0])
			if tc == "foreign-image" {
				container["image"] = "foreign-image"
			} else {
				volume := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(current)["volumes"])[0])
				deploymentplan.Map(volume["persistentVolumeClaim"])["claimName"] = "foreign-claim"
			}
			if managedLateCompletedExportReaderMatches(current, plan, service, namespace, claim, environmentCreateServiceState, client, name) {
				t.Fatal("changed original image/claim recipe accepted")
			}
		})
	}
}
