package main

import (
	"net/url"
	"slices"
	"strings"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Final create and upgrade share the same runtime graph. Only workloads whose
// rendered settings explicitly address the selected Controller wait for it.
func bindEnvironmentWorkloadDependencies(definitions []deploymentplan.Definition, stack string) []deploymentplan.Definition {
	controller := "Deployment/" + stack + "-video-cloud/pki-controller"
	issuer := "Deployment/" + stack + "-video-cloud/certissuer"
	openbao := "StatefulSet/" + stack + "-secrets/openbao"
	postgres := "StatefulSet/" + stack + "-platform/postgresql"
	index := map[string]int{}
	for i, d := range definitions {
		if d.Phase == "workload" && !d.Retire {
			index[deploymentplan.ID(d.Object)] = i
		}
	}
	controllerIndex, hasController := index[controller]
	refsService := func(object deploymentplan.Object, service, suffix string) bool {
		pod := environmentPKIPod(object)
		for _, group := range []string{"initContainers", "containers"} {
			for _, item := range certIssuerObjectList(pod[group]) {
				for _, raw := range certIssuerObjectList(deploymentplan.Map(item)["env"]) {
					v := deploymentplan.Map(raw)
					if !strings.HasSuffix(deploymentplan.String(v["name"]), suffix) {
						continue
					}
					u, err := url.Parse(deploymentplan.String(v["value"]))
					host := service + "." + stack + "-video-cloud.svc"
					if err == nil && u.Scheme == "https" && (u.Hostname() == host || u.Hostname() == host+".cluster.local") {
						return true
					}
				}
			}
		}
		return false
	}
	add := func(i int, dependency string) {
		if !slices.Contains(definitions[i].Dependencies, dependency) {
			definitions[i].Dependencies = append(append([]string(nil), definitions[i].Dependencies...), dependency)
		}
	}
	var dependsOn func(string, string, map[string]bool) bool
	dependsOn = func(id, target string, seen map[string]bool) bool {
		if id == target {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		i, ok := index[id]
		if !ok {
			return false
		}
		for _, dependency := range definitions[i].Dependencies {
			if dependsOn(dependency, target, seen) {
				return true
			}
		}
		return false
	}
	// The retained OpenBao PKI host verifies startup trust through its
	// configured PKI database. Wait for that selected database only when the
	// actual OpenBao Pod declares the input; ordinary OpenBao has no such edge.
	if i, exists := index[openbao]; exists {
		if _, hasPostgres := index[postgres]; hasPostgres && !dependsOn(postgres, openbao, map[string]bool{}) {
			pod := environmentPKIPod(definitions[i].Object)
			for _, group := range []string{"initContainers", "containers"} {
				for _, raw := range certIssuerObjectList(pod[group]) {
					for _, item := range certIssuerObjectList(deploymentplan.Map(raw)["env"]) {
						v := deploymentplan.Map(item)
						if v["name"] == "PKI_DATABASE_URL" && (deploymentplan.String(v["value"]) != "" || len(deploymentplan.Map(v["valueFrom"])) > 0) {
							add(i, postgres)
						}
					}
				}
			}
		}
	}
	if i, exists := index[openbao]; hasController && exists && !refsService(definitions[i].Object, "pki-controller", "CONTROLLER_URL") && !dependsOn(openbao, controller, map[string]bool{}) {
		add(controllerIndex, openbao)
	}
	if hasController {
		for id, i := range index {
			if id != controller && id != openbao && refsService(definitions[i].Object, "pki-controller", "CONTROLLER_URL") && !dependsOn(controller, id, map[string]bool{}) {
				add(i, controller)
			}
		}
	}
	if _, exists := index[issuer]; exists {
		for id, i := range index {
			if id != issuer && id != controller && id != openbao && refsService(definitions[i].Object, "certissuer", "URL") && !dependsOn(issuer, id, map[string]bool{}) {
				add(i, issuer)
			}
		}
	}
	return definitions
}
