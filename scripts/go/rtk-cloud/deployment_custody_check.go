package main

import (
	"context"
	"encoding/json"
	"errors"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func (c *compiledEnvironmentDeployment) newCheckRuntime(ctx context.Context) *deploymentCheckRuntime {
	return newEnvironmentCheckRuntime(ctx, c.Configuration, c.Store, &c.Backend, c.Release.Images["LKE_PKI_CONTROLLER_IMAGE"].Reference)
}

// Checkers consume selected settings/images and original generation facts. This
// initializes only a reader, never provider configuration, keys or a writer Lease.
func newEnvironmentCheckRuntime(ctx context.Context, cfg deploymentConfig, store secretStore, backend *environmentKubernetesBackend, image string) *deploymentCheckRuntime {
	r := newDeploymentCheckRuntime(ctx, cfg.Environment)
	if backend != nil {
		r = newFrozenDeploymentCheckRuntime(ctx, cfg.Environment, *backend)
	}
	if cfg.Values["PKI_STATE_BACKEND"] != "openbao" {
		return r
	}
	r.custodyRequired = true
	bad := func() *deploymentCheckRuntime {
		r.custodyError = errors.New("selected environment custody inspection inputs are unavailable")
		return r
	}
	if store.Environment != cfg.Environment || store.Root == "" {
		return bad()
	}
	var selected environmentKubernetesBackend
	if backend != nil {
		selected = *backend
	} else {
		content, err := readBoundedEnvironmentFile(store.KubeconfigPath(), true)
		if err != nil {
			return bad()
		}
		selected, err = newEnvironmentKubernetesBackend(string(content), cfg.Environment)
		if err != nil {
			return bad()
		}
		selected.Store = store
	}
	if selected.Store.Root != store.Root || selected.Store.Environment != cfg.Environment {
		return bad()
	}
	// Keep all independent health reads bound to the selected identity even
	// when the optional custody helper cannot resolve its image.
	selected.KubeconfigContent = append([]byte(nil), selected.KubeconfigContent...)
	r = newFrozenDeploymentCheckRuntime(ctx, cfg.Environment, selected)
	r.custodyRequired = true
	if image == "" {
		operator, err := store.readOperator()
		if err != nil {
			return bad()
		}
		// readOperator already projects the selected environment image roles.
		image = firstNonEmpty(operator["PKI_CONTROLLER_IMAGE"], operator["LKE_PKI_CONTROLLER_IMAGE"], cfg.Values["LKE_PKI_CONTROLLER_IMAGE"], cfg.Values["PKI_CONTROLLER_IMAGE"])
		if image == "" {
			// A fresh create may use a formal release manifest without writing an
			// image override. Reuse the selected environment's installed helper
			// image for this read-only inspection; never change its version.
			image, err = environmentHealthControllerImage(ctx, cfg, selected.Read)
			if err != nil {
				return bad()
			}
		}
	}
	if !immutableEnvironmentImage.MatchString(image) {
		return bad()
	}
	// The ordinary checker and independent helper share the selected snapshot.
	r.custodyReader = &maintenanceRuntime{cfg: cfg, store: store, backend: selected, image: image}
	return r
}

// A fixed stage identifies where public CRL evidence failed without exposing
// the underlying Kubernetes, OpenBao or native process output.
type custodyCRLStageError struct {
	stage  string
	detail string
	cause  error
}

func (e *custodyCRLStageError) Error() string { return "custody CRL inspection failed" }
func (e *custodyCRLStageError) Unwrap() error { return e.cause }

func custodyConsumerDiscoveryFailure(detail string, cause error) error {
	return &custodyCRLStageError{stage: "consumer-discovery", detail: detail, cause: cause}
}

// Find this exact original workload without asking its failed container to boot.
// No image-version equality or unrelated workload health is required here.
func (r *maintenanceRuntime) checkConsumerCRL(ctx context.Context, namespace, target, container string, entry livePKICRLManifestEntry) (environmentCustodyCRLState, string, error) {
	return r.checkConsumerCRLUsing(ctx, namespace, target, container, entry, r)
}

func (r *maintenanceRuntime) checkConsumerCRLUsing(ctx context.Context, namespace, target, container string, entry livePKICRLManifestEntry, reader *maintenanceRuntime) (environmentCustodyCRLState, string, error) {
	selected, _, err := r.discoverCRLConsumer(ctx, namespace, target, container, entry)
	if err != nil {
		return environmentCustodyCRLState{}, "", err
	}
	issuer := manifestCRLIssuer(entry)
	// A discovery snapshot can be shared. Re-read the actual Pod and full
	// owner chain around each independent committed-state inspection.
	state, err := reader.installedCRL(ctx, *selected, issuer)
	if err != nil {
		var staged *custodyCRLStageError
		if !errors.As(err, &staged) {
			err = &custodyCRLStageError{stage: "committed-readback", cause: err}
		}
	}
	return state, selected.ConsumerID, err
}

func (r *maintenanceRuntime) discoverCRLConsumer(ctx context.Context, namespace, target, container string, entry livePKICRLManifestEntry) (*crlMaintenanceConsumer, string, error) {
	var empty *crlMaintenanceConsumer
	bad := func(detail string) (*crlMaintenanceConsumer, string, error) {
		return empty, "", custodyConsumerDiscoveryFailure(detail, errors.New("CRL check lacks its original unique workload, custody scope or issuer"))
	}
	id := "Deployment/" + namespace + "/" + target
	owner, err := r.read(ctx, id)
	uid := deploymentplan.String(deploymentplan.Map(owner["metadata"])["uid"])
	if err != nil || uid == "" {
		return bad("deployment-owner")
	}
	raw, err := r.command(ctx, nil, "get", "pods", "--namespace", namespace, "-o", "json")
	var pods struct {
		Items []deploymentplan.Object `json:"items"`
	}
	if err != nil || json.Unmarshal(raw, &pods) != nil {
		return bad("pod-inventory")
	}
	var selected *crlMaintenanceConsumer
	for _, pod := range pods.Items {
		meta := deploymentplan.Map(pod["metadata"])
		if meta["namespace"] != namespace || meta["deletionTimestamp"] != nil {
			continue
		}
		source := managedNamedField(deploymentplan.Map(pod["spec"])["containers"], container)
		if mqttFoundationEnv(source, "PKI_STATE_BACKEND") != "openbao" {
			continue
		}
		c := crlMaintenanceConsumer{Namespace: namespace, Pod: deploymentplan.String(meta["name"]), PodUID: deploymentplan.String(meta["uid"]), Container: container, StatePath: entry.StatePath, IssuerID: entry.Issuer.ID, Custody: true}
		parentID, parent, err := r.consumerDeployment(ctx, c)
		if err != nil || parentID != id || deploymentplan.Map(parent["metadata"])["uid"] != uid {
			continue
		}
		if selected != nil {
			return bad("multiple-consumers")
		}
		c.ConsumerID, err = r.custodyConsumerID(ctx, namespace, c.Pod, container, source, entry.StatePath)
		if err != nil {
			return empty, "", err
		}
		selected = &c
	}
	if selected == nil {
		return bad("consumer-pod")
	}
	return selected, uid, nil
}

func manifestCRLIssuer(entry livePKICRLManifestEntry) environmentCreateRegisteredIssuer {
	return environmentCreateRegisteredIssuer{ID: entry.Issuer.ID, Environment: entry.Issuer.Environment, Domain: entry.Issuer.Domain, Status: entry.Issuer.Status, Certificate: entry.Issuer.Certificate, RootFingerprint: entry.Issuer.Fingerprint, Document: map[string]any{"certificate_fingerprint_sha256": entry.Issuer.Fingerprint}}
}

func (r *deploymentCheckRuntime) committedCRLState(namespace, environment, target, container string, entry livePKICRLManifestEntry) ([]byte, string, error) {
	if r == nil || r.environment != environment || r.custodyReader == nil {
		return nil, "", errors.New("remote CRL check requires its selected environment custody context")
	}
	if r.custodyError != nil {
		return nil, "", r.custodyError
	}
	type evidence struct {
		State    environmentCustodyCRLState `json:"state"`
		Consumer string                     `json:"consumer"`
	}
	// The invocation's frozen target and original workload are checked by the
	// native reader. Reuse that public observation for now/window validation;
	// each caller still independently validates its requested expiration cutoff.
	key, _ := json.Marshal([]string{"custody-crl", namespace, target, container, entry.StatePath, entry.Issuer.ID, entry.Issuer.Fingerprint, entry.Issuer.Environment, entry.Issuer.Domain, entry.Issuer.Status})
	raw, err := r.cached(string(key), func() ([]byte, error) {
		reader := r.custodyReader
		if r.devHealth != nil {
			reader = r.healthDiscoveryReader()
		}
		stage := "crl-other"
		switch target {
		case "account-manager", "certissuer", "mqtt-pki", "video-cloud-api-pki", "video-cloud-logingester":
			stage = "crl-" + target
		}
		ctx, end := r.devHealth.stage(r.ctx, stage)
		defer end()
		var state environmentCustodyCRLState
		var consumer string
		var err error
		if load := r.devHealth.crlReader(namespace, target, container, entry); load != nil {
			state, consumer, err = load(ctx)
		} else {
			state, consumer, err = reader.checkConsumerCRLUsing(ctx, namespace, target, container, entry, r.custodyReader)
		}
		if err != nil {
			var staged *custodyCRLStageError
			if !errors.As(err, &staged) {
				err = &custodyCRLStageError{stage: "consumer-discovery", cause: err}
			}
			return nil, err
		}
		return json.Marshal(evidence{State: state, Consumer: consumer})
	})
	if err != nil {
		return nil, "", err
	}
	var result evidence
	if decodeEnvironmentJSON(raw, &result) != nil || !environmentCreateConsumerID.MatchString(result.Consumer) {
		return nil, "", errors.New("committed CRL inspection returned invalid public evidence")
	}
	state, err := json.Marshal(result.State)
	return state, result.Consumer, err
}

func environmentHealthControllerImage(ctx context.Context, cfg deploymentConfig, read func(context.Context, string) (deploymentplan.Object, error)) (string, error) {
	bad := errors.New("selected controller image unavailable")
	stack := cfg.Values["CLOUD_STACK_NAME"]
	if stack == "" || read == nil {
		return "", bad
	}
	namespace := stack + "-video-cloud"
	object, err := read(ctx, "Deployment/"+namespace+"/pki-controller")
	meta := deploymentplan.Map(object["metadata"])
	if err != nil || object["kind"] != "Deployment" || meta["namespace"] != namespace || meta["name"] != "pki-controller" || deploymentplan.String(meta["uid"]) == "" || meta["deletionTimestamp"] != nil {
		return "", bad
	}
	image, found := "", false
	for _, value := range certIssuerObjectList(environmentPKIPod(object)["containers"]) {
		container := deploymentplan.Map(value)
		if container["name"] != "pki-controller" {
			continue
		}
		if found {
			return "", bad
		}
		found, image = true, deploymentplan.String(container["image"])
	}
	if !found || !immutableEnvironmentImage.MatchString(image) {
		return "", bad
	}
	return image, nil
}
