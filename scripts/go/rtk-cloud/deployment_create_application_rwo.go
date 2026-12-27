package main

import (
	"context"
	"strings"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Required node affinity preserves scheduler, taint and volume checks.
// The rolling replacement reader needs the same placement as the Job.
type applicationMount struct {
	ClaimUID, Volume, ReaderUID, PodName, PodUID, Node, NodeUID string
}

func mountBlock(reason string) error {
	return &deploymentplan.Blocker{ID: "deployment.create.bootstrap.rwo", Resource: "pki-service-bootstrap-state", Cause: reason, Next: "check the original bound claim, its sole Ready custody reader and that node; do not move the disk or rerun a signing Job"}
}

func (m applicationMount) pin(object deploymentplan.Object) error {
	pod := environmentPKIPod(object)
	if m.Node == "" || pod == nil || pod["nodeName"] != nil || pod["affinity"] != nil {
		return mountBlock("missing custody node or conflicting placement")
	}
	field := deploymentplan.Object{"key": "metadata.name", "operator": "In", "values": []any{m.Node}}
	term := deploymentplan.Object{"matchFields": []any{field}}
	required := deploymentplan.Object{"nodeSelectorTerms": []any{term}}
	pod["affinity"] = deploymentplan.Object{"nodeAffinity": deploymentplan.Object{"requiredDuringSchedulingIgnoredDuringExecution": required}}
	return nil
}

func custodyController(obj deploymentplan.Object, kind string) (string, string) {
	meta := deploymentplan.Map(obj["metadata"])
	refs := certIssuerObjectList(meta["ownerReferences"])
	if len(refs) != 1 || meta["deletionTimestamp"] != nil {
		return "", ""
	}
	ref := deploymentplan.Map(refs[0])
	name, uid := deploymentplan.String(ref["name"]), deploymentplan.String(ref["uid"])
	if ref["controller"] != true || ref["kind"] != kind || name == "" || !environmentBootstrapOwnerUUID.MatchString(uid) {
		return "", ""
	}
	return name, uid
}

func applicationClaimReader(pods []deploymentplan.Object, claim, reader string) (deploymentplan.Object, error) {
	var active deploymentplan.Object
	for _, pod := range pods {
		spec := deploymentplan.Map(pod["spec"])
		status := deploymentplan.Map(pod["status"])
		if status["phase"] == "Succeeded" || status["phase"] == "Failed" {
			continue
		}
		for _, raw := range certIssuerObjectList(spec["volumes"]) {
			volume := deploymentplan.Map(raw)
			if deploymentplan.Map(volume["persistentVolumeClaim"])["claimName"] != claim {
				continue
			}
			meta := deploymentplan.Map(pod["metadata"])
			if active != nil || !initialAccountPodReady(pod) || meta["deletionTimestamp"] != nil || deploymentplan.Map(meta["labels"])["app.kubernetes.io/name"] != reader || spec["nodeName"] == nil || volume["name"] != "state" {
				return nil, mountBlock("conflicting claim consumer or custody reader is not Ready")
			}
			container := managedNamedField(spec["containers"], "custody")
			mount := managedNamedField(container["volumeMounts"], "state")
			if mount["mountPath"] != "/run/pki-bootstrap" || mount["subPath"] != nil || mount["subPathExpr"] != nil {
				return nil, mountBlock("custody reader does not mount the original claim root")
			}
			active = pod
		}
	}
	if active == nil {
		return nil, mountBlock("no active custody reader for the original claim")
	}
	return active, nil
}

func (a *applicationSessionRenewal) observeMount(ctx context.Context, runtime environmentCreateBootstrapRuntime) (applicationMount, error) {
	e, b := runtime.Execution, runtime.Backend
	var m applicationMount
	s := a.recovery.Ceremony
	ns, claim, reader := e.Journal.Stack+"-video-cloud", s.BootstrapClaim, s.CustodyReader
	if claim != "pki-service-bootstrap-state" || reader != "pki-bootstrap-custody-"+e.Journal.PlanSHA256[:12] || s.BootstrapCredentialNamespace != ns {
		return m, mountBlock("foreign bootstrap reader or claim")
	}
	_, source, err := acceptedCreateStage(e.Store, e, "kubernetes/service-session")
	if err != nil {
		return m, err
	}
	_, custody, err := acceptedCreateStage(e.Store, e, "kubernetes/service-custody-reader")
	if err != nil {
		return m, err
	}
	id := "PersistentVolumeClaim/" + ns + "/" + claim
	m.ClaimUID = source.Owners[id]
	m.ReaderUID = custody.Owners["Deployment/"+ns+"/"+reader]
	pvc, err := b.Read(ctx, id)
	if err != nil {
		return m, err
	}
	spec, meta := deploymentplan.Map(pvc["spec"]), deploymentplan.Map(pvc["metadata"])
	m.Volume = deploymentplan.String(spec["volumeName"])
	if !environmentBootstrapOwnerUUID.MatchString(m.ClaimUID) || meta["uid"] != m.ClaimUID || meta["deletionTimestamp"] != nil || m.Volume == "" || deploymentplan.Map(pvc["status"])["phase"] != "Bound" || deploymentplan.Digest(spec["accessModes"]) != deploymentplan.Digest([]string{"ReadWriteOnce"}) {
		return m, mountBlock("expected the original bound ReadWriteOnce PVC and PV")
	}
	raw, err := b.command(ctx, nil, "get", "pods", "--namespace", ns, "-o", "json")
	if err != nil {
		return m, mountBlock("cannot list namespace claim consumers")
	}
	pods, err := decodeManagedLateLogClaimPods(raw, ns)
	if err != nil {
		return m, mountBlock("incomplete namespace Pod inventory")
	}
	pod, err := applicationClaimReader(pods, claim, reader)
	if err != nil {
		return m, err
	}
	m.PodName = deploymentplan.String(deploymentplan.Map(pod["metadata"])["name"])
	m.PodUID = deploymentplan.String(deploymentplan.Map(pod["metadata"])["uid"])
	rsName, rsUID := custodyController(pod, "ReplicaSet")
	if rsUID == "" {
		return m, mountBlock("missing reader ReplicaSet owner")
	}
	rs, err := b.Read(ctx, "ReplicaSet/"+ns+"/"+rsName)
	if err != nil {
		return m, err
	}
	owner, uid := custodyController(rs, "Deployment")
	if owner != reader || uid == "" || uid != m.ReaderUID || deploymentplan.Map(rs["metadata"])["uid"] != rsUID {
		return m, mountBlock("reader does not belong to the original custody Deployment")
	}
	m.Node = deploymentplan.String(deploymentplan.Map(pod["spec"])["nodeName"])
	if m.Node == "" || strings.Contains(m.Node, "/") {
		return m, mountBlock("unknown reader node")
	}
	node, err := b.Read(ctx, "Node//"+m.Node)
	if err != nil {
		return m, err
	}
	meta = deploymentplan.Map(node["metadata"])
	m.NodeUID = deploymentplan.String(meta["uid"])
	ready := false
	for _, raw := range certIssuerObjectList(deploymentplan.Map(node["status"])["conditions"]) {
		c := deploymentplan.Map(raw)
		if c["type"] == "Ready" {
			ready = c["status"] == "True"
		}
	}
	spec = deploymentplan.Map(node["spec"])
	if !ready || !environmentBootstrapOwnerUUID.MatchString(m.NodeUID) || meta["name"] != m.Node || meta["deletionTimestamp"] != nil || spec["unschedulable"] == true {
		return m, mountBlock("custody node is unavailable or cordoned")
	}
	for _, v := range certIssuerObjectList(spec["taints"]) {
		effect := deploymentplan.Map(v)["effect"]
		if effect == "NoSchedule" || effect == "NoExecute" {
			return m, mountBlock("custody node has a blocking taint")
		}
	}
	return m, nil
}
