package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestRegistrationDeliveryWithoutMirrors(t *testing.T) {
	f := newRegistrationFixture(t)
	products, err := environmentCreateProductIdentityIntent(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]environmentCreateProductIdentity{}
	for _, p := range products {
		outputs[p.ID] = p
	}
	var service environmentCreateServiceCeremony
	service.Root.RootFingerprint = f.binding.ServiceRootSHA256
	service.BootstrapSessionID = "session"
	service.Intermediate.ID = "issuer"
	for _, bootstrap := range []bool{true, false} {
		consumers := map[string]int{}
		for i := range f.live {
			res := f.plan.Resources[i]
			if res.ID != deploymentplan.ID(f.live[i]) {
				t.Fatal("registration inventory order changed")
			}
			d := deploymentplan.Clone(res.Desired)
			deploymentplan.Map(d["metadata"])["uid"] = res.UID
			if bootstrap {
				f.live[i] = d
			}
			if err := resolveCreateNormalTailProductACK(f.live[i], outputs, consumers, service, bootstrap); err != nil {
				t.Fatal(err)
			}
			c := mqttFoundationPrimary(f.live[i])
			if bootstrap {
				next := service
				next.BootstrapSessionID = "next"
				clone := deploymentplan.Clone(f.live[i])
				if err := productSessionForwardACKInPlace(clone, outputs, map[string]int{}, service, next); err != nil || mqttFoundationEnv(mqttFoundationPrimary(clone), "PKI_BOOTSTRAP_SESSION_ID") != "next" {
					t.Fatal(res.ID, "missing renewed session", err)
				}
			}
			if (mqttFoundationEnv(c, "PKI_BOOTSTRAP_SESSION_ID") == "session") != bootstrap || (mqttFoundationEnv(c, "PKI_BOOTSTRAP_ISSUER_ID") == "issuer") != bootstrap {
				t.Fatal(res.ID, "incorrect registration session")
			}
		}
		for id := range outputs {
			if consumers[id] != 1 {
				t.Fatal(id, "missing ACK owner")
			}
		}
	}
	all, err := runtimeSecretReferenceIndex("video-cloud-dev", f.live)
	if err != nil {
		t.Fatal(err)
	}
	for _, upgrade := range []bool{true, false} {
		r := f.runtime(t, upgrade)
		if err := f.admit(r, f.now.Add(30*time.Minute)); err != nil {
			t.Fatal(err)
		}
		refs, err := registrationConsumerReferences(f.cfg, f.binding, f.live, r.preflightPlan)
		if err != nil {
			t.Fatal(err)
		}
		for id := range outputs {
			if all[id] || !r.unusedRegistrationMirror(id, refs) || r.unusedRegistrationMirror(id, nil) || r.unusedRegistrationMirror(id, map[string]bool{id: true}) {
				t.Fatal(id, "wrong mirror dependency")
			}
		}
		if r.unusedRegistrationMirror("Secret/video-cloud-dev-video-cloud/another-platform-identity", refs) {
			t.Fatal("ignored unrecognized identity")
		}
	}
	r := f.runtime(t, true)
	f.plan.Operation = "create"
	f.plan.CreateParentSHA256 = f.binding.Generation
	f.plan.CreateHandoffSHA256 = strings.Repeat("d", 64)
	if r.managedRegistrationScope() {
		t.Fatal("unissued preview treated as completed handoff")
	}
	r.completedRegistration = true
	if err := f.admit(r, f.now); err != nil {
		t.Fatal(err)
	}
	f.plan.CreateParentSHA256 = strings.Repeat("e", 64)
	if err := f.admit(r, f.now); err == nil {
		t.Fatal("foreign enrollment generation")
	}
}

func TestRegistrationDeliveryPublicIssuance(t *testing.T) {
	_, raw, p, s, row, now := productMaterialFixture(t)
	var proof environmentCustodyPublicState
	if err := decodeEnvironmentJSON(raw, &proof); err != nil {
		t.Fatal(err)
	}
	leaf, err := parseFirstCertificatePEM([]byte(row.Certificate))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ok", "key", "subject", "root", "csr", "revocation", "expired", "pending", "fingerprint", "state"} {
		report, issuance, at := proof, row, now
		switch mode {
		case "key":
			report.PublicKeySHA256 = strings.Repeat("b", 64)
		case "subject":
			report.Subject = "service:other"
		case "root":
			report.RootSHA256 = strings.Repeat("a", 64)
		case "csr":
			issuance.CSR = ""
		case "revocation":
			issuance.Revoked = &now
		case "expired":
			at = leaf.NotAfter
		case "pending":
			report.Pending = true
		case "fingerprint":
			report.Fingerprint = ""
		case "state":
			report.StateSHA256 = ""
		}
		if err := validateProductPublicIdentity(report, leaf, nil, p, s, issuance, at); (err == nil) != (mode == "ok") {
			t.Fatal(mode, err)
		}
	}
}

func TestRegistrationDeliveryTransition(t *testing.T) {
	f := newRegistrationFixture(t)
	var defs []deploymentplan.Definition
	for _, res := range f.plan.Resources {
		defs = append(defs, deploymentplan.Definition{Object: res.Desired})
	}
	original := deploymentplan.Digest(f.live)
	if err := validateConfiguredEnvironmentPKITransition(f.cfg, nil, defs, f.live); err != nil {
		t.Fatal(err)
	}
	if original != deploymentplan.Digest(f.live) {
		t.Fatal("changed original rollback source")
	}
	if err := validateEnvironmentPKITransition(defs, f.live); err == nil {
		t.Fatal("unmanaged transition unexpectedly accepted")
	}
	for i, d := range f.live {
		for _, mode := range []string{"alias", "trust", "state", "root", "path", "owner"} {
			old := deploymentplan.Clone(d)
			pod := environmentPKIPod(old)
			c := mqttFoundationPrimary(old)
			volumes, _ := environmentPKINamedFields(pod["volumes"])
			env, _ := environmentPKINamedFields(c["env"])
			switch mode {
			case "alias":
				deploymentplan.Map(volumes["platform-service-identity"]["secret"])["secretName"] = "foreign"
			case "trust":
				deploymentplan.Map(volumes["pki-registration-service-trust"]["configMap"])["name"] = "another"
			case "state":
				env["PKI_STATE_RECORD_PREFIX"]["value"] = "dev/" + strings.Repeat("d", 64) + "/" + deploymentplan.String(pod["serviceAccountName"])
			case "root":
				env["PKI_REGISTRATION_ROOT_SHA256"]["value"] = strings.Repeat("a", 64)
			case "path":
				mounts, _ := environmentPKINamedFields(c["volumeMounts"])
				mounts["platform-service-identity"]["mountPath"] = "/another"
			case "owner":
				pod["serviceAccountName"] = "other"
			}
			if err := validateConfiguredEnvironmentPKITransition(f.cfg, nil, defs, []deploymentplan.Object{old}); err == nil {
				t.Fatal(i, mode, "removed original reference without exact native match")
			}
		}
	}
}

func TestRegistrationDeliveryInvalidMirrorInventory(t *testing.T) {
	type obj = deploymentplan.Object
	for _, mode := range []string{"unused", "extra-pod", "changed-owner", "extra-plan", "other-pair"} {
		t.Run(mode, func(t *testing.T) {
			f := newRegistrationFixture(t)
			store := makeIsolatedTestSecretStore(t, "dev")
			if err := store.write("kube/kubeconfig.yaml", []byte("apiVersion: v1\n"), true); err != nil {
				t.Fatal(err)
			}
			const ns = "video-cloud-dev-video-cloud"
			const name = mqttFoundationIdentitySecretName
			extra := obj{"kind": "Pod", "metadata": obj{"namespace": ns, "name": "other"}, "spec": obj{"volumes": []any{environmentCreateServiceVolume("other", "secret", name)}}}
			if mode == "extra-plan" {
				f.plan.Resources = append(f.plan.Resources, deploymentplan.Resource{ID: deploymentplan.ID(extra), Action: "create", Desired: extra})
			}
			data := map[string]string{"client.crt": "invalid", "client.key": "invalid"}
			if mode == "other-pair" {
				data["tls.crt"] = "invalid"
				data["tls.key"] = "invalid"
			}
			secret := obj{"kind": "Secret", "metadata": obj{"name": name, "namespace": ns}, "data": data}
			store.checkRuntime = f.runtime(t, true)
			if err := f.admit(store.checkRuntime, f.now); err != nil {
				t.Fatal(err)
			}
			list := f.live
			if mode == "extra-pod" {
				list = append(list, extra)
			}
			if mode == "changed-owner" {
				deploymentplan.Map(list[0]["metadata"])["uid"] = "changed"
			}
			raw, err := json.Marshal(obj{"items": list})
			path := filepath.Join(t.TempDir(), "inventory")
			if err != nil || os.WriteFile(path, raw, 0600) != nil {
				t.Fatal("isolated inventory")
			}
			t.Setenv("RTK_REGISTRATION_TEST", path)
			deploymentRuntimeTestKubectl(t, `case "$*" in
*"get pods,deployments"*) cat "$RTK_REGISTRATION_TEST" ;;
*) exit 1 ;;
esac
`)
			var secrets liveSecretList
			encoded, err := json.Marshal(obj{"items": []obj{secret}})
			if err != nil || json.Unmarshal(encoded, &secrets) != nil {
				t.Fatal("invalid Secret fixture")
			}
			message := strings.Join(verifyRuntimeSecretPairs(store, secrets, f.now), " ")
			if strings.Contains(message, "invalid or mismatched client.crt/client.key") != (mode != "unused" && mode != "other-pair") || strings.Contains(message, "invalid or mismatched tls.crt/tls.key") != (mode == "other-pair") || strings.Contains(message, "registration owner changed") != (mode == "changed-owner") {
				t.Fatal(mode, message)
			}
			if mode == "unused" && message != "" {
				t.Fatal(message)
			}
		})
	}
}
