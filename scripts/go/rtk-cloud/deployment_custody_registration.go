package main

import (
	"strings"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func environmentCustodyProductWorkload(service string) string {
	return map[string]string{"mqtt": "video-cloud-mqttfoundation", "shadow": "video-cloud-shadowworker", "ota": "video-cloud-otaservice", "video-storage": "video-cloud-videostorage", "webrtc": "video-cloud-webrtcservice", "logger": "video-cloud-logingester"}[service]
}

// Native product registration owns the same durable record initialized by its
// qualified enrollment. Add that declared state purpose before common custody
// projection; legacy PEM Secret delivery is not an identity authority.
func projectEnvironmentCustodyRegistrations(values map[string]string, environment string, binding *environmentCustodyBinding, definitions []deploymentplan.Definition) ([]deploymentplan.Definition, error) {
	cfg := deploymentConfig{Environment: environment, Values: values}
	products, err := environmentCreateProductIdentityIntent(cfg)
	if err != nil {
		return nil, err
	}
	stack := values["CLOUD_STACK_NAME"]
	byWorkload := map[string]environmentCreateProductIdentity{}
	for _, product := range products {
		byWorkload["Deployment/"+stack+"-video-cloud/"+environmentCustodyProductWorkload(strings.TrimPrefix(product.Subject, "service:"))] = product
	}
	out := make([]deploymentplan.Definition, 0, len(definitions))
	for _, definition := range definitions {
		product, selected := byWorkload[deploymentplan.ID(definition.Object)]
		if !selected || definition.Retire {
			out = append(out, definition)
			continue
		}
		if !environmentPreflightDigest.MatchString(binding.ServiceRootSHA256) {
			return nil, environmentCreateBootstrapBlocker("registration custody requires its original registered Service Root binding")
		}
		owned := false
		for _, owner := range binding.Owners {
			for _, alias := range owner.StorageAliases {
				if owner.Namespace == stack+"-video-cloud" && alias == product.Claim {
					owned = true
				}
			}
		}
		if !owned {
			return nil, environmentCreateBootstrapBlocker("registration state is not bound to its original workload custody scope")
		}
		d := definition
		d.Object = deploymentplan.Clone(definition.Object)
		pod := environmentPKIPod(d.Object)
		if pod == nil {
			return nil, environmentCreateBootstrapBlocker("registration owner has no native Pod definition")
		}
		identityVolumes := map[string]bool{}
		for _, raw := range certIssuerObjectList(pod["volumes"]) {
			volume := deploymentplan.Map(raw)
			if deploymentplan.String(deploymentplan.Map(volume["secret"])["secretName"]) == strings.Split(product.ID, "/")[2] {
				identityVolumes[deploymentplan.String(volume["name"])] = true
			}
		}
		found := false
		const stateVolume = "pki-registration-state"
		const trustVolume = "pki-registration-service-trust"
		const trustPath = "/run/pki-registration-service-trust"
		for _, raw := range certIssuerObjectList(pod["containers"]) {
			container := deploymentplan.Map(raw)
			native := registrationFilePrefix(product.Service) != ""
			selected := native && container["name"] == strings.TrimPrefix(environmentCustodyProductWorkload(product.Service), "video-cloud-")
			for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
				volume := deploymentplan.String(deploymentplan.Map(raw)["name"])
				if native && volume == "platform-service-identity" && !identityVolumes[volume] {
					return nil, environmentCreateBootstrapBlocker("registration template references a different identity")
				}
				if identityVolumes[volume] {
					if native && (!selected || volume != "platform-service-identity") {
						return nil, environmentCreateBootstrapBlocker("registration Secret belongs to an unexpected consumer")
					}
					selected = true
				}
			}
			if !selected {
				continue
			}
			if found {
				return nil, environmentCreateBootstrapBlocker("registration identity has multiple declared runtime owners")
			}
			found = true
			if native {
				removeRegistrationFiles(pod, container, product.Service)
			}
			for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
				mount := deploymentplan.Map(raw)
				if mount["mountPath"] == environmentCreateServiceState && mount["name"] != stateVolume {
					return nil, environmentCreateBootstrapBlocker("registration state overlaps another declared identity purpose")
				}
			}
			settings := registrationTransportSettings(stack, binding.ServiceRootSHA256)
			container["env"] = mergeEnvironmentNamedFields(container["env"], environmentCreateEnv(settings))
			container["volumeMounts"] = mergeEnvironmentNamedFields(container["volumeMounts"], []any{environmentCreateServiceMount(stateVolume, environmentCreateServiceState, false), environmentCreateServiceMount(trustVolume, trustPath, true)})
		}
		if !found {
			return nil, environmentCreateBootstrapBlocker("registration workload lacks its exact native consumer")
		}
		pod["volumes"] = mergeEnvironmentNamedFields(pod["volumes"], []any{environmentCreateServiceVolume(stateVolume, "persistentVolumeClaim", product.Claim), environmentCreateServiceVolume(trustVolume, "configMap", "pki-create-service-trust")})
		out = append(out, d)
	}
	return out, nil
}

func registrationTransportSettings(stack, root string) map[string]string {
	ns := stack + "-video-cloud"
	controller, issuer := "pki-controller."+ns+".svc", "certissuer."+ns+".svc"
	settings := map[string]string{"PKI_REGISTRATION_IDENTITY_STATE": environmentCreateServiceState + "/private/client.json", "PKI_REGISTRATION_ROOT_SHA256": root,
		"PKI_REGISTRATION_CONTROLLER_URL": "https://" + controller + ":18446", "PKI_REGISTRATION_RENEWAL_URL": "https://" + issuer + ":18445"}
	for prefix, name := range map[string]string{"PKI_REGISTRATION_CONTROLLER": controller, "PKI_REGISTRATION_RENEWAL": issuer} {
		environmentCreateServiceHTTPSettings(settings, prefix, name, root, false, environmentCreateBootstrapPlan{})
		settings[prefix+"_TLS_CA"] = "/run/pki-registration-service-trust/root.pem"
	}
	return settings
}

// Only these registration clients use the native registration transport.
// Logger retains its separate registration and delivery contract.
func registrationFilePrefix(service string) string {
	return map[string]string{"mqtt": "VIDEO_CLOUD_MQTT_FOUNDATION_", "shadow": "VIDEO_CLOUD_SHADOW_WORKER_", "ota": "VIDEO_CLOUD_OTA_SERVICE_", "video-storage": "VIDEO_CLOUD_VIDEO_STORAGE_SERVICE_", "webrtc": "VIDEO_CLOUD_WEBRTC_SERVICE_"}[service]
}

func removeRegistrationFiles(pod, c deploymentplan.Object, service string) {
	prefix := registrationFilePrefix(service)
	if prefix == "" {
		return
	}
	c["env"] = environmentCreateServiceWithoutEnv(c["env"], prefix+"CLIENT_CERT", prefix+"CLIENT_KEY", prefix+"SERVER_CA")
	c["volumeMounts"] = environmentCreateRemoveNamed(c["volumeMounts"], "platform-service-identity")
	pod["volumes"] = environmentCreateRemoveNamed(pod["volumes"], "platform-service-identity")
}

// Prove a named native registration role before selecting its file-free
// startup path. Full custody admission also pins generation, owner and keys.
func nativeRegistrationProjection(object, c deploymentplan.Object, service string) bool {
	prefix := registrationFilePrefix(service)
	id := environmentCustodyProductWorkload(service)
	pod := environmentPKIPod(object)
	meta := deploymentplan.Map(object["metadata"])
	env := mqttFoundationEnv(c, "PKI_ENVIRONMENT")
	if prefix == "" || object["kind"] != "Deployment" || meta["name"] != id || meta["namespace"] != "video-cloud-"+env+"-video-cloud" || c["name"] != strings.TrimPrefix(id, "video-cloud-") || pod["serviceAccountName"] != id || !strings.HasSuffix(mqttFoundationEnv(c, "PKI_STATE_RECORD_PREFIX"), "/"+id) {
		return false
	}
	settings, e := environmentPKINamedFields(c["env"])
	if e != nil || settings[prefix+"CLIENT_CERT"] != nil || settings[prefix+"CLIENT_KEY"] != nil || settings[prefix+"SERVER_CA"] != nil {
		return false
	}
	state := mqttFoundationEnv(c, "PKI_REGISTRATION_IDENTITY_STATE")
	if _, ok := environmentCustodyMemoryRelativeFile(object, c, "pki-registration-state", state); !ok || state != environmentCreateServiceState+"/private/client.json" {
		return false
	}
	root := mqttFoundationEnv(c, "PKI_REGISTRATION_ROOT_SHA256")
	if !environmentPreflightDigest.MatchString(root) || mqttFoundationEnv(c, "PKI_STATE_KV_MOUNT") == "" {
		return false
	}
	for key, want := range registrationTransportSettings("video-cloud-"+env, root) {
		if settings[key]["value"] != want || settings[key]["valueFrom"] != nil {
			return false
		}
	}
	volumes, _ := environmentPKINamedFields(pod["volumes"])
	mounts, _ := environmentPKINamedFields(c["volumeMounts"])
	trust := mounts["pki-registration-service-trust"]
	source := deploymentplan.Map(volumes["pki-registration-service-trust"]["configMap"])
	return mounts["platform-service-identity"] == nil && volumes["platform-service-identity"] == nil && trust["mountPath"] == "/run/pki-registration-service-trust" && trust["readOnly"] == true && trust["subPath"] == nil && trust["subPathExpr"] == nil && source["name"] == "pki-create-service-trust" && source["items"] == nil
}
