package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Runtime validity belongs to credentials used by current or planned consumers.
// Only admitted registration mirrors can lose their file-pair dependency.
// Old zero-replica revisions do not keep a listener credential active.
func liveRuntimeSecretReferences(store secretStore) (map[string]bool, map[string]bool, error) {
	var items []deploymentplan.Object
	if rt := store.checkRuntime; rt != nil && rt.devHealth != nil {
		items = rt.devHealth.inventory
	}
	if items == nil {
		var err error
		items, err = runtimeCredentialInventory(store)
		if err != nil {
			return nil, nil, err
		}
	}
	rt := store.checkRuntime
	var planned []deploymentplan.Object
	if rt != nil && rt.preflightPlan != nil {
		for _, resource := range rt.preflightPlan.Resources {
			o := resource.Desired
			if o == nil {
				o = resource.Baseline
			}
			if o == nil {
				continue
			}
			planned = append(planned, o)
		}
	}
	stack := "video-cloud-" + store.Environment
	refs, err := runtimeSecretReferenceIndex(stack, append(items, planned...))
	if err != nil || !rt.managedRegistrationScope() {
		return refs, refs, err
	}
	cfg := rt.custodyReader.cfg
	var deployments []deploymentplan.Object
	for _, o := range items {
		if o["kind"] == "Deployment" {
			deployments = append(deployments, o)
		}
	}
	generation, _, err := environmentCustodyAdmissionWorkloads(cfg, deployments)
	if err != nil {
		return nil, nil, err
	}
	// Use the custody proof from this invocation. Reading another binding
	// here could mix two observations across an ownership change.
	if rt.admitRegistration != nil {
		_, end := rt.devHealth.stage(rt.ctx, "secret-admission-wait")
		err := rt.admitRegistration()
		end()
		if err != nil {
			return nil, nil, err
		}
	}
	admission := rt.registrations
	if admission == nil || admission.binding == nil || admission.binding.Generation != generation {
		return nil, nil, errors.New("original registration custody binding unavailable")
	}
	observed := map[string]string{}
	for _, d := range deployments {
		if id := deploymentplan.ID(d); admission.ownerUIDs[id] != "" {
			observed[id] = deploymentplan.String(deploymentplan.Map(d["metadata"])["uid"])
		}
	}
	for id, uid := range admission.ownerUIDs {
		if observed[id] != uid {
			return nil, nil, errors.New("registration owner changed during credential inventory: " + id)
		}
	}
	clients, err := registrationConsumerReferences(cfg, admission.binding, items, rt.preflightPlan)
	return refs, clients, err
}

func runtimeCredentialInventory(store secretStore) ([]deploymentplan.Object, error) {
	raw, err := secretCheckKubectl([]*deploymentCheckRuntime{store.checkRuntime}, false, "--kubeconfig", store.KubeconfigPath(), "get", "pods,deployments,statefulsets,daemonsets,replicasets,replicationcontrollers,jobs,cronjobs,ingresses,serviceaccounts", "--all-namespaces", "-o", "json")
	if err != nil {
		return nil, errors.New("current credential consumer inventory is unavailable")
	}
	if _, err = decodeDeploymentCheckInventory(raw, "credential consumers"); err != nil {
		return nil, err
	}
	var list struct {
		Items []deploymentplan.Object `json:"items"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil, errors.New("current credential consumer inventory is invalid")
	}
	for _, object := range list.Items {
		namespace := deploymentplan.String(deploymentplan.Map(object["metadata"])["namespace"])
		if namespace == "" || (namespace == "video-cloud-"+store.Environment || strings.HasPrefix(namespace, "video-cloud-"+store.Environment+"-")) && !slicesContainsRuntimeConsumer(deploymentplan.String(object["kind"])) {
			return nil, errors.New("current credential consumer inventory has an unknown kind or namespace")
		}
	}
	return list.Items, nil
}

// Index the candidate separately so its image cannot mask a live Pod.
// Only a reviewed update of the same UID may inherit the managed mount.
func registrationConsumerReferences(cfg deploymentConfig, binding *environmentCustodyBinding, live []deploymentplan.Object, plan *deploymentplan.Plan) (map[string]bool, error) {
	clients, err := registrationClientReferences(cfg, binding, live)
	if err != nil || plan == nil {
		return clients, err
	}
	owners := map[string]string{}
	for _, o := range live {
		if o["kind"] == "Deployment" {
			owners[deploymentplan.ID(o)] = deploymentplan.String(deploymentplan.Map(o["metadata"])["uid"])
		}
	}
	var planned []deploymentplan.Object
	for _, resource := range plan.Resources {
		o := resource.Desired
		if o == nil {
			o = resource.Baseline
		}
		if o == nil {
			continue
		}
		if o["kind"] == "Deployment" && deploymentplan.ID(o) == resource.ID && resource.UID != "" && owners[resource.ID] == resource.UID && (resource.Action == "update" || resource.Action == "retain") {
			o = deploymentplan.Clone(o)
			meta := deploymentplan.Map(o["metadata"])
			if meta["uid"] != nil && meta["uid"] != resource.UID {
				return nil, errors.New("registration target UID differs")
			}
			meta["uid"] = resource.UID
		}
		planned = append(planned, o)
	}
	targets, err := registrationClientReferences(cfg, binding, planned)
	for id := range targets {
		clients[id] = true
	}
	return clients, err
}

func runtimeSecretReferenceIndex(stack string, objects []deploymentplan.Object) (map[string]bool, error) {
	refs := map[string]bool{}
	deployments, podOwners := map[string]string{}, map[string]bool{}
	selected := func(ns string) bool { return ns == stack || strings.HasPrefix(ns, stack+"-") }
	for _, o := range objects {
		m := deploymentplan.Map(o["metadata"])
		ns := deploymentplan.String(m["namespace"])
		if ns == "" && slicesContainsRuntimeConsumer(deploymentplan.String(o["kind"])) {
			return nil, errors.New("current credential consumer has no explicit namespace")
		}
		if !selected(ns) {
			continue
		}
		if o["kind"] == "Deployment" && m["deletionTimestamp"] == nil {
			uid := deploymentplan.String(m["uid"])
			if uid != "" {
				deployments[deploymentplan.ID(o)] = uid
			}
		}
		if o["kind"] == "Pod" {
			for _, value := range certIssuerObjectList(m["ownerReferences"]) {
				uid := deploymentplan.String(deploymentplan.Map(value)["uid"])
				if uid != "" {
					podOwners[ns+"/"+uid] = true
				}
			}
		}
	}
	for _, o := range objects {
		m := deploymentplan.Map(o["metadata"])
		ns := deploymentplan.String(m["namespace"])
		if !selected(ns) {
			continue
		}
		var source any
		spec := deploymentplan.Map(o["spec"])
		switch o["kind"] {
		case "Pod":
			source = spec
		case "Deployment", "StatefulSet", "DaemonSet", "ReplicationController", "Job":
			source = deploymentplan.Map(spec["template"])["spec"]
		case "ReplicaSet":
			if historicalRuntimeReplicaSet(o, deployments, podOwners) {
				continue
			}
			source = deploymentplan.Map(spec["template"])["spec"]
		case "CronJob":
			source = deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(spec["jobTemplate"])["spec"])["template"])["spec"]
		case "Ingress":
			source = spec["tls"]
			if source == nil {
				continue
			}
		case "ServiceAccount":
			source = o["imagePullSecrets"]
			if source == nil {
				continue
			}
			source = deploymentplan.Object{"imagePullSecrets": source}
		default:
			continue // Nonconsumer objects in the qualified target.
		}
		podSpec, isMap := source.(map[string]any)
		if source == nil || isMap && len(podSpec) == 0 {
			return nil, errors.New("current credential consumer has no observable pod or TLS specification")
		}
		if err := collectRuntimeSecretReferences(source, ns, refs); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

func slicesContainsRuntimeConsumer(kind string) bool {
	return kind == "Pod" || kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" || kind == "ReplicationController" || kind == "ReplicaSet" || kind == "Job" || kind == "CronJob" || kind == "Ingress" || kind == "ServiceAccount"
}

func historicalRuntimeReplicaSet(o deploymentplan.Object, deployments map[string]string, podOwners map[string]bool) bool {
	m, spec, status := deploymentplan.Map(o["metadata"]), deploymentplan.Map(o["spec"]), deploymentplan.Map(o["status"])
	ns, uid := deploymentplan.String(m["namespace"]), deploymentplan.String(m["uid"])
	if uid == "" || podOwners[ns+"/"+uid] || spec["replicas"] != float64(0) || status["replicas"] != float64(0) {
		return false
	}
	for _, key := range []string{"readyReplicas", "availableReplicas", "fullyLabeledReplicas"} {
		if value, exists := status[key]; exists && value != float64(0) {
			return false
		}
	}
	generation, genOK := m["generation"].(float64)
	observed, observedOK := status["observedGeneration"].(float64)
	if !genOK || !observedOK || observed < generation {
		return false
	}
	var owner deploymentplan.Object
	for _, value := range certIssuerObjectList(m["ownerReferences"]) {
		candidate := deploymentplan.Map(value)
		if candidate["controller"] == true {
			if owner != nil {
				return false
			}
			owner = candidate
		}
	}
	return owner != nil && owner["kind"] == "Deployment" && deploymentplan.String(owner["uid"]) != "" && deployments["Deployment/"+ns+"/"+deploymentplan.String(owner["name"])] == owner["uid"]
}

func collectRuntimeSecretReferences(value any, namespace string, refs map[string]bool) error {
	bad := func() error {
		return errors.New("credential reference is malformed or uses an unsupported external Secret source")
	}
	add := func(name any) error {
		text, ok := name.(string)
		if !ok || text == "" || strings.ContainsAny(text, "/\r\n\x00") {
			return bad()
		}
		refs["Secret/"+namespace+"/"+text] = true
		return nil
	}
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			switch key {
			case "secretName":
				if err := add(child); err != nil {
					return err
				}
			case "secret", "secretKeyRef", "secretRef", "nodePublishSecretRef":
				m, ok := child.(map[string]any)
				if !ok {
					return bad()
				}
				if n := deploymentplan.String(m["namespace"]); n != "" && n != namespace {
					return bad()
				}
				name := m["name"]
				if name == nil {
					name = m["secretName"]
				}
				if err := add(name); err != nil {
					return err
				}
			case "imagePullSecrets":
				items, ok := child.([]any)
				if !ok {
					return bad()
				}
				for _, item := range items {
					m, ok := item.(map[string]any)
					if !ok {
						return bad()
					}
					if err := add(m["name"]); err != nil {
						return err
					}
				}
			case "secretProviderClass":
				return bad()
			}
			if err := collectRuntimeSecretReferences(child, namespace, refs); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range v {
			if err := collectRuntimeSecretReferences(child, namespace, refs); err != nil {
				return err
			}
		}
	}
	return nil
}

// A registration Secret remains mounted for compatibility. Exclude only the
// obsolete client pair from the expiry decision, never another Secret key,
// second reference, different consumer or malformed key pair. The required
// pki.custody task independently admits the actual OpenBao credentials.
func registrationClientReferences(cfg deploymentConfig, binding *environmentCustodyBinding, objects []deploymentplan.Object) (map[string]bool, error) {
	stack := cfg.Values["CLOUD_STACK_NAME"]
	products, err := environmentCreateProductIdentityIntent(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Values["PKI_STATE_BACKEND"] != "openbao" || binding == nil {
		return runtimeSecretReferenceIndex(stack, objects)
	}
	ns := stack + "-video-cloud"
	owners := map[string]environmentCustodyOwnerBinding{}
	for _, o := range binding.Owners {
		if o.Namespace == ns && o.ServiceAccount == o.ID && len(o.Clients) == 1 {
			owners[o.ID] = o
		}
	}
	// Admit children only through an observed controller UID and the same
	// workload image. A matching label or service account alone is insufficient.
	type controller struct{ uid, account, image string }
	accepted := map[string]controller{}
	scoped := append([]deploymentplan.Object(nil), objects...)
	for _, kind := range []string{"Deployment", "ReplicaSet", "Pod"} {
		for i, o := range objects {
			if o["kind"] != kind {
				continue
			}
			m := deploymentplan.Map(o["metadata"])
			uid := deploymentplan.String(m["uid"])
			if m["namespace"] != ns || uid == "" || m["deletionTimestamp"] != nil {
				continue
			}
			spec := environmentPKIPod(o)
			if kind == "Pod" {
				spec = deploymentplan.Map(o["spec"])
			}
			id := deploymentplan.String(spec["serviceAccountName"])
			owner, ok := owners[id]
			if !ok || len(certIssuerObjectList(spec["containers"])) != 1 || len(certIssuerObjectList(spec["initContainers"])) != 0 || len(certIssuerObjectList(spec["ephemeralContainers"])) != 0 {
				continue
			}
			c := deploymentplan.Map(certIssuerObjectList(spec["containers"])[0])
			image := deploymentplan.String(c["image"])
			if image == "" {
				continue
			}
			if kind == "Deployment" {
				if m["name"] != id {
					continue
				}
			} else {
				refs := certIssuerObjectList(m["ownerReferences"])
				if len(refs) != 1 {
					continue
				}
				ref := deploymentplan.Map(refs[0])
				parent := "Deployment"
				if kind == "Pod" {
					parent = "ReplicaSet"
				}
				key := parent + "/" + ns + "/" + deploymentplan.String(ref["name"])
				want := controller{deploymentplan.String(ref["uid"]), id, image}
				if ref["kind"] != parent || ref["controller"] != true || accepted[key] != want {
					continue
				}
			}
			if !managedRegistrationClient(cfg, binding, owner, products, spec, c) {
				continue
			}
			accepted[deploymentplan.ID(o)] = controller{uid, id, image}
			clone := deploymentplan.Clone(o)
			pod := deploymentplan.Map(clone["spec"])
			if kind != "Pod" {
				pod = environmentPKIPod(clone)
			}
			pod["volumes"] = environmentCreateRemoveNamed(pod["volumes"], "platform-service-identity")
			scoped[i] = clone
		}
	}
	return runtimeSecretReferenceIndex(stack, scoped)
}

func managedRegistrationClient(cfg deploymentConfig, binding *environmentCustodyBinding, owner environmentCustodyOwnerBinding, products []environmentCreateProductIdentity, spec, c deploymentplan.Object) bool {
	id, ns := owner.ID, owner.Namespace
	prefix := cfg.Environment + "/" + binding.Generation + "/" + id
	name := strings.TrimPrefix(id, "video-cloud-")
	if c["name"] != name || len(certIssuerObjectList(c["args"])) != 0 || len(certIssuerObjectList(c["command"])) != 1 || certIssuerObjectList(c["command"])[0] != "/app/"+name || c["lifecycle"] != nil {
		return false
	}
	for _, probe := range []string{"readinessProbe", "livenessProbe", "startupProbe"} {
		if deploymentplan.Map(c[probe])["exec"] != nil {
			return false
		}
	}
	required := registrationTransportSettings(cfg.Values["CLOUD_STACK_NAME"], binding.ServiceRootSHA256)
	required["PKI_STATE_BACKEND"] = "openbao"
	required["PKI_STATE_KV_MOUNT"] = cfg.Values["PKI_STATE_KV_MOUNT"]
	required["PKI_STATE_RECORD_PREFIX"] = prefix
	required["PKI_STATE_OPENBAO_ROLE"] = environmentCustodyRoleName(prefix)
	required["PKI_ENVIRONMENT"] = cfg.Environment
	const trustPath = "/run/pki-registration-service-trust"
	env, err := environmentPKINamedFields(c["env"])
	if err != nil || owner.Clients[0].StatePath != required["PKI_REGISTRATION_IDENTITY_STATE"] {
		return false
	}
	for k, want := range required {
		if want == "" || env[k]["value"] != want || env[k]["valueFrom"] != nil {
			return false
		}
	}
	const volume = "platform-service-identity"
	mounts, err := environmentPKINamedFields(c["volumeMounts"])
	m := mounts[volume]
	if err != nil || m != nil && (m["mountPath"] != "/etc/video_cloud/platform-service" || m["readOnly"] != true || m["subPath"] != nil || m["subPathExpr"] != nil) {
		return false
	}
	volumes, err := environmentPKINamedFields(spec["volumes"])
	if err != nil {
		return false
	}
	// The managed identity must resolve to its own writable memory volume.
	// An env value alone cannot prove which file will be read.
	placement := deploymentplan.Object{"metadata": deploymentplan.Object{"namespace": ns}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": spec}}}
	if _, ok := environmentCustodyMemoryRelativeFile(placement, c, "pki-registration-state", owner.Clients[0].StatePath); !ok {
		return false
	}
	trust := mounts["pki-registration-service-trust"]
	source := deploymentplan.Map(volumes["pki-registration-service-trust"]["configMap"])
	if trust["mountPath"] != trustPath || trust["readOnly"] != true || trust["subPath"] != nil || trust["subPathExpr"] != nil || source["name"] != "pki-create-service-trust" || source["items"] != nil {
		return false
	}
	if m == nil {
		placement["kind"] = "Deployment"
		deploymentplan.Map(placement["metadata"])["name"] = id
		for _, p := range products {
			if owner.Clients[0].Subject == p.Subject && slices.Contains(owner.StorageAliases, p.Claim) && nativeRegistrationProjection(placement, c, p.Service) {
				return true
			}
		}
		return false
	}
	legacy := deploymentplan.Map(volumes[volume]["secret"])
	if legacy["items"] != nil {
		return false
	}
	secret := deploymentplan.String(legacy["secretName"])
	for _, p := range products {
		if p.Subject != "service:logger" && p.ID == "Secret/"+ns+"/"+secret && slices.Contains(owner.StorageAliases, p.Claim) && owner.Clients[0].Subject == p.Subject && environmentCustodyProductWorkload(strings.TrimPrefix(p.Subject, "service:")) == id {
			return true
		}
	}
	return false
}
