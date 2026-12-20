package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

type liveSecretList struct {
	Items []struct {
		Metadata struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"metadata"`
		Data map[string]string `json:"data"`
	} `json:"items"`
}

// verifyPKIMigrationDatabaseSecret is an opt-in gate for an offline PKI schema
// upgrade. Runtime controller credentials cannot replace the migration owner.
// Compare in memory so neither the Secret nor the canonical password is logged.
func verifyPKIMigrationDatabaseSecret(store secretStore) error {
	canonical, err := store.readRuntime("postgres")
	if err != nil || canonical == "" {
		return errors.New("cannot read canonical PostgreSQL migration credential")
	}
	kubeconfig := store.KubeconfigPath()
	if info, err := os.Stat(kubeconfig); err != nil || info.Size() == 0 {
		return errors.New("PKI migration requires the selected environment kubeconfig")
	}
	namespace := "video-cloud-" + store.Environment + "-video-cloud"
	out, err := secretCheckKubectl([]*deploymentCheckRuntime{store.checkRuntime}, false, "--kubeconfig", kubeconfig, "-n", namespace,
		"get", "secret", "pki-migration-database", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, fmt.Sprintf("PKI migration requires Kubernetes Secret %s/pki-migration-database:url", namespace))
	}
	var secret struct {
		Data map[string]string `json:"data"`
	}
	if json.Unmarshal(out, &secret) != nil {
		return errors.New("PKI migration database Secret has invalid metadata")
	}
	encoded := secret.Data["url"]
	value, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(value) == 0 {
		return errors.New("PKI migration database Secret has no usable url key")
	}
	if err := validatePKIMigrationDatabaseURL(string(value), store.Environment, canonical); err != nil {
		return err
	}
	return nil
}

func validatePKIMigrationDatabaseURL(raw, environment, password string) error {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return errors.New("PKI migration database Secret URL is invalid")
	}
	actualPassword, hasPassword := u.User.Password()
	expectedHost := "postgresql.video-cloud-" + environment + "-platform.svc.cluster.local"
	if u.Scheme != "postgres" || u.User.Username() != "postgres" || !hasPassword ||
		actualPassword != password || u.Hostname() != expectedHost || u.Port() != "5432" ||
		u.Path != "/video_cloud" || u.Query().Get("sslmode") != "disable" ||
		len(u.Query()) != 1 || u.Fragment != "" {
		return errors.New("PKI migration database Secret does not match the selected environment's migration owner, database or canonical credential")
	}
	return nil
}

// verifyProductPKIReadiness is an opt-in precondition for staging lifecycle
// acceptance. A listening controller and valid database credential do not
// prove that its pinned Device Root exists in the registry.
func verifyProductPKIReadiness(store secretStore) error {
	kubeconfig := store.KubeconfigPath()
	if info, err := os.Stat(kubeconfig); err != nil || info.Size() == 0 {
		return errors.New("Product PKI requires the selected environment kubeconfig")
	}
	namespace := "video-cloud-" + store.Environment + "-video-cloud"
	raw, err := secretCheckKubectl([]*deploymentCheckRuntime{store.checkRuntime}, false, "--kubeconfig", kubeconfig, "-n", namespace,
		"get", "deployment", "pki-controller", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, "Product PKI controller deployment is unavailable")
	}
	var deployment liveDeployment
	if json.Unmarshal(raw, &deployment) != nil {
		return errors.New("Product PKI controller deployment metadata is invalid")
	}
	rootID, fingerprint, err := productPKIRootPin(deployment, store.Environment)
	if err != nil {
		return err
	}
	platform := "video-cloud-" + store.Environment + "-platform"
	podsRaw, err := secretCheckKubectl([]*deploymentCheckRuntime{store.checkRuntime}, false, "--kubeconfig", kubeconfig, "-n", platform,
		"get", "pods", "-l", "app.kubernetes.io/name=postgresql", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, "Product PKI cannot read PostgreSQL Pod metadata")
	}
	var pods livePodList
	if json.Unmarshal(podsRaw, &pods) != nil || len(pods.Items) == 0 || pods.Items[0].Metadata.Name == "" {
		return errors.New("Product PKI requires an available PostgreSQL Pod")
	}
	query := "SELECT document FROM public.pki_issuers WHERE id='" + rootID + "'::uuid"
	row, err := secretCheckKubectl([]*deploymentCheckRuntime{store.checkRuntime}, false, "--kubeconfig", kubeconfig, "-n", platform,
		"exec", pods.Items[0].Metadata.Name, "--", "psql", "-U", "postgres", "-d",
		"video_cloud", "-At", "-c", query)
	if err != nil {
		return secretCheckFailure(err, "Product PKI Device Root registry query failed")
	}
	var issuer struct {
		Environment string `json:"environment"`
		Domain      string `json:"trust_domain"`
		Kind        string `json:"kind"`
		Status      string `json:"status"`
		Provider    string `json:"signer_provider"`
		Fingerprint string `json:"certificate_fingerprint_sha256"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(string(row))), &issuer) != nil ||
		issuer.Environment != store.Environment || issuer.Domain != "device" ||
		issuer.Kind != "root" || issuer.Status != "active" ||
		issuer.Provider != "openbao" || issuer.Fingerprint != fingerprint {
		return errors.New("Product PKI pinned Device Root is absent, inactive or mismatched in the registry")
	}
	return nil
}

func productPKIRootPin(deployment liveDeployment, environment string) (string, string, error) {
	if deployment.Metadata.Name != "pki-controller" {
		return "", "", errors.New("Product PKI controller deployment identity is invalid")
	}
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if container.Name != "pki-controller" {
			continue
		}
		settings := map[string]string{}
		for _, env := range container.Env {
			settings[env.Name] = strings.TrimSpace(env.Value)
		}
		id, fingerprint := settings["PKI_DEVICE_ROOT_ID"], settings["PKI_DEVICE_ROOT_SHA256"]
		if settings["PKI_ENVIRONMENT"] != environment ||
			!regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`).MatchString(id) ||
			len(fingerprint) != 64 {
			return "", "", errors.New("Product PKI controller has no complete environment-specific Device Root pin")
		}
		if _, err := hex.DecodeString(fingerprint); err != nil || strings.ToLower(fingerprint) != fingerprint {
			return "", "", errors.New("Product PKI Device Root fingerprint is invalid")
		}
		return id, fingerprint, nil
	}
	return "", "", errors.New("Product PKI controller container is unavailable")
}

type liveDeployment struct {
	Metadata struct {
		Name       string `json:"name"`
		Namespace  string `json:"namespace"`
		UID        string `json:"uid"`
		Generation int64  `json:"generation"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int32 `json:"replicas"`
		Template struct {
			Spec struct {
				ServiceAccountName string                  `json:"serviceAccountName"`
				SecurityContext    deploymentplan.Object   `json:"securityContext,omitempty"`
				InitContainers     []deploymentplan.Object `json:"initContainers,omitempty"`
				Containers         []struct {
					Name            string                `json:"name"`
					SecurityContext deploymentplan.Object `json:"securityContext,omitempty"`
					Env             []struct {
						Name      string `json:"name"`
						Value     string `json:"value"`
						ValueFrom any    `json:"valueFrom"`
					} `json:"env"`
					VolumeMounts []struct {
						Name        string `json:"name"`
						MountPath   string `json:"mountPath"`
						SubPath     string `json:"subPath"`
						SubPathExpr string `json:"subPathExpr"`
						ReadOnly    bool   `json:"readOnly"`
					} `json:"volumeMounts"`
				} `json:"containers"`
				Volumes []struct {
					Name   string `json:"name"`
					Secret struct {
						SecretName string `json:"secretName"`
					} `json:"secret"`
					ConfigMap struct {
						Name  string `json:"name"`
						Items []struct {
							Key  string `json:"key"`
							Path string `json:"path"`
						} `json:"items"`
					} `json:"configMap"`
					PersistentVolumeClaim any `json:"persistentVolumeClaim"`
					EmptyDir              any `json:"emptyDir"`
				} `json:"volumes"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		ObservedGeneration  int64 `json:"observedGeneration"`
		UpdatedReplicas     int32 `json:"updatedReplicas"`
		AvailableReplicas   int32 `json:"availableReplicas"`
		UnavailableReplicas int32 `json:"unavailableReplicas"`
	} `json:"status"`
}

type liveDeploymentList struct {
	Items []liveDeployment `json:"items"`
}

type livePodList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	} `json:"items"`
}

type liveDeploymentBootstrapSession struct {
	Caller       string    `json:"caller"`
	DeploymentID string    `json:"deployment_id"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type livePendingServiceClientIssuance struct {
	Caller    string    `json:"caller"`
	RequestID string    `json:"request_id"`
	CreatedAt time.Time `json:"created_at"`
}

type liveDeploymentBootstrapReport struct {
	Sessions               []liveDeploymentBootstrapSession   `json:"sessions"`
	PendingIssuances       []livePendingServiceClientIssuance `json:"pending_issuances"`
	PendingCount           int                                `json:"pending_count"`
	ActiveCallerIndex      bool                               `json:"active_caller_index"`
	LegacyCallerConstraint bool                               `json:"legacy_caller_constraint"`
}

func verifyRuntimeSecretPairs(store secretStore, secrets liveSecretList, now time.Time) []string {
	stack := "video-cloud-" + store.Environment
	var failures []string
	var activeSecrets, activeClients map[string]bool
	var referenceErr error
	referencesLoaded := false
	loadReferences := func() {
		if referencesLoaded {
			return
		}
		referencesLoaded = true
		activeSecrets, activeClients, referenceErr = liveRuntimeSecretReferences(store)
		if referenceErr != nil {
			failures = append(failures, referenceErr.Error())
		}
	}
	for _, secret := range secrets.Items {
		if secret.Metadata.Namespace != stack && !strings.HasPrefix(secret.Metadata.Namespace, stack+"-") {
			continue
		}
		label := secret.Metadata.Namespace + "/" + secret.Metadata.Name
		if err := verifyLiveAccountManagerEnvironment(store.Environment, secret.Metadata.Namespace, secret.Metadata.Name, secret.Data); err != nil {
			failures = append(failures, err.Error())
		}
		for _, pair := range [][2]string{{"tls.crt", "tls.key"}, {"client.crt", "client.key"}, {"cert.pem", "key.pem"}} {
			certEncoded, certOK := secret.Data[pair[0]]
			keyEncoded, keyOK := secret.Data[pair[1]]
			if !certOK && !keyOK {
				continue
			}
			if pair[0] == "client.crt" && store.checkRuntime.managedRegistrationScope() && strings.HasSuffix(secret.Metadata.Name, "-platform-identity") {
				loadReferences()
				if referenceErr == nil && store.checkRuntime.unusedRegistrationMirror("Secret/"+label, activeClients) {
					continue
				}
			}
			if !certOK || !keyOK {
				failures = append(failures, fmt.Sprintf("%s has incomplete %s/%s pair", label, pair[0], pair[1]))
				continue
			}
			certPEM, certErr := base64.StdEncoding.DecodeString(certEncoded)
			keyPEM, keyErr := base64.StdEncoding.DecodeString(keyEncoded)
			identity, pairErr := tls.X509KeyPair(certPEM, keyPEM)
			if certErr != nil || keyErr != nil || pairErr != nil || len(identity.Certificate) == 0 {
				failures = append(failures, fmt.Sprintf("%s has an invalid or mismatched %s/%s pair", label, pair[0], pair[1]))
				continue
			}
			leaf, parseErr := x509.ParseCertificate(identity.Certificate[0])
			if parseErr != nil {
				failures = append(failures, fmt.Sprintf("%s %s is not currently valid", label, pair[0]))
				continue
			}
			if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
				loadReferences()
				if referenceErr != nil || activeSecrets["Secret/"+label] {
					failures = append(failures, fmt.Sprintf("%s %s is not currently valid", label, pair[0]))
				}
			}
		}
	}
	return failures
}

// verifySecretStoreK8SRuntime is a read-only live check. It validates every
// in-scope certificate/key pair, excluding proven unused registration copies, and makes
// PKI-backed workload readiness part of health verification. Preflight instead
// verifies reviewed original owners and records workload health as pending;
// availability cannot prove a PVC-backed identity's validity. Adopted CRL
// consumers must retain current acknowledged evidence
// whose expiration also covers the requested certificate validity cutoff.
func verifySecretStoreK8SRuntime(store secretStore, now time.Time) error {
	if err := verifySelectedStackMetadata(store); err != nil {
		return err
	}
	kubeconfig := store.KubeconfigPath()
	if store.checkRuntime == nil || store.checkRuntime.frozenBackend == nil {
		if _, err := os.Stat(kubeconfig); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
	}
	stack := "video-cloud-" + store.Environment
	secretRaw, err := secretCheckKubectl([]*deploymentCheckRuntime{store.checkRuntime}, false, "--kubeconfig", kubeconfig, "get", "secrets", "--all-namespaces", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, "cannot read live Kubernetes Secret metadata")
	}
	var secrets liveSecretList
	if json.Unmarshal(secretRaw, &secrets) != nil {
		return errors.New("live Kubernetes Secret metadata is invalid")
	}
	// Publish the validated discovery snapshot before any reader starts.
	// Secret mirror exemptions still await the original custody proof, but
	// public readers do not depend on that decision.
	var failures []string
	rt := store.checkRuntime
	concurrent := rt != nil && rt.devHealth != nil
	if concurrent && rt.managedRegistrationScope() {
		inventoryCtx, end := rt.devHealth.stage(rt.ctx, "credential-inventory")
		reader := store
		if rt.frozenBackend != nil {
			reader.checkRuntime = newFrozenDeploymentCheckRuntime(inventoryCtx, rt.environment, *rt.frozenBackend)
		}
		items, err := runtimeCredentialInventory(reader)
		end()
		if err != nil {
			return err
		}
		rt.devHealth.inventory = items
	}
	if !concurrent {
		failures = verifyRuntimeSecretPairs(store, secrets, now)
	}
	var registryBlocker *deploymentplan.Blocker

	checkAccount := func() {
		accountNamespace := stack + "-account-manager"
		accountRaw, err := secretCheckKubectl([]*deploymentCheckRuntime{store.checkRuntime}, false, "--kubeconfig", kubeconfig, "-n", accountNamespace, "get", "deployments", "-o", "json")
		if err != nil {
			failures = append(failures, secretCheckFailure(err, "cannot read live Account Manager deployment status").Error())
		} else {
			var deployments liveDeploymentList
			if json.Unmarshal(accountRaw, &deployments) != nil {
				failures = append(failures, "live Account Manager deployment metadata is invalid")
			} else {
				checkRegistration := func() error { return verifyAccountRegistrationPublicCRLRuntime(store, now, deployments) }
				if !concurrent {
					if err := checkRegistration(); err != nil {
						failures = append(failures, err.Error())
					}
				}
				if err := verifyAccountManagerPKIConfiguration(deployments); err != nil {
					failures = append(failures, err.Error())
				}
				if err := verifyMountedPKICRLManifestsAt(kubeconfig, accountNamespace, store.Environment, deployments, "account-manager", now, store.checkRuntime); err != nil {
					failures = append(failures, err.Error())
				}
				if rt := store.checkRuntime; rt != nil && rt.devHealth != nil {
					// The public listener and mounted manifests share in-flight reads.
					// Register all mounted paths before the listener can request one.
					rt.devHealth.submit(rt.ctx, checkRegistration)
				}
			}
		}
	}
	if concurrent {
		checkAccount()
	}
	namespace := stack + "-video-cloud"
	serviceClientController, serviceClientRegistryConfigured := false, false
	deploymentRaw, err := secretCheckKubectl([]*deploymentCheckRuntime{store.checkRuntime}, false, "--kubeconfig", kubeconfig, "-n", namespace, "get", "deployments", "-o", "json")
	if err != nil {
		failures = append(failures, secretCheckFailure(err, "cannot read live Video Cloud deployment status").Error())
	} else {
		var deployments liveDeploymentList
		if json.Unmarshal(deploymentRaw, &deployments) != nil {
			failures = append(failures, "live Video Cloud deployment metadata is invalid")
		} else {
			serviceClientController, serviceClientRegistryConfigured = serviceClientRegistryInputs(deployments)
			if err := verifyCertIssuerPublicIngress(kubeconfig, stack, deployments, store.checkRuntime); err != nil {
				failures = append(failures, err.Error())
			}
			if err := verifyCertIssuerBootstrapConfiguration(kubeconfig, namespace, deployments, store.checkRuntime); err != nil {
				failures = append(failures, err.Error())
			}
			if err := verifyMountedPKICRLManifestsAt(kubeconfig, namespace, store.Environment, deployments, "certissuer", now, store.checkRuntime); err != nil {
				failures = append(failures, err.Error())
			}
			if err := verifyAutomaticDeviceTrustConsumers(store.Environment, kubeconfig, namespace, deployments, now, store.checkRuntime); err != nil {
				failures = append(failures, err.Error())
			}
			if err := verifyLiveRootPolicyReferences(kubeconfig, stack+"-platform", store.Environment, deployments, store.checkRuntime); err != nil {
				failures = append(failures, err.Error())
			}
			if err := verifyCertIssuerStaticServingChain(namespace, secrets, deployments, now); err != nil {
				failures = append(failures, err.Error())
			}
			for _, deployment := range deployments.Items {
				if !deploymentUsesPKI(deployment) {
					continue
				}
				desired := int32(1)
				if deployment.Spec.Replicas != nil {
					desired = *deployment.Spec.Replicas
				}
				if desired == 0 {
					continue
				}
				if err := store.checkRuntime.checkPKIWorkloadPhase(namespace, deployment); err != nil {
					failures = append(failures, err.Error())
				}
			}
			if serviceClientController {
				if serviceClientRegistryConfigured {
					if err := verifyLiveServiceClientRegistryAt(kubeconfig, namespace, deployments, now, store.checkRuntime); err != nil {
						var blocker *deploymentplan.Blocker
						if errors.As(err, &blocker) && (blocker.ID == "deployment.pki.clock" || blocker.ID == "deployment.pki.registry.stale") {
							registryBlocker = blocker
						} else {
							failures = append(failures, err.Error())
						}
					}
				} else if err := verifyUnadoptedServiceClientRegistry(kubeconfig, stack+"-platform", now, store.checkRuntime); err != nil {
					failures = append(failures, err.Error())
				}
			}
		}
	}
	if !concurrent {
		checkAccount()
	}
	if serviceClientController && serviceClientRegistryConfigured {
		if err := verifyLiveDeploymentBootstrapSessions(kubeconfig, stack+"-platform", now, store.checkRuntime); err != nil {
			failures = append(failures, err.Error())
		}
	}
	if rt := store.checkRuntime; rt != nil && rt.devHealth != nil {
		h := rt.devHealth
		_, end := h.stage(rt.ctx, "secret-pairs")
		failures = append(failures, verifyRuntimeSecretPairs(store, secrets, now)...)
		end()
		_, end = h.stage(rt.ctx, "reader-drain")
		failures = append(failures, h.finish()...)
		end()
		if h.jobs != nil {
			if len(failures) == 0 && rt.ctx.Err() == nil {
				if err := h.verifyACKs(rt, kubeconfig); err != nil {
					failures = append(failures, err.Error())
				}
			}
			if err := h.closeJobs(rt.ctx); err != nil {
				failures = append(failures, "PKI inspection helper cleanup failed")
			}
		}
		if rt.ctx.Err() != nil {
			code := "CHECK_TIMEOUT"
			if errors.Is(rt.ctx.Err(), context.Canceled) {
				code = "CHECK_CANCELLED"
			}
			failures = append(failures, "PKI health inspection stopped at the overall check deadline or cancellation ["+code+"]")
		}
	}
	if len(failures) == 0 {
		if registryBlocker != nil {
			return registryBlocker
		}
		return nil
	}
	sort.Strings(failures)
	summary := secretCheckSummary(fmt.Sprintf("live Kubernetes secret validation failed: %s", strings.Join(failures, "; ")))
	if registryBlocker != nil {
		return errors.Join(registryBlocker, summary)
	}
	return summary
}

// Product CA creation waits for receipts from these workloads. If either
// automatic trust consumer is disabled, a new Product remains pending forever.
func verifyAutomaticDeviceTrustConsumers(environment, kubeconfig, namespace string, deployments liveDeploymentList, now time.Time, runtimes ...*deploymentCheckRuntime) error {
	settings := map[string]map[string]string{}
	for _, deployment := range deployments.Items {
		for _, container := range deployment.Spec.Template.Spec.Containers {
			key := deployment.Metadata.Name + "/" + container.Name
			settings[key] = map[string]string{}
			for _, env := range container.Env {
				settings[key][env.Name] = strings.TrimSpace(env.Value)
			}
		}
	}
	controller := settings["pki-controller/pki-controller"]
	if controller == nil {
		return nil
	}
	if controller["PKI_FIXED_DEVICE_ROOT_TRUST"] != "" || controller["PKI_DEV_FIXED_DEVICE_ROOT_TRUST"] != "" {
		if settings["video-cloud-api-pki/app"]["VIDEO_CLOUD_AUTH_DEVICE_AUTOMATIC_STATE_DIR"] != "" {
			return verifyManagedDeviceTrustConsumers(environment, kubeconfig, namespace, deployments, settings, now, runtimes...)
		}
		return verifyFixedDeviceRootTrust(environment, kubeconfig, namespace, deployments, settings, now, runtimes...)
	}
	consumers := firstNonEmpty(controller["PKI_REQUIRED_BUNDLE_CONSUMERS_DEVICE"], controller["PKI_REQUIRED_CONSUMERS_DEVICE"])
	if consumers == "" {
		if controller["PKI_DEVICE_ROOT_ID"] != "" || controller["PKI_DEVICE_ROOT_SHA256"] != "" {
			return errors.New("Product PKI controller has no Device trust consumers")
		}
		return nil
	}
	var missing []string
	for _, consumer := range strings.Split(consumers, ",") {
		switch strings.TrimSpace(consumer) {
		case "video-cloud-api":
			api := settings["video-cloud-api-pki/app"]
			if api["VIDEO_CLOUD_AUTH_DEVICE_AUTOMATIC_STATE_DIR"] == "" || api["VIDEO_CLOUD_AUTH_PRODUCT_PKI_REQUIRE_CRLS"] != "true" {
				missing = append(missing, "video-cloud-api-pki automatic Device trust and Product CRL enforcement")
			}
		case "pkibroker":
			broker := settings["mqtt-pki/pkibroker"]
			if broker["PKI_BROKER_DEVICE_AUTOMATIC_STATE_DIR"] == "" || broker["PKI_BROKER_REQUIRE_CRLS"] != "true" || broker["PKI_BROKER_DEVICE_BUNDLE_ACK_ENABLED"] != "true" {
				missing = append(missing, "mqtt-pki/pkibroker automatic Device trust and CRL enforcement")
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("Product PKI cannot activate new issuers: required bundle consumers are not configured: %s", strings.Join(missing, "; "))
	}
	return nil
}

// Fixed trust is valid only when both consumers use the same fixed Root
// as the controller and registry status enforcement remains enabled.
func verifyFixedDeviceRootTrust(environment, kubeconfig, namespace string, deployments liveDeploymentList, settings map[string]map[string]string, now time.Time, runtimes ...*deploymentCheckRuntime) error {
	controller := settings["pki-controller/pki-controller"]
	fixed, legacy := controller["PKI_FIXED_DEVICE_ROOT_TRUST"], controller["PKI_DEV_FIXED_DEVICE_ROOT_TRUST"]
	if (environment != "dev" && environment != "staging") || controller["PKI_ENVIRONMENT"] != environment || (fixed != "true" && legacy != "true") || (fixed != "" && legacy != "") || (legacy != "" && environment != "dev") || controller["PKI_DEVICE_ROOT_ID"] == "" || len(controller["PKI_DEVICE_ROOT_SHA256"]) != 64 {
		return errors.New("fixed Device Root trust requires a matching non-production controller and its Root ID/fingerprint pin")
	}
	api := settings["video-cloud-api-pki/app"]
	if api["VIDEO_CLOUD_AUTH_PRODUCT_PKI_ENABLED"] != "true" || api["VIDEO_CLOUD_AUTH_MTLS_REQUIRED"] != "true" || api["VIDEO_CLOUD_AUTH_DISABLE_ACL"] == "true" || api["VIDEO_CLOUD_AUTH_TRUSTED_CLIENT_CERT_HEADERS"] == "true" || api["VIDEO_CLOUD_AUTH_PRODUCT_PKI_REQUIRE_CRLS"] != "false" || api["VIDEO_CLOUD_AUTH_DEVICE_AUTOMATIC_STATE_DIR"] != "" || api["VIDEO_CLOUD_AUTH_DEVICE_ROOT_TRUST_STATE"] != "" || api["VIDEO_CLOUD_AUTH_DEVICE_CA_CRL"] != "" || api["VIDEO_CLOUD_AUTH_DEVICE_CA_OCSP_URL"] != "" || api["VIDEO_CLOUD_AUTH_DEVICE_REVOCATION"] != "" || api["VIDEO_CLOUD_AUTH_DEVICE_CA_CERT"] == "" {
		return errors.New("fixed Device Root trust requires API direct mTLS, Product PKI, static Root and registry enforcement without CRL consumers")
	}
	broker := settings["mqtt-pki/pkibroker"]
	if broker["PKI_ENVIRONMENT"] != environment || broker["PKI_BROKER_REQUIRE_CRLS"] != "false" || broker["PKI_BROKER_DEVICE_AUTOMATIC_STATE_DIR"] != "" || broker["PKI_BROKER_DEVICE_CRL_MANIFEST"] != "" || broker["PKI_BROKER_DEVICE_BUNDLE_ACK_ENABLED"] == "true" {
		return errors.New("fixed Device Root trust requires broker registry enforcement without dynamic Device trust or CRLs")
	}
	for _, target := range []struct{ deployment, container, path string }{
		{"video-cloud-api-pki", "app", api["VIDEO_CLOUD_AUTH_DEVICE_CA_CERT"]},
		{"mqtt-pki", "pkibroker", "/run/pki-device/roots.pem"},
	} {
		if err := verifyMountedDeviceRoot(kubeconfig, namespace, deployments, target.deployment, target.container, target.path, controller["PKI_DEVICE_ROOT_SHA256"], now, runtimes...); err != nil {
			return err
		}
	}
	return nil
}

func verifyMountedDeviceRoot(kubeconfig, namespace string, deployments liveDeploymentList, deploymentName, containerName, path, fingerprint string, now time.Time, runtimes ...*deploymentCheckRuntime) error {
	for _, deployment := range deployments.Items {
		if deployment.Metadata.Name != deploymentName {
			continue
		}
		for _, container := range deployment.Spec.Template.Spec.Containers {
			if container.Name != containerName {
				continue
			}
			for _, mount := range container.VolumeMounts {
				if !strings.HasPrefix(path, mount.MountPath+"/") {
					continue
				}
				key := strings.TrimPrefix(path, mount.MountPath+"/")
				for _, volume := range deployment.Spec.Template.Spec.Volumes {
					if volume.Name == mount.Name && volume.ConfigMap.Name != "" {
						raw, err := secretCheckKubectl(runtimes, false, "--kubeconfig", kubeconfig, "-n", namespace, "get", "configmap", volume.ConfigMap.Name, "-o", "json")
						if err != nil {
							return secretCheckFailure(err, fmt.Sprintf("%s fixed Device Root ConfigMap is unreadable", deploymentName))
						}
						var config struct {
							Data map[string]string `json:"data"`
						}
						if json.Unmarshal(raw, &config) != nil {
							return fmt.Errorf("%s fixed Device Root ConfigMap is invalid", deploymentName)
						}
						block, rest := pem.Decode([]byte(config.Data[key]))
						if block == nil || block.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 {
							return fmt.Errorf("%s must pin exactly one Device Root", deploymentName)
						}
						cert, err := x509.ParseCertificate(block.Bytes)
						if err != nil || !cert.IsCA || cert.CheckSignatureFrom(cert) != nil || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
							return fmt.Errorf("%s fixed Device Root is invalid or expired", deploymentName)
						}
						digest := sha256.Sum256(cert.Raw)
						if hex.EncodeToString(digest[:]) != fingerprint {
							return fmt.Errorf("%s fixed Device Root differs from controller pin", deploymentName)
						}
						return nil
					}
				}
			}
		}
	}
	return fmt.Errorf("%s fixed Device Root is not mounted at %s", deploymentName, path)
}

func verifyLiveAccountManagerEnvironment(environment, namespace, name string, data map[string]string) error {
	if namespace != "video-cloud-"+environment+"-account-manager" || name != "account-manager-runtime" {
		return nil
	}
	encoded, ok := data["ACCOUNT_MANAGER_ENV"]
	if !ok {
		return errors.New("Account Manager runtime Secret is missing ACCOUNT_MANAGER_ENV")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || strings.TrimSpace(string(raw)) != environment {
		return fmt.Errorf("Account Manager runtime Secret ACCOUNT_MANAGER_ENV does not match selected %s environment", environment)
	}
	return nil
}

func verifySelectedStackMetadata(store secretStore) error {
	path := filepath.Join(store.Root, "env", "stack.env")
	values, err := readEnvFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return secretCheckFailure(err, "selected environment stack metadata cannot be read")
	}
	expected := "video-cloud-" + store.Environment
	if values["CLOUD_ENV_NAME"] != store.Environment || values["CLOUD_STACK_NAME"] != expected {
		return fmt.Errorf("selected %s environment metadata points to CLOUD_ENV_NAME=%q CLOUD_STACK_NAME=%q; run sync-env for the selected environment before E2E or deployment", store.Environment, values["CLOUD_ENV_NAME"], values["CLOUD_STACK_NAME"])
	}
	for _, key := range []string{"CERTIFICATE_APP_CSR_KEY_ALGORITHMS", "CERTIFICATE_DEVICE_CSR_KEY_ALGORITHMS"} {
		if _, err := deploymentCertificateAlgorithms(key, values[key]); err != nil {
			return fmt.Errorf("selected %s environment has invalid %s: %w", store.Environment, key, err)
		}
	}
	return nil
}

// Dynamic root consumers need a registered, eligible anchor and complete removal
// history for its scope. An active Root can have an empty version-zero policy;
// pki_root_distrust contains removed Roots, not every usable policy anchor.
func verifyLiveRootPolicyReferences(kubeconfig, platformNamespace, environment string, deployments liveDeploymentList, runtimes ...*deploymentCheckRuntime) error {
	fields := [][3]string{
		{"VIDEO_CLOUD_ACCOUNT_MANAGER_SERVICE_ROOT_ID", "VIDEO_CLOUD_ACCOUNT_MANAGER_SERVICE_ROOT_STATE", "service"},
		{"VIDEO_CLOUD_ACCOUNT_MANAGER_RENEWAL_SERVICE_ROOT_ID", "VIDEO_CLOUD_ACCOUNT_MANAGER_RENEWAL_SERVICE_ROOT_STATE", "service"},
		{"VIDEO_CLOUD_LOG_INGESTER_MQTT_IDENTITY_SERVICE_ROOT_ID", "VIDEO_CLOUD_LOG_INGESTER_MQTT_IDENTITY_SERVICE_ROOT_STATE", "service"},
		{"VIDEO_CLOUD_LOG_INGESTER_MQTT_IDENTITY_RENEWAL_SERVICE_ROOT_ID", "VIDEO_CLOUD_LOG_INGESTER_MQTT_IDENTITY_RENEWAL_SERVICE_ROOT_STATE", "service"},
		{"VIDEO_CLOUD_MQTT_ROOT_ID", "VIDEO_CLOUD_MQTT_ROOT_STATE", "mqtt"},
		{"VIDEO_CLOUD_AUTH_DEVICE_ROOT_TRUST_ROOT_ID", "VIDEO_CLOUD_AUTH_DEVICE_ROOT_TRUST_STATE", "device"},
		{"VIDEO_CLOUD_AUTH_APP_ROOT_TRUST_ROOT_ID", "VIDEO_CLOUD_AUTH_APP_ROOT_TRUST_STATE", "app"},
		{"PKI_BROKER_DEVICE_ROOT_ID", "PKI_BROKER_DEVICE_ROOT_STATE", "device"},
		{"PKI_BROKER_APP_ROOT_ID", "PKI_BROKER_APP_ROOT_STATE", "app"},
		{"FACTORY_ENROLL_CERT_ISSUER_SERVICE_ROOT_ID", "FACTORY_ENROLL_CERT_ISSUER_SERVICE_ROOT_STATE", "service"},
		{"FACTORY_ENROLL_ACCOUNT_MANAGER_SERVICE_ROOT_ID", "FACTORY_ENROLL_ACCOUNT_MANAGER_SERVICE_ROOT_STATE", "service"},
		{"PKI_TURN_APP_ROOT_ID", "PKI_TURN_APP_ROOT_STATE", "app"},
	}
	references := map[string][]string{}
	domains := map[string]string{}
	canonicalUUID := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	for _, deployment := range deployments.Items {
		for _, container := range deployment.Spec.Template.Spec.Containers {
			settings := map[string]string{}
			for _, env := range container.Env {
				settings[env.Name] = strings.TrimSpace(env.Value)
			}
			for _, field := range fields {
				id, state := settings[field[0]], settings[field[1]]
				if id == "" && state == "" {
					continue
				}
				label := deployment.Metadata.Name + "/" + container.Name + " " + field[0]
				if id == "" || state == "" || !canonicalUUID.MatchString(id) {
					return fmt.Errorf("dynamic root policy reference is incomplete: %s", label)
				}
				if domain := domains[id]; domain != "" && domain != field[2] {
					return fmt.Errorf("dynamic root policy reference crosses trust domains: %s", label)
				}
				domains[id] = field[2]
				references[id] = append(references[id], label)
			}
		}
	}
	if len(references) == 0 {
		return nil
	}
	ids := make([]string, 0, len(references))
	for id := range references {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	podsRaw, err := secretCheckKubectl(runtimes, false, "--kubeconfig", kubeconfig, "-n", platformNamespace, "get", "pods", "-l", "app.kubernetes.io/name=postgresql", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, "cannot read PostgreSQL Pod metadata for root policy verification")
	}
	var pods livePodList
	if json.Unmarshal(podsRaw, &pods) != nil || len(pods.Items) == 0 || pods.Items[0].Metadata.Name == "" {
		return errors.New("PostgreSQL Pod is unavailable for root policy verification")
	}
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = "'" + id + "'"
	}
	// One SELECT keeps the anchor and all historical removals in one DB snapshot.
	// Match Store.GetRootDistrust: ready/active/retiring anchors do not need their
	// own removal row; revoked/compromised anchors must have been published.
	query := `SELECT COALESCE(json_agg(json_build_object(
'issuer_id',i.id,'environment',i.environment,'domain',i.domain,'kind',i.kind,'status',i.status,
'document_matches',i.document->>'issuer_id'=i.id::text AND i.document->>'environment'=i.environment AND i.document->>'trust_domain'=i.domain AND i.document->>'kind'=i.kind AND i.document->>'status'=i.status,
'published',EXISTS(SELECT 1 FROM public.pki_root_distrust d WHERE d.issuer_id=i.id AND d.environment=i.environment AND d.domain=i.domain),
'policy_complete',NOT EXISTS(SELECT 1 FROM public.pki_issuers removed WHERE removed.environment=i.environment AND removed.domain=i.domain AND removed.kind='root' AND removed.status IN ('revoked','compromised') AND NOT EXISTS(SELECT 1 FROM public.pki_root_distrust d WHERE d.issuer_id=removed.id AND d.environment=removed.environment AND d.domain=removed.domain))
) ORDER BY i.id),'[]'::json) FROM public.pki_issuers i WHERE i.id::text IN (` + strings.Join(quoted, ",") + `)`
	output, commandErr := secretCheckKubectl(runtimes, true, "--kubeconfig", kubeconfig, "-n", platformNamespace, "exec", pods.Items[0].Metadata.Name, "--", "psql", "-U", "postgres", "-d", "video_cloud", "-At", "-c", query)
	var roots []struct {
		ID              string `json:"issuer_id"`
		Environment     string `json:"environment"`
		Domain          string `json:"domain"`
		Kind            string `json:"kind"`
		Status          string `json:"status"`
		DocumentMatches bool   `json:"document_matches"`
		Published       bool   `json:"published"`
		PolicyComplete  bool   `json:"policy_complete"`
	}
	if commandErr != nil || json.Unmarshal([]byte(strings.TrimSpace(string(output))), &roots) != nil {
		return secretCheckFailure(commandErr, "dynamic root policy verification did not return valid database metadata")
	}
	found := map[string]bool{}
	seen := map[string]bool{}
	for _, root := range roots {
		if _, expected := references[root.ID]; !expected || seen[root.ID] {
			return errors.New("dynamic root policy verification returned unexpected or duplicate anchors")
		}
		seen[root.ID] = true
		eligible := root.Status == "ready" || root.Status == "active" || root.Status == "retiring" || ((root.Status == "revoked" || root.Status == "compromised") && root.Published)
		found[root.ID] = root.Environment == environment && root.Domain == domains[root.ID] && root.Kind == "root" && root.DocumentMatches && root.PolicyComplete && eligible
	}
	var missing []string
	for _, id := range ids {
		if !found[id] {
			missing = append(missing, strings.Join(references[id], ", ")+" references root "+id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("dynamic root policy anchor is unavailable or inconsistent in the PKI registry: %s", strings.Join(missing, "; "))
	}
	return nil
}

// The Service bundle is the current admission path. An older sidecar with
// optional CRL/root consumers enabled can be Ready while its local signing
// socket still returns 503, so inspect that configuration before rollout.
func verifyAccountManagerPKIConfiguration(deployments liveDeploymentList) error {
	for _, deployment := range deployments.Items {
		if deployment.Metadata.Name != "account-manager" {
			continue
		}
		var appSocket, managementSocket string
		var unsupported []string
		for _, container := range deployment.Spec.Template.Spec.Containers {
			for _, env := range container.Env {
				if container.Name == "app" && env.Name == "APP_CERT_ISSUER_SOCKET" {
					appSocket = env.Value
				}
				if container.Name != "pkimanagement" {
					continue
				}
				if env.Name == "PKI_MANAGEMENT_SOCKET" {
					managementSocket = env.Value
				}
				accountClient := strings.HasPrefix(env.Name, "PKI_MANAGEMENT_ACCOUNT_SERVICE_CLIENT_")
				serviceOrigin := strings.HasPrefix(env.Name, "PKI_MANAGEMENT_ISSUER_") || strings.HasPrefix(env.Name, "PKI_MANAGEMENT_CONTROLLER_")
				approvedCRL := env.Name == "PKI_MANAGEMENT_ACCOUNT_SERVICE_CLIENT_SERVER_CRL_MANIFEST" || serviceOrigin && (strings.HasSuffix(env.Name, "_SERVER_CRL_MANIFEST") || strings.HasSuffix(env.Name, "_PKI_CONTROLLER_URL") || strings.HasSuffix(env.Name, "_MANAGEMENT_CA"))
				if !approvedCRL && (accountClient || serviceOrigin) && (strings.Contains(env.Name, "_CRL_MANIFEST") || strings.Contains(env.Name, "_SERVICE_ROOT_") || serviceOrigin && (strings.HasSuffix(env.Name, "_PKI_CONTROLLER_URL") || strings.HasSuffix(env.Name, "_MANAGEMENT_CA"))) && strings.TrimSpace(env.Value) != "" {
					unsupported = append(unsupported, env.Name)
				}
			}
		}
		if len(unsupported) > 0 {
			sort.Strings(unsupported)
			return fmt.Errorf("Account Manager sidecar enables CRL/root-consumer settings before that deployment contract exists: %s", strings.Join(unsupported, ","))
		}
		if appSocket != "" && (managementSocket == "" || appSocket != managementSocket) {
			return errors.New("Account Manager app and PKI sidecar use different managed socket paths")
		}
		if err := verifyManagedAccountOrigins(deployment); err != nil {
			return err
		}
	}
	return nil
}

func verifyCertIssuerBootstrapConfiguration(kubeconfig, namespace string, deployments liveDeploymentList, runtimes ...*deploymentCheckRuntime) error {
	var certissuer *liveDeployment
	for i := range deployments.Items {
		if deployments.Items[i].Metadata.Name == "certissuer" {
			certissuer = &deployments.Items[i]
			break
		}
	}
	if certissuer == nil {
		return nil
	}
	settings := map[string]string{}
	for _, container := range certissuer.Spec.Template.Spec.Containers {
		for _, item := range container.Env {
			settings[item.Name] = item.Value
		}
	}
	unsupported := []string{
		"CERT_ISSUER_SERVICE_CLIENT_SERVICE_ROOT_STATE",
		"CERT_ISSUER_SERVICE_CLIENT_SERVICE_ROOTS",
		"CERT_ISSUER_SERVICE_CLIENT_SERVICE_ROOT_ID",
		"OPENBAO_SERVER_ROOT_STATE",
		"OPENBAO_SERVER_ROOTS",
		"OPENBAO_SERVER_ROOT_ID",
	}
	var enabled []string
	for _, name := range unsupported {
		if strings.TrimSpace(settings[name]) != "" {
			enabled = append(enabled, name)
		}
	}
	if len(enabled) > 0 {
		return fmt.Errorf("certissuer enables CRL/root-consumer settings before that deployment contract exists: %s", strings.Join(enabled, ","))
	}
	caller := strings.TrimSpace(settings["CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_CALLER"])
	if caller == "" {
		return nil
	}
	subject := strings.TrimSpace(settings["CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_SUBJECT"])
	sessionID := strings.TrimSpace(settings["PKI_BOOTSTRAP_SESSION_ID"])
	if subject != caller || settings["CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_CA"] == "" || settings["CERT_ISSUER_SERVICE_CLIENT_IDENTITY_BOOTSTRAP_CERT"] == "" || settings["CERT_ISSUER_SERVICE_CLIENT_IDENTITY_BOOTSTRAP_KEY"] == "" || sessionID == "" {
		return errors.New("certissuer bootstrap caller requires matching subject, CA, client cert/key and session id")
	}
	if strings.TrimSpace(settings["CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_SESSION_ID"]) != sessionID {
		return errors.New("certissuer bootstrap handler and managed client must use the same session id")
	}
	renewal, err := url.Parse(strings.TrimSpace(settings["CERT_ISSUER_HOST_RENEWAL_URL"]))
	if err != nil || renewal.Scheme != "https" || !isLoopbackHost(renewal.Hostname()) {
		return errors.New("certissuer first-trust renewal URL must use loopback so Pod readiness cannot block self-enrollment")
	}
	if pattern := strings.TrimSpace(settings["CERT_ISSUER_SERVICE_CLIENT_PROVISIONER_CN_PATTERN"]); pattern != "" {
		if _, err := regexp.Compile(pattern); err != nil {
			return errors.New("certissuer service-client provisioner pattern is invalid")
		}
	}
	policyRaw, err := secretCheckKubectl(runtimes, false, "--kubeconfig", kubeconfig, "-n", namespace, "get", "networkpolicies", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, "cannot read NetworkPolicy metadata for certissuer bootstrap verification")
	}
	var policies struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Ingress []struct {
					From []struct {
						PodSelector struct {
							MatchLabels map[string]string `json:"matchLabels"`
						} `json:"podSelector"`
					} `json:"from"`
				} `json:"ingress"`
			} `json:"spec"`
		} `json:"items"`
	}
	if json.Unmarshal(policyRaw, &policies) != nil {
		return errors.New("NetworkPolicy metadata for certissuer bootstrap is invalid")
	}
	for _, policy := range policies.Items {
		for _, ingress := range policy.Spec.Ingress {
			for _, from := range ingress.From {
				if from.PodSelector.MatchLabels["rtk.realtek.com/pki-bootstrap"] == "true" {
					return nil
				}
			}
		}
	}
	return errors.New("NetworkPolicy does not admit the labeled certissuer bootstrap Job")
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(strings.TrimSpace(host), "localhost") {
		return true
	}
	address := net.ParseIP(strings.TrimSpace(host))
	return address != nil && address.IsLoopback()
}

// verifyCertIssuerStaticServingChain catches a bootstrap dead end before a
// rollout starts. A CertIssuer that has not switched to managed host identity
// must ship the issuer chain for its static TLS leaf in the mounted Secret.
func verifyCertIssuerStaticServingChain(namespace string, secrets liveSecretList, deployments liveDeploymentList, now time.Time) error {
	var certissuer *liveDeployment
	for i := range deployments.Items {
		if deployments.Items[i].Metadata.Name == "certissuer" {
			certissuer = &deployments.Items[i]
			break
		}
	}
	if certissuer == nil {
		return nil
	}
	settings := map[string]string{}
	var mounts map[string]string
	for _, container := range certissuer.Spec.Template.Spec.Containers {
		for _, item := range container.Env {
			settings[item.Name] = strings.TrimSpace(item.Value)
		}
		if settings["CERT_ISSUER_SERVER_CERT"] != "" {
			mounts = map[string]string{}
			for _, mount := range container.VolumeMounts {
				mounts[mount.Name] = filepath.Clean(mount.MountPath)
			}
		}
	}
	if settings["CERT_ISSUER_HOST_IDENTITY_STATE"] != "" {
		return nil
	}
	certPath := filepath.Clean(settings["CERT_ISSUER_SERVER_CERT"])
	if certPath == "." || len(mounts) == 0 {
		return nil
	}
	volumeName, mountPath := "", ""
	for name, candidate := range mounts {
		if (certPath == candidate || strings.HasPrefix(certPath, candidate+string(os.PathSeparator))) && len(candidate) > len(mountPath) {
			volumeName, mountPath = name, candidate
		}
	}
	if volumeName == "" {
		return fmt.Errorf("certissuer static serving certificate %s is not backed by a mounted Secret", certPath)
	}
	secretName := ""
	for _, volume := range certissuer.Spec.Template.Spec.Volumes {
		if volume.Name == volumeName {
			secretName = volume.Secret.SecretName
			break
		}
	}
	if secretName == "" {
		return fmt.Errorf("certissuer static serving certificate %s is not backed by a mounted Secret", certPath)
	}
	var data map[string]string
	for _, secret := range secrets.Items {
		if secret.Metadata.Namespace == namespace && secret.Metadata.Name == secretName {
			data = secret.Data
			break
		}
	}
	key := strings.TrimPrefix(strings.TrimPrefix(certPath, mountPath), string(os.PathSeparator))
	leafPEM, err := base64.StdEncoding.DecodeString(data[key])
	if err != nil || len(leafPEM) == 0 {
		return fmt.Errorf("certissuer static serving certificate %s/%s is missing or invalid", secretName, key)
	}
	chain, err := parsePEMCertificates(leafPEM)
	if err != nil || len(chain) == 0 {
		return fmt.Errorf("certissuer static serving certificate %s/%s is missing or invalid", secretName, key)
	}
	roots, intermediates := x509.NewCertPool(), x509.NewCertPool()
	addIssuer := func(cert *x509.Certificate) {
		if cert == nil || !cert.IsCA || cert.Equal(chain[0]) {
			return
		}
		if cert.CheckSignatureFrom(cert) == nil {
			roots.AddCert(cert)
		} else {
			intermediates.AddCert(cert)
		}
	}
	for _, cert := range chain[1:] {
		addIssuer(cert)
	}
	for dataKey, encoded := range data {
		if dataKey == key {
			continue
		}
		raw, decodeErr := base64.StdEncoding.DecodeString(encoded)
		if decodeErr != nil {
			continue
		}
		certificates, parseErr := parsePEMCertificates(raw)
		if parseErr != nil {
			continue
		}
		for _, cert := range certificates {
			addIssuer(cert)
		}
	}
	if _, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		return fmt.Errorf("certissuer static serving certificate %s/%s has no usable issuer chain in its mounted Secret", secretName, key)
	}
	return nil
}

func parsePEMCertificates(raw []byte) ([]*x509.Certificate, error) {
	var certificates []*x509.Certificate
	for len(raw) > 0 {
		block, rest := pem.Decode(raw)
		if block == nil {
			break
		}
		raw = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		certificates = append(certificates, certificate)
	}
	if len(certificates) == 0 {
		return nil, errors.New("no certificates")
	}
	return certificates, nil
}

// verifyLiveDeploymentBootstrapSessions prevents a second signing attempt from
// starting while an earlier deployment bootstrap owns its caller or a Service
// client issuance still awaits reconciliation. It reports only non-secret metadata.
func verifyLiveDeploymentBootstrapSessions(kubeconfig, namespace string, now time.Time, runtimes ...*deploymentCheckRuntime) error {
	podsRaw, err := secretCheckKubectl(runtimes, false, "--kubeconfig", kubeconfig, "-n", namespace, "get", "pods", "-l", "app.kubernetes.io/name=postgresql", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, "cannot read PostgreSQL Pod metadata for deployment bootstrap verification")
	}
	var pods livePodList
	if json.Unmarshal(podsRaw, &pods) != nil || len(pods.Items) == 0 || pods.Items[0].Metadata.Name == "" {
		return errors.New("PostgreSQL Pod is unavailable for deployment bootstrap verification")
	}
	query := `SELECT json_build_object('sessions',COALESCE((SELECT json_agg(json_build_object('caller',caller,'deployment_id',deployment_id,'expires_at',expires_at) ORDER BY created_at) FROM public.pki_deployment_bootstrap_sessions WHERE status='active'),'[]'::json),'pending_issuances',COALESCE((SELECT json_agg(json_build_object('caller',caller,'request_id',request_id,'created_at',created_at) ORDER BY created_at) FROM (SELECT caller,request_id,created_at FROM public.pki_service_client_issuances WHERE status='issuing' ORDER BY created_at LIMIT 20) pending),'[]'::json),'pending_count',(SELECT count(*) FROM public.pki_service_client_issuances WHERE status='issuing'),'active_caller_index',EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname='public' AND tablename='pki_deployment_bootstrap_sessions' AND indexname='pki_deployment_bootstrap_sessions_active_caller_idx' AND indexdef LIKE '%WHERE (status = ''active''::text)%'),'legacy_caller_constraint',EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='public.pki_deployment_bootstrap_sessions'::regclass AND conname='pki_deployment_bootstrap_sessions_environment_caller_key'))`
	output, commandErr := secretCheckKubectl(runtimes, true, "--kubeconfig", kubeconfig, "-n", namespace, "exec", pods.Items[0].Metadata.Name, "--", "psql", "-U", "postgres", "-d", "video_cloud", "-At", "-c", query)
	var report liveDeploymentBootstrapReport
	if commandErr != nil || json.Unmarshal([]byte(strings.TrimSpace(string(output))), &report) != nil {
		return secretCheckFailure(commandErr, "deployment bootstrap session verification did not return valid metadata")
	}
	if !report.ActiveCallerIndex || report.LegacyCallerConstraint {
		return errors.New("deployment bootstrap caller schema is outdated; active-only caller ownership migration is required before signing")
	}
	if len(report.Sessions) == 0 && report.PendingCount == 0 {
		return nil
	}
	issues := make([]string, 0, len(report.Sessions)+len(report.PendingIssuances))
	for _, session := range report.Sessions {
		state := "active"
		if !now.Before(session.ExpiresAt) {
			state = "expired but still active"
		}
		issues = append(issues, fmt.Sprintf("caller=%s deployment=%s state=%s", session.Caller, session.DeploymentID, state))
	}
	for _, pending := range report.PendingIssuances {
		issues = append(issues, fmt.Sprintf("pending Service client issuance caller=%s request=%s created=%s", pending.Caller, pending.RequestID, pending.CreatedAt.UTC().Format(time.RFC3339)))
	}
	if report.PendingCount > len(report.PendingIssuances) {
		issues = append(issues, fmt.Sprintf("%d additional pending Service client issuances", report.PendingCount-len(report.PendingIssuances)))
	}
	return fmt.Errorf("deployment signing state requires reconciliation before another signing attempt: %s", strings.Join(issues, ", "))
}

func deploymentUsesPKI(deployment liveDeployment) bool {
	if strings.Contains(deployment.Metadata.Name, "pki") || deployment.Metadata.Name == "certissuer" || deployment.Metadata.Name == "factoryenroll" {
		return true
	}
	for _, container := range deployment.Spec.Template.Spec.Containers {
		for _, item := range container.Env {
			if strings.Contains(item.Name, "PKI") || strings.Contains(item.Name, "_TLS_") {
				return true
			}
		}
	}
	for _, volume := range deployment.Spec.Template.Spec.Volumes {
		if strings.Contains(volume.Name, "pki") {
			return true
		}
	}
	return false
}

// The managed Service client registry is adopted explicitly. An older
// controller with none of these inputs still needs a database check for
// stranded issuers or signing requests, but it cannot run the new inventory.
func serviceClientRegistryInputs(deployments liveDeploymentList) (controllerPresent, configured bool) {
	for _, deployment := range deployments.Items {
		if deployment.Metadata.Name != "pki-controller" {
			continue
		}
		for _, container := range deployment.Spec.Template.Spec.Containers {
			for _, item := range container.Env {
				switch item.Name {
				case "RTK_DEPLOYMENT_SERVICE_ISSUER_ID", "PKI_SERVICE_CLIENT_ROOT_SHA256", "PKI_REQUIRED_CONSUMERS_SERVICE":
					configured = configured || strings.TrimSpace(item.Value) != "" || item.ValueFrom != nil
				}
			}
		}
		return true, configured
	}
	return false, false
}

func verifyUnadoptedServiceClientRegistry(kubeconfig, namespace string, now time.Time, runtimes ...*deploymentCheckRuntime) error {
	podsRaw, err := secretCheckKubectl(runtimes, false, "--kubeconfig", kubeconfig, "-n", namespace, "get", "pods", "-l", "app.kubernetes.io/name=postgresql", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, "cannot read PostgreSQL Pod metadata for Service client registry verification")
	}
	var pods livePodList
	if json.Unmarshal(podsRaw, &pods) != nil || len(pods.Items) == 0 || pods.Items[0].Metadata.Name == "" {
		return errors.New("PostgreSQL Pod is unavailable for Service client registry verification")
	}
	query := `SELECT json_build_object('bootstrap_table',to_regclass('public.pki_deployment_bootstrap_sessions') IS NOT NULL,'service_issuers',(SELECT count(*) FROM public.pki_issuers WHERE domain='service'),'pending_issuances',(SELECT count(*) FROM public.pki_service_client_issuances WHERE status='issuing'))`
	output, commandErr := secretCheckKubectl(runtimes, true, "--kubeconfig", kubeconfig, "-n", namespace, "exec", pods.Items[0].Metadata.Name, "--", "psql", "-U", "postgres", "-d", "video_cloud", "-At", "-c", query)
	var state struct {
		BootstrapTable   bool `json:"bootstrap_table"`
		ServiceIssuers   int  `json:"service_issuers"`
		PendingIssuances int  `json:"pending_issuances"`
	}
	if commandErr != nil || json.Unmarshal([]byte(strings.TrimSpace(string(output))), &state) != nil {
		return secretCheckFailure(commandErr, "unadopted Service client registry verification did not return valid database metadata")
	}
	if state.ServiceIssuers != 0 || state.PendingIssuances != 0 {
		return fmt.Errorf("Service client registry is not configured but has issuers=%d pending_issuances=%d", state.ServiceIssuers, state.PendingIssuances)
	}
	if state.BootstrapTable {
		return verifyLiveDeploymentBootstrapSessions(kubeconfig, namespace, now, runtimes...)
	}
	return nil
}

func verifyLiveServiceClientRegistry(kubeconfig, namespace string, deployments liveDeploymentList, runtimes ...*deploymentCheckRuntime) error {
	return verifyLiveServiceClientRegistryAt(kubeconfig, namespace, deployments, time.Now().UTC(), runtimes...)
}

func verifyLiveServiceClientRegistryAt(kubeconfig, namespace string, deployments liveDeploymentList, validUntil time.Time, runtimes ...*deploymentCheckRuntime) error {
	var controller *liveDeployment
	for i := range deployments.Items {
		if deployments.Items[i].Metadata.Name == "pki-controller" {
			controller = &deployments.Items[i]
			break
		}
	}
	if controller == nil {
		return nil
	}
	settings := map[string]string{}
	for _, container := range controller.Spec.Template.Spec.Containers {
		for _, item := range container.Env {
			settings[item.Name] = item.Value
		}
	}
	// The inventory command takes the active Service intermediate, not the
	// Service Root used by the optional dynamic root consumer.
	issuerID := settings["RTK_DEPLOYMENT_SERVICE_ISSUER_ID"]
	rootSHA := settings["PKI_SERVICE_CLIENT_ROOT_SHA256"]
	consumers := settings["PKI_REQUIRED_CONSUMERS_SERVICE"]
	if rootSHA == "" || consumers == "" {
		return errors.New("pki-controller Service client registry issuer settings are incomplete")
	}
	issuers := []string{issuerID}
	if issuerID == "" {
		var err error
		issuers, err = readMountedServiceRegistryIssuers(kubeconfig, namespace, *controller, settings, validUntil, runtimes...)
		if err != nil {
			return err
		}
	}
	for _, issuer := range issuers {
		if err := verifyLiveServiceClientRegistryIssuer(kubeconfig, namespace, deployments, issuer, rootSHA, consumers, runtimes...); err != nil {
			return err
		}
	}
	return nil
}

func verifyLiveServiceClientRegistryIssuer(kubeconfig, namespace string, deployments liveDeploymentList, issuerID, rootSHA, consumers string, runtimes ...*deploymentCheckRuntime) error {
	podsRaw, err := secretCheckKubectl(runtimes, false, "--kubeconfig", kubeconfig, "-n", namespace, "get", "pods", "-l", "app.kubernetes.io/name=pki-controller", "-o", "json")
	if err != nil {
		return secretCheckFailure(err, "cannot read pki-controller Pod metadata")
	}
	var pods livePodList
	if json.Unmarshal(podsRaw, &pods) != nil || len(pods.Items) == 0 || pods.Items[0].Metadata.Name == "" {
		return errors.New("pki-controller Pod is unavailable for Service client registry verification")
	}
	output, commandErr := secretCheckKubectl(runtimes, true, "--kubeconfig", kubeconfig, "-n", namespace, "exec", pods.Items[0].Metadata.Name, "--", "/app/pkicontroller", "recovery-inventory-service-client", issuerID, rootSHA, consumers)
	start, end := strings.IndexByte(string(output), '{'), strings.LastIndexByte(string(output), '}')
	var report serviceClientInventoryReport
	if start < 0 || end < start || decodeEnvironmentJSON(output[start:end+1], &report) != nil {
		return secretCheckFailure(commandErr, "pki-controller Service client registry verification did not return a valid report")
	}
	if report.Status == "service-client-registry-inventory-incomplete" {
		return secretCheckFailure(commandErr, "pki-controller Service client registry inventory did not complete; check controller database grants and query errors")
	}
	for _, runtime := range runtimes {
		if deferred, err := runtime.deferServiceRegistryAcknowledgments(report, kubeconfig, namespace, issuerID, rootSHA, consumers, deployments); err != nil {
			return err
		} else if deferred {
			return nil
		}
	}
	if commandErr != nil {
		return secretCheckFailure(commandErr, "pki-controller Service client registry evidence is incomplete, stale or differs from its selected issuer, Root and environment")
	}
	if err := validateServiceClientInventoryReport(report, namespace, issuerID, rootSHA, time.Now().UTC()); err != nil {
		var blocker *deploymentplan.Blocker
		if errors.As(err, &blocker) {
			return blocker
		}
		return errors.New("pki-controller Service client registry evidence is incomplete or differs from its selected issuer, Root and environment")
	}

	return nil
}

func livePKIWorkloadReady(d liveDeployment) bool {
	replicas := int32(1)
	if d.Spec.Replicas != nil {
		replicas = *d.Spec.Replicas
	}
	return replicas == 0 || d.Status.ObservedGeneration >= d.Metadata.Generation && d.Status.UpdatedReplicas == replicas && d.Status.AvailableReplicas == replicas && d.Status.UnavailableReplicas == 0
}
