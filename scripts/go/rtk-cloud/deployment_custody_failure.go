package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

var custodyDiagnosticName = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]{0,252}$`)

// Collect only public, allowlisted diagnostics for the deployment report.
// Never store arbitrary stderr, termination messages, identity state or JWTs.
func custodyFailureLog(parent context.Context, b environmentKubernetesBackend, job deploymentplan.Object, ns, name, uid string, verify func(context.Context) error) string {
	container := managedNamedField(environmentPKIPod(job)["containers"], "inspect")
	cmd := certIssuerObjectList(container["command"])
	if len(cmd) != 7 || cmd[0] != "/app/serviceidentity-bootstrap" || cmd[1] != "inspect-admitted" {
		return ""
	}
	subject := deploymentplan.String(cmd[4])
	if !custodyDiagnosticName.MatchString(subject) {
		return ""
	}
	prefix := " step=inspect-admitted subject=" + subject
	unavailable := prefix + " log=unavailable"
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer cancel()
	if verify(ctx) != nil {
		return unavailable
	}
	raw, err := b.command(ctx, nil, "--namespace", ns, "get", "pods", "--selector", "batch.kubernetes.io/controller-uid="+uid, "-o", "json")
	pods, err := decodeCustodyHelperPods(raw, err)
	if err != nil || len(pods) != 1 {
		return unavailable
	}
	pod := pods[0]
	meta := deploymentplan.Map(pod["metadata"])
	podName := deploymentplan.String(meta["name"])
	podUID := deploymentplan.String(meta["uid"])
	owner, ownerUID := custodyController(pod, "Job")
	status := deploymentplan.Map(pod["status"])
	if owner != name || ownerUID != uid || meta["namespace"] != ns || !custodyDiagnosticName.MatchString(podName) || !environmentBootstrapOwnerUUID.MatchString(podUID) || status["phase"] != "Failed" || !deploymentplan.Matches(deploymentplan.Object{"kind": "Pod", "spec": environmentPKIPod(job)}, deploymentplan.Object{"kind": "Pod", "spec": pod["spec"]}) {
		return unavailable
	}
	term := deploymentplan.Map(deploymentplan.Map(managedNamedField(status["containerStatuses"], "inspect")["state"])["terminated"])
	code, ok := term["exitCode"].(float64)
	if !ok || code < 1 || code > 255 || float64(int(code)) != code {
		return unavailable
	}
	raw, logErr := b.command(ctx, nil, "--namespace", ns, "logs", "pod/"+podName, "--container", "inspect", "--tail=20", "--limit-bytes=4096")
	current, err := b.Read(ctx, "Pod/"+ns+"/"+podName)
	if err != nil || deploymentplan.Map(current["metadata"])["uid"] != podUID || verify(ctx) != nil {
		return unavailable
	}
	result := fmt.Sprintf("%s pod=%s exit=%d", prefix, podName, int(code))
	if logErr != nil {
		return result + " log=unavailable"
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "committed identity admission refused" {
			return result + " log=committed identity admission refused [PKI_CUSTODY_ADMISSION_REFUSED]"
		}
	}
	return result + " log=redacted"
}
