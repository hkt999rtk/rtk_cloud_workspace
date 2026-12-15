package main

import "rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"

// Qualify the explicitly selected public-only refresh recipe before comparing
// lifecycle inputs. Only its two public-file settings are normalized; original
// private keys, Root pins, configuration sources and all mounts still compare.
func validateConfiguredEnvironmentPKITransition(cfg deploymentConfig, operator map[string]string, definitions []deploymentplan.Definition, live []deploymentplan.Object) error {
	if cfg.Values["PKI_STATE_BACKEND"] == "openbao" {
		products, err := environmentCreateProductIdentityIntent(cfg)
		if err != nil {
			return err
		}
		live = registrationTransitionSources(cfg, products, definitions, live)
	}
	image, err := accountRegistrationCRLRefreshInputs(cfg.Environment, operator)
	if err != nil {
		return err
	}
	if image == "" {
		return validateEnvironmentPKITransition(definitions, live)
	}
	id := "Deployment/" + cfg.Values["CLOUD_STACK_NAME"] + "-account-manager/account-manager"
	var target deploymentplan.Object
	for _, definition := range definitions {
		if deploymentplan.ID(definition.Object) == id && !definition.Retire && !definition.Retain {
			target = definition.Object
		}
	}
	normalized := append([]deploymentplan.Object(nil), live...)
	for i, current := range live {
		if deploymentplan.ID(current) != id || target == nil {
			continue
		}
		originalProfile, err := environmentAccountRegistrationCRLRefreshDefinition(cfg, current, image)
		if err != nil {
			return environmentPKITransitionBlocker(id, "original registration listener does not match the selected public CRL refresh profile")
		}
		wantedProfile, err := environmentAccountRegistrationCRLRefreshDefinition(cfg, target, image)
		if err != nil || deploymentplan.Digest(wantedProfile.Object) != deploymentplan.Digest(target) {
			return environmentPKITransitionBlocker(id, "target registration listener lacks the exact selected public CRL producer and public-only seed")
		}
		normalized[i] = deploymentplan.Clone(current)
		for name, setting := range map[string]string{"app": "ACCOUNT_MANAGER_SERVICE_REGISTRATION_CLIENT_CRL", "pkimanagement": accountRegistrationCRLExportEnv} {
			c := managedNamedField(environmentPKIPod(normalized[i])["containers"], name)
			expected := managedNamedField(environmentPKIPod(originalProfile.Object)["containers"], name)
			if err := registrationCRLSetEnvironment(c, setting, mqttFoundationEnv(expected, setting)); err != nil {
				return environmentPKITransitionBlocker(id, "registration public CRL setting is ambiguous")
			}
		}
	}
	return validateEnvironmentPKITransition(definitions, normalized)
}

// Compare the original native profile without its obsolete file delivery.
// Only an exact legacy mount on the same managed registration workload can
// disappear. All other paths, settings, claims and trust still compare.
func registrationTransitionSources(cfg deploymentConfig, products []environmentCreateProductIdentity, defs []deploymentplan.Definition, live []deploymentplan.Object) []deploymentplan.Object {
	ns := cfg.Values["CLOUD_STACK_NAME"] + "-video-cloud"
	targets := map[string]deploymentplan.Object{}
	for _, d := range defs {
		if !d.Retain && !d.Retire {
			targets[deploymentplan.ID(d.Object)] = d.Object
		}
	}
	normalized := append([]deploymentplan.Object(nil), live...)
	for i, current := range live {
		id := deploymentplan.ID(current)
		target := targets[id]
		if target == nil {
			continue
		}
		for _, p := range products {
			prefix := registrationFilePrefix(p.Service)
			if prefix == "" || id != "Deployment/"+ns+"/"+environmentCustodyProductWorkload(p.Service) || !nativeRegistrationProjection(target, mqttFoundationPrimary(target), p.Service) {
				continue
			}
			const volume = "platform-service-identity"
			const dir = "/etc/video_cloud/platform-service"
			pod := environmentPKIPod(current)
			c := mqttFoundationPrimary(current)
			env, e1 := environmentPKINamedFields(c["env"])
			volumes, e2 := environmentPKINamedFields(pod["volumes"])
			mounts, e3 := environmentPKINamedFields(c["volumeMounts"])
			m := mounts[volume]
			source := deploymentplan.Map(volumes[volume]["secret"])
			if e1 != nil || e2 != nil || e3 != nil || m["mountPath"] != dir || m["readOnly"] != true || m["subPath"] != nil || m["subPathExpr"] != nil || source["items"] != nil || "Secret/"+ns+"/"+deploymentplan.String(source["secretName"]) != p.ID {
				continue
			}
			matches := true
			for k, file := range map[string]string{"CLIENT_CERT": "client.crt", "CLIENT_KEY": "client.key", "SERVER_CA": "server-ca.crt"} {
				if env[prefix+k]["value"] != dir+"/"+file || env[prefix+k]["valueFrom"] != nil {
					matches = false
				}
			}
			if !matches {
				continue
			}
			clone := deploymentplan.Clone(current)
			client := mqttFoundationPrimary(clone)
			removeRegistrationFiles(environmentPKIPod(clone), client, p.Service)
			if nativeRegistrationProjection(clone, client, p.Service) {
				normalized[i] = clone
			}
		}
	}
	return normalized
}
