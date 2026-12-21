package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestDevHealthRegistrationReferences(t *testing.T) {
	const ns = "video-cloud-dev-video-cloud"
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{
		"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "pki-identities",
	}}
	for _, role := range []string{"MQTT_FOUNDATION", "SHADOW_WORKER", "OTA_SERVICE", "VIDEO_STORAGE_SERVICE", "WEBRTC_SERVICE"} {
		cfg.Values[role+"_REGISTRATION_ENABLED"] = "true"
	}
	products, err := environmentCreateProductIdentityIntent(cfg)
	if err != nil || len(products) != 5 {
		t.Fatal(products, err)
	}
	for _, p := range products {
		t.Run(p.Subject, func(t *testing.T) {
			type obj = deploymentplan.Object
			id := environmentCustodyProductWorkload(strings.TrimPrefix(p.Subject, "service:"))
			name := strings.TrimPrefix(id, "video-cloud-")
			secret := strings.TrimPrefix(p.ID, "Secret/"+ns+"/")
			state := environmentCreateServiceState + "/private/client.json"
			binding := &environmentCustodyBinding{Generation: strings.Repeat("a", 64), ServiceRootSHA256: strings.Repeat("b", 64), Owners: []environmentCustodyOwnerBinding{{
				ID: id, Namespace: ns, ServiceAccount: id, StorageAliases: []string{p.Claim}, Clients: []environmentCustodyClientBinding{{Subject: p.Subject, StatePath: state}},
			}}}
			prefix := "dev/" + binding.Generation + "/" + id
			env := environmentCreateEnv(map[string]string{
				"PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "pki-identities", "PKI_STATE_RECORD_PREFIX": prefix,
				"PKI_STATE_OPENBAO_ROLE": environmentCustodyRoleName(prefix), "PKI_ENVIRONMENT": "dev",
				"PKI_REGISTRATION_ROOT_SHA256": binding.ServiceRootSHA256, "PKI_REGISTRATION_IDENTITY_STATE": state,
				"PKI_REGISTRATION_RENEWAL_URL":    "https://certissuer." + ns + ".svc:18445",
				"PKI_REGISTRATION_CONTROLLER_URL": "https://pki-controller." + ns + ".svc:18446",
			})
			for prefix, service := range map[string]string{"PKI_REGISTRATION_CONTROLLER": "pki-controller", "PKI_REGISTRATION_RENEWAL": "certissuer"} {
				env = append(env, environmentCreateEnv(map[string]string{prefix + "_SERVER_PKI_NAME": service + "." + ns + ".svc", prefix + "_SERVER_PKI_ROOT_SHA256": binding.ServiceRootSHA256, prefix + "_TLS_CA": "/run/pki-registration-service-trust/root.pem"})...)
			}
			container := obj{"name": name, "command": []any{"/app/" + name}, "image": "test", "env": env,
				"volumeMounts": []any{
					obj{"name": "pki-registration-state", "mountPath": environmentCreateServiceState},
					obj{"name": "pki-registration-service-trust", "mountPath": "/run/pki-registration-service-trust", "readOnly": true},
					obj{"name": "platform-service-identity", "mountPath": "/etc/video_cloud/platform-service", "readOnly": true}}}
			spec := obj{"serviceAccountName": id, "containers": []any{container}, "volumes": []any{
				obj{"name": "pki-registration-state", "emptyDir": obj{"medium": "Memory"}},
				obj{"name": "pki-registration-service-trust", "configMap": obj{"name": "pki-create-service-trust"}},
				obj{"name": "platform-service-identity", "secret": obj{"secretName": secret}}}}
			object := func(kind, n, parentKind, parent string) obj {
				meta := obj{"name": n, "namespace": ns, "uid": n + "-uid"}
				if parent != "" {
					meta["ownerReferences"] = []any{obj{"controller": true, "kind": parentKind, "name": parent, "uid": parent + "-uid"}}
				}
				s := deploymentplan.Clone(spec)
				if kind != "Pod" {
					s = obj{"template": obj{"spec": s}}
				}
				return obj{"kind": kind, "metadata": meta, "spec": s}
			}
			pod := object("Pod", "pod", "ReplicaSet", "rs")
			items := []obj{pod, object("ReplicaSet", "rs", "Deployment", id), object("Deployment", id, "", "")}
			check := func(want bool, list []obj) {
				t.Helper()
				refs, err := registrationClientReferences(cfg, binding, list)
				if err != nil || refs[p.ID] != want {
					t.Fatalf("client reference %v, want active=%t: %v", refs, want, err)
				}
				all, err := runtimeSecretReferenceIndex("video-cloud-dev", list)
				if err != nil || !all[p.ID] {
					t.Fatal("original reference was lost", err)
				}
			}
			check(false, items)
			binding.Owners[0].StorageAliases = nil
			check(true, items)
			binding.Owners[0].StorageAliases = []string{p.Claim}
			check(true, append(items, object("Pod", "unrelated", "", "")))
			for _, change := range []func(obj, obj){
				func(s, c obj) { managedNamedField(c["env"], "PKI_STATE_BACKEND")["value"] = "file" },
				func(s, c obj) { managedNamedField(c["env"], "PKI_STATE_OPENBAO_ROLE")["value"] = "wrong" },
				func(s, c obj) {
					c["env"] = append(certIssuerObjectList(c["env"]), obj{"name": "EXTRA", "valueFrom": obj{"secretKeyRef": obj{"name": secret, "key": "client.crt"}}})
				},
				func(s, c obj) { s["containers"] = []any{c, obj{"name": "sidecar"}} },
				func(s, c obj) { managedNamedField(s["volumes"], "pki-registration-state")["emptyDir"] = obj{} },
				func(s, c obj) { managedNamedField(c["volumeMounts"], "pki-registration-state")["mountPath"] = "/wrong" },
				func(s, c obj) {
					managedNamedField(c["env"], "PKI_REGISTRATION_RENEWAL_SERVER_PKI_ROOT_SHA256")["value"] = "wrong"
				},
				func(s, c obj) {
					managedNamedField(s["volumes"], "pki-registration-service-trust")["configMap"] = obj{"name": "wrong"}
				},
				func(s, c obj) {
					deploymentplan.Map(managedNamedField(s["volumes"], "platform-service-identity")["secret"])["items"] = []any{obj{"key": "client.crt", "path": "other.crt"}}
				},
				func(s, c obj) { c["image"] = "different" },
				func(s, c obj) { managedNamedField(c["volumeMounts"], "platform-service-identity")["readOnly"] = false },
			} {
				modified := deploymentplan.Clone(pod)
				s := deploymentplan.Map(modified["spec"])
				change(s, managedNamedField(s["containers"], name))
				check(true, []obj{modified, items[1], items[2]})
			}
			meta := deploymentplan.Map(pod["metadata"])
			deploymentplan.Map(certIssuerObjectList(meta["ownerReferences"])[0])["uid"] = "replaced"
			check(true, items)
		})
	}
}

func TestDevHealthQueuePreservesFailuresAndDrains(t *testing.T) {
	h := &devHealthChecks{slots: make(chan struct{}, 2)}
	var running, completed atomic.Int32
	barrier := make(chan struct{})
	for i := range 5 {
		h.submit(t.Context(), func() error {
			if running.Add(1) > 2 {
				t.Error("exceeded limit")
			}
			defer running.Add(-1)
			if i < 2 {
				<-barrier
			}
			completed.Add(1)
			if i%2 == 0 {
				return errors.New("invalid evidence")
			}
			return nil
		})
		if i == 1 {
			close(barrier)
		}
	}
	if got := h.finish(); len(got) != 3 || completed.Load() != 5 || running.Load() != 0 {
		t.Fatalf("lost result %v, completed %v", got, completed.Load())
	}
}

func TestDevHealthDiscoveryScopedToInvocation(t *testing.T) {
	r := newDeploymentCheckRuntime(t.Context(), "dev")
	r.devHealth = &devHealthChecks{}
	reads := 0
	r.custodyReader = &maintenanceRuntime{
		commandOverride: func(context.Context, []byte, ...string) ([]byte, error) {
			reads++
			return []byte(`{"items":[{"kind":"Pod","metadata":{"namespace":"ns","name":"p","uid":"original"}}]}`), nil
		},
		readOverride: func(context.Context, string) (deploymentplan.Object, error) { return nil, errors.New("changed owner") },
	}
	for range 2 {
		p, err := r.healthDiscoveryReader().read(t.Context(), "Pod/ns/p")
		if err != nil || deploymentplan.Map(p["metadata"])["uid"] != "original" {
			t.Fatal(p, err)
		}
	}
	if _, err := r.custodyReader.read(t.Context(), "Pod/ns/p"); err == nil || reads != 1 {
		t.Fatal("discovery masked owner change or repeated inventory")
	}
	r.devHealth = &devHealthChecks{}
	r.healthDiscoveryReader()
	if reads != 2 {
		t.Fatal("discovery reused across invocations")
	}
}

func TestDevHealthDeadlineClassification(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	r := newDeploymentCheckRuntime(ctx, "dev")
	r.devHealth = &devHealthChecks{}
	_, err := r.kubectl(false, "get", "pods")
	if got := deploymentCheckFailure("pki.runtime", err).Code; got != "CHECK_TIMEOUT" {
		t.Fatal(got)
	}
	r = newDeploymentCheckRuntime(t.Context(), "dev")
	r.devHealth = &devHealthChecks{}
	if got := r.readFailure(ctx, nil, ctx.Err(), false).CheckCode(); got != "KUBE_TIMEOUT" {
		t.Fatal(got)
	}
}

func TestDevJobStartBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	h := newDevHealthChecks(ctx, 3)
	acquire := func(reader bool) func() {
		t.Helper()
		release, err := h.acquireJobStart(ctx, nil, reader)
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	blocked := func(reader bool) {
		t.Helper()
		waiting, stop := context.WithTimeout(ctx, 25*time.Millisecond)
		defer stop()
		if release, err := h.acquireJobStart(waiting, nil, reader); release != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("unexpected startup admission", err)
		}
	}
	first, second := acquire(true), acquire(true)
	blocked(true) // A third reader must leave the last slot for inspection.
	third := acquire(false)
	blocked(false)
	first()
	first() // Ready, criteria and deferred cleanup may all release the same start.
	fourth := acquire(false)
	blocked(true) // Cancellation after taking the reader slot must return it.
	if len(h.crlStarts) != 1 {
		t.Fatal("reader slot leaked")
	}
	second()
	third()
	fourth()
	if h.peakStarts != 3 || h.starting != 0 || len(h.starts) != 0 || len(h.crlStarts) != 0 {
		t.Fatal("shared budget did not drain")
	}
}
