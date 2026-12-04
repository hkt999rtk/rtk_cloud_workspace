package main

import (
	"slices"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestFinalWorkloadsFollowDeclaredPKIStartupDependencies(t *testing.T) {
	const stack = "video-cloud-dev"
	controller := "Deployment/" + stack + "-video-cloud/pki-controller"
	issuer := "Deployment/" + stack + "-video-cloud/certissuer"
	openbao := "StatefulSet/" + stack + "-secrets/openbao"
	postgres := "StatefulSet/" + stack + "-platform/postgresql"
	workload := func(kind, namespace, name string, env ...deploymentplan.Object) deploymentplan.Definition {
		values := make([]any, len(env))
		for i := range env {
			values[i] = env[i]
		}
		return deploymentplan.Definition{Phase: "workload", Object: deploymentplan.Object{"apiVersion": "apps/v1", "kind": kind, "metadata": deploymentplan.Object{"namespace": namespace, "name": name}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "main", "env": values}}}}}}}
	}
	ref := deploymentplan.Object{"name": "PKI_MANAGEMENT_CONTROLLER_URL", "value": "https://pki-controller." + stack + "-video-cloud.svc:18446"}
	databaseRef := deploymentplan.Object{"name": "PKI_DATABASE_URL", "valueFrom": deploymentplan.Object{"secretKeyRef": deploymentplan.Object{"name": "pki-verifier-database", "key": "url"}}}
	issuerRef := deploymentplan.Object{"name": "PKI_MANAGEMENT_ISSUER_URL", "value": "https://certissuer." + stack + "-video-cloud.svc:18445"}
	foreign := deploymentplan.Object{"name": "PKI_MANAGEMENT_CONTROLLER_URL", "value": "https://elsewhere.invalid:18446"}
	for _, tc := range []struct {
		name                                         string
		baoRefsController, wantRootEdge, hasDatabase bool
	}{{"openbao-root", false, true, true}, {"existing-openbao-controller-dependency", true, false, true}, {"openbao-without-database", false, true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			var baoEnv []deploymentplan.Object
			if tc.hasDatabase {
				baoEnv = append(baoEnv, databaseRef)
			}
			if tc.baoRefsController {
				baoEnv = append(baoEnv, ref)
			}
			bao := workload("StatefulSet", stack+"-secrets", "openbao", baoEnv...)
			defs := []deploymentplan.Definition{workload("Deployment", stack+"-account-manager", "account-manager", ref, issuerRef), workload("Deployment", stack+"-video-cloud", "pki-controller"), workload("Deployment", stack+"-video-cloud", "certissuer", ref), bao, workload("StatefulSet", stack+"-platform", "postgresql"), workload("Deployment", stack+"-frontend", "frontend", foreign)}
			defs = bindEnvironmentWorkloadDependencies(defs, stack)
			for _, d := range defs {
				id := deploymentplan.ID(d.Object)
				switch id {
				case "Deployment/" + stack + "-account-manager/account-manager":
					if !slices.Contains(d.Dependencies, controller) {
						t.Error("controller consumer lacks startup dependency")
					}
					if !slices.Contains(d.Dependencies, issuer) {
						t.Error("issuer consumer lacks startup dependency")
					}
				case issuer:
					if !slices.Contains(d.Dependencies, controller) {
						t.Error("issuer lacks controller dependency")
					}
				case controller:
					if slices.Contains(d.Dependencies, openbao) != tc.wantRootEdge {
						t.Errorf("openbao root dependency differs: %v", d.Dependencies)
					}
				case "Deployment/" + stack + "-frontend/frontend":
					if slices.Contains(d.Dependencies, controller) {
						t.Error("foreign endpoint added an unrelated dependency")
					}
				case openbao:
					if slices.Contains(d.Dependencies, postgres) != tc.hasDatabase {
						t.Error("PKI database dependency differs from selected settings")
					}
					if slices.Contains(d.Dependencies, controller) {
						t.Error("created a circular dependency")
					}
				}
			}
			plan, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: "dev", Stack: stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest("config"), ReleaseSHA256: deploymentplan.Digest("release"), BindingsSHA256: deploymentplan.Digest("bindings")}, defs, nil)
			if err != nil {
				t.Fatal(err)
			}
			order := map[string]int{}
			for i, r := range plan.Resources {
				order[r.ID] = i
			}
			account := "Deployment/" + stack + "-account-manager/account-manager"
			if order[controller] >= order[issuer] || order[issuer] >= order[account] {
				t.Fatalf("unsafe service order: %v", order)
			}
			if tc.wantRootEdge && order[openbao] >= order[controller] {
				t.Fatalf("OpenBao ordered after controller: %v", order)
			}
			if tc.hasDatabase && order[postgres] >= order[openbao] {
				t.Fatalf("database ordered after OpenBao: %v", order)
			}
		})
	}
	t.Run("database-without-controller", func(t *testing.T) {
		defs := bindEnvironmentWorkloadDependencies([]deploymentplan.Definition{workload("StatefulSet", stack+"-secrets", "openbao", databaseRef), workload("StatefulSet", stack+"-platform", "postgresql")}, stack)
		if !slices.Contains(defs[0].Dependencies, postgres) {
			t.Fatal("configured database dependency was lost without a controller")
		}
	})
}
