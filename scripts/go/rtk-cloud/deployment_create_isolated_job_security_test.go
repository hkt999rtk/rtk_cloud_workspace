package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Render the real fresh application family before selecting any execution
// probe. Only the main process is replaced by id in this adapter test; no
// enrollment, registry write, CRL or ACK success is simulated.
func isolatedMaintainedApplicationCRLJobs(t *testing.T) (deploymentConfig, []deploymentplan.Definition, []deploymentplan.Definition) {
	t.Helper()
	cfg, p, release, runtime, service, roots, issuers, _ := createApplicationFinalizeFixture(t, "dev")
	p.Image = isolatedPKINativeImage
	for _, role := range []string{"LKE_VIDEO_CLOUD_IMAGE", "LKE_PKI_CONTROLLER_IMAGE", "LKE_CERTISSUER_IMAGE"} {
		selected := release.Images[role]
		selected.Reference = isolatedPKINativeImage
		release.Images[role], p.Images[role], cfg.Values[role] = selected, isolatedPKINativeImage, isolatedPKINativeImage
	}
	cfg.Values["PKI_STATE_BACKEND"], cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "identities", "30s"
	store := runtime.Backend.Store
	for _, entry := range rtkSecretCatalog() {
		if _, err := store.readRuntime(entry.ID); os.IsNotExist(err) {
			if err := store.write(filepath.Join("runtime", entry.ID), []byte("isolated-job-envelope-"+entry.ID+"\n"), false); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	operator, err := store.readOperator()
	if err != nil {
		t.Fatal(err)
	}
	runtime.InitialListeners, err = renderEnvironmentCreateInitialPKIListeners(cfg, release, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", operator)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := renderEnvironmentCreateApplicationOwners(t.Context(), cfg, p, release, store, operator, service)
	if err != nil {
		t.Fatal(err)
	}
	final, err := finalizeEnvironmentCreateApplicationDefinitions(t.Context(), cfg, p, release, runtime, service, roots, issuers, initial)
	if err != nil {
		t.Fatal(err)
	}
	var jobs []deploymentplan.Definition
	err = initializeFreshApplicationCRLs(t.Context(), cfg, p, release, runtime, service, roots, issuers, final, func(_ context.Context, stage string, defs []deploymentplan.Definition) error {
		if stage != "application-initial-crls" {
			t.Fatal("unexpected maintained Job stage", stage)
		}
		jobs = defs
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := createEnvironmentCustodyBinding(cfg, p, strings.Repeat("a", 64), roots["openbao_tls"].RootFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, runtime.TransportRootSHA256, jobs)
	if err != nil {
		t.Fatal(err)
	}
	var selected []deploymentplan.Definition
	for _, d := range projected {
		if d.Object["kind"] == "Job" {
			selected = append(selected, d)
		}
	}
	if len(selected) < 6 {
		t.Fatal("maintained application CRL Job family missing", len(selected))
	}
	// Custody projection references the separately published public transport
	// snapshot. Include that maintained producer rather than inventing its CM.
	managed := roots["openbao_tls"]
	trust, err := renderEnvironmentCustodyTrust(cfg, strings.Repeat("a", 64), runtime.TransportCAPEM, &managed, true)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, selected, append(append(append(initial, final...), projected...), trust...)
}

func TestIsolatedNativeApplicationCRLJobEnvelopes(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_JOB_SECURITY") != "1" {
		t.Skip("explicit owned native Job envelope check required")
	}
	if path := os.Getenv("RTK_TEST_VIDEO_RELEASE_MANIFEST"); path != "" {
		raw, err := os.ReadFile(path)
		var manifest struct {
			Images map[string]struct{ Image, Digest string }
		}
		if err != nil || json.Unmarshal(raw, &manifest) != nil || manifest.Images["video_cloud_api"].Image+"@"+manifest.Images["video_cloud_api"].Digest != isolatedPKINativeImage {
			t.Fatal("native Job precondition requires the selected original API release image")
		}
	}
	cfg, jobs, definitions := isolatedMaintainedApplicationCRLJobs(t)
	// A separately named copy exercises native container overrides and the
	// maintained root permission initializer without altering any CRL Job.
	maintainedCount := len(jobs)
	control := deploymentplan.Clone(jobs[0].Object)
	deploymentplan.Map(control["metadata"])["name"] = "native-job-explicit-owner-control"
	controlPod := environmentPKIPod(control)
	controlPod["volumes"] = append(certIssuerObjectList(controlPod["volumes"]), deploymentplan.Object{"name": "native-policy-state", "emptyDir": deploymentplan.Object{"medium": "Memory"}})
	permission := deploymentplan.Map(environmentCreateServicePrivateInit(isolatedPKINativeImage, false))
	deploymentplan.Map(certIssuerObjectList(permission["volumeMounts"])[0])["name"] = "native-policy-state"
	controlPod["initContainers"] = []any{permission}
	controlContainer := deploymentplan.Map(certIssuerObjectList(controlPod["containers"])[0])
	controlSecurity := deploymentplan.Map(controlContainer["securityContext"])
	if controlSecurity == nil {
		controlSecurity = deploymentplan.Object{}
		controlContainer["securityContext"] = controlSecurity
	}
	controlSecurity["runAsUser"], controlSecurity["runAsGroup"], controlSecurity["runAsNonRoot"] = float64(20001), float64(20002), true
	jobs = append(jobs, deploymentplan.Definition{Object: control})
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-job-security-" + hex.EncodeToString(nonce[:])
	raw, err := exec.CommandContext(ctx, docker, "network", "create", "--internal", "--label", "rtk.test.owner="+owner, owner).Output()
	network := strings.TrimSpace(string(raw))
	if err != nil || len(network) != 64 {
		t.Fatal("owned Job network unavailable", err)
	}
	t.Cleanup(func() {
		raw, err := exec.Command(docker, "network", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, network).Output()
		if err == nil && strings.TrimSpace(string(raw)) == owner {
			_ = exec.Command(docker, "network", "rm", network).Run()
		}
	})
	root := t.TempDir()
	if os.Chmod(root, 0700) != nil {
		t.Fatal("private Job roots unavailable")
	}
	api, objects, invoke := isolatedNamespaceCAFixture(t)
	inventory := map[string]deploymentplan.Object{}
	add := func(object deploymentplan.Object) {
		object = deploymentplan.Clone(object)
		meta := deploymentplan.Map(object["metadata"])
		if meta == nil {
			t.Fatal("fixture object metadata absent")
		}
		if meta["uid"] == nil {
			uid, err := isolatedOpenBaoMockUUID()
			if err != nil {
				t.Fatal(err)
			}
			meta["uid"] = uid
		}
		inventory[deploymentplan.ID(object)] = object
	}
	for _, definition := range definitions {
		if definition.Object["kind"] != "Deployment" {
			add(definition.Object)
		}
	}
	namespace := cfg.Values["CLOUD_STACK_NAME"] + "-video-cloud"
	created, err := invoke(mustProviderRecoveryJSON(deploymentplan.Object{"apiVersion": "v1", "kind": "Namespace", "metadata": deploymentplan.Object{"name": namespace}}), "create", "-f", "-", "-o", "json")
	var originalNamespace, namespaceCA deploymentplan.Object
	if err != nil || json.Unmarshal(created, &originalNamespace) != nil || readExecutionJSON(filepath.Join(objects, "ConfigMap_"+namespace+"_kube-root-ca.crt.json"), &namespaceCA) != nil {
		t.Fatal("native Job namespace CA producer unavailable", err)
	}
	add(originalNamespace)
	add(namespaceCA)
	// Referenced transport inputs are synthetic fixture bytes. Native identity
	// probes do not authenticate against these endpoints or consume PKI authority.
	for _, job := range jobs {
		pod := environmentPKIPod(job.Object)
		for _, raw := range certIssuerObjectList(pod["volumes"]) {
			ref := deploymentplan.Map(deploymentplan.Map(raw)["configMap"])
			if name := deploymentplan.String(ref["name"]); name != "" && inventory["ConfigMap/"+namespace+"/"+name] == nil {
				t.Fatal("native Job fixture omitted maintained ConfigMap producer", name)
			}
		}
		account := deploymentplan.String(pod["serviceAccountName"])
		if account != "" && inventory["ServiceAccount/"+namespace+"/"+account] == nil {
			add(deploymentplan.Object{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": deploymentplan.Object{"name": account, "namespace": namespace}, "automountServiceAccountToken": false})
		}
		for _, raw := range append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...) {
			for _, raw := range certIssuerObjectList(deploymentplan.Map(raw)["env"]) {
				ref := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(raw)["valueFrom"])["secretKeyRef"])
				if len(ref) == 0 {
					continue
				}
				name, key := deploymentplan.String(ref["name"]), deploymentplan.String(ref["key"])
				id := "Secret/" + namespace + "/" + name
				if inventory[id] == nil {
					add(environmentCreateSecret(namespace, name, map[string]string{key: "unused-native-identity-probe"}).Object)
				}
			}
		}
	}
	writer := &isolatedAccountRuntime{objects: objects}
	for _, object := range inventory {
		meta := deploymentplan.Map(object["metadata"])
		if err := writer.writeObject(filepath.Join(objects, deploymentplan.String(object["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"), object); err != nil {
			t.Fatal(err)
		}
	}
	c := &isolatedOpenBaoFirstController{cfg: cfg, objects: objects, volumeParent: root, foundationOwner: owner, foundationNetwork: network, kubeAPI: api}
	manager := &isolatedDeploymentRuntime{docker: docker, c: c}
	if _, err := manager.imageConfig(ctx, isolatedPKINativeImage); err != nil {
		t.Fatal(err)
	}
	// Observe the unmodified image independently of the resolver's --user.
	// This expected default cannot be satisfied by a hardcoded adapter UID.
	defaultRaw, err := exec.CommandContext(ctx, docker, "run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+owner, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--entrypoint", "/bin/sh", isolatedPKINativeImage, "-ec", "id -u; id -g").Output()
	defaultIDs := strings.Fields(string(defaultRaw))
	if err != nil || len(defaultIDs) != 2 {
		t.Fatal("independent native image UID/GID observation unavailable", err)
	}
	before := deploymentplan.Digest(inventory)
	inherited, explicit, initializers, checked := 0, 0, 0, 0
	for _, definition := range jobs {
		job := definition.Object
		name := deploymentplan.String(deploymentplan.Map(job["metadata"])["name"])
		t.Run(name, func(t *testing.T) {
			pod := environmentPKIPod(job)
			original := deploymentplan.Digest(job)
			log, err := os.OpenFile(filepath.Join(root, name+".log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			projector := &isolatedAccountRuntime{docker: docker, root: root, objects: objects, network: network, owner: owner, image: isolatedPKINativeImage}
			defer projector.close()
			volumes, inputs, err := prepareIsolatedNativePodVolumes(ctx, c, namespace, pod, inventory, nil, projector, log)
			if err != nil {
				t.Fatal("maintained Job original volume/security preparation failed", err)
			}
			uid, err := isolatedOpenBaoMockUUID()
			if err != nil {
				t.Fatal(err)
			}
			for _, group := range []struct {
				field string
				init  bool
			}{{"initContainers", true}, {"containers", false}} {
				for _, raw := range certIssuerObjectList(pod[group.field]) {
					container := deploymentplan.Map(raw)
					securityPod, prepared, err := manager.resolvedSecurity(ctx, pod, container)
					if err != nil {
						t.Fatal("selected native image user unavailable", err)
					}
					security, _, err := isolatedNativeJobSecurity(securityPod, prepared)
					if err != nil {
						t.Fatal("maintained native security unsupported", err)
					}
					if _, err := manager.imageConfig(ctx, deploymentplan.String(container["image"])); err != nil {
						t.Fatal(err)
					}
					expectedIDs := append([]string(nil), defaultIDs...)
					for i, field := range []string{"runAsUser", "runAsGroup"} {
						value := deploymentplan.Map(pod["securityContext"])[field]
						if override := deploymentplan.Map(container["securityContext"])[field]; override != nil {
							value = override
						}
						if value != nil {
							expectedIDs[i] = fmt.Sprint(int64(value.(float64)))
						}
					}
					expectedUser := strings.Join(expectedIDs, ":")
					if len(security) < 2 || security[0] != "--user" || security[1] != expectedUser {
						t.Fatal("native Job user differs from original declared/image policy")
					}
					values, err := isolatedDeploymentEnvironment(container, namespace, name+"-runtime", "", inputs, uid)
					if err != nil {
						t.Fatal(err)
					}
					program, err := isolatedDeploymentProgram(container)
					if err != nil {
						t.Fatal(err)
					}
					mounts, err := isolatedNativeContainerMountArgs(container, volumes)
					if err != nil {
						t.Fatal(err)
					}
					env, err := os.CreateTemp(root, "job-probe-env-")
					if err != nil {
						t.Fatal(err)
					}
					if env.Chmod(0600) != nil {
						t.Fatal("private probe env unavailable")
					}
					for _, key := range sortedMapKeys(values) {
						if _, err := fmt.Fprintf(env, "%s=%s\n", key, values[key]); err != nil {
							t.Fatal(err)
						}
					}
					if env.Close() != nil {
						t.Fatal("private probe env unavailable")
					}
					defer os.Remove(env.Name())
					args := []string{"run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", network, "--env-file", env.Name()}
					args = append(args, security...)
					args = append(args, mounts...)
					if group.init {
						// Maintained permission initializers operate only on these owned mounts.
						if len(program) == 0 || program[0] != "/bin/sh" {
							t.Fatal("unexpected native initializer probe", container["name"])
						}
						for i := range program {
							program[i] = isolatedNativeKubernetesExpansion(program[i], values)
						}
						args = append(args, "--entrypoint", program[0], deploymentplan.String(container["image"]))
						args = append(args, program[1:]...)
						initializers++
					} else {
						args = append(args, "--entrypoint", "/bin/sh", deploymentplan.String(container["image"]), "-ec", `[ "$(id -u):$(id -g)" = "$1" ]; printf 'native-identity-ok\n'`, "job-identity-probe", expectedUser)
						if deploymentplan.Map(pod["securityContext"])["runAsUser"] == nil && deploymentplan.Map(container["securityContext"])["runAsUser"] == nil {
							inherited++
						} else {
							explicit++
						}
					}
					command := exec.CommandContext(ctx, docker, args...)
					command.Stdout, command.Stderr = log, log
					if err := command.Run(); err != nil {
						t.Fatal("actual native Job identity/mount probe failed", container["name"], err)
					}
					checked++
				}
			}
			if deploymentplan.Digest(job) != original {
				t.Fatal("Job execution preparation rewrote original captured body")
			}
		})
	}
	if checked == 0 {
		t.Fatal("maintained Job policy profiles missing", checked, inherited, explicit, initializers)
	}
	if deploymentplan.Digest(inventory) != before {
		t.Fatal("native Job preparation changed original input inventory")
	}
	t.Logf("checked %d native containers across %d maintained CRL Jobs plus one explicit-owner/root-init control (%d inherited, %d explicit, %d initializers)", checked, maintainedCount, inherited, explicit, initializers)
}
