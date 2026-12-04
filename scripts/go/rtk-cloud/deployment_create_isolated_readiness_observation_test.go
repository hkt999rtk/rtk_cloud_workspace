package main

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The API still exposes an owned workload when its actual readiness changes.
// This tests the observation boundary, without starting a modeled application.
func TestIsolatedNativeAPIObservesReadinessLoss(t *testing.T) {
	for _, state := range []string{"probe-503", "probe-recovered-desired-change", "probe-recovered-input-change", "owned-cid-exited", "pending"} {
		t.Run(state, func(t *testing.T) {
			m, g, records := isolatedNativeCurrentObservationFixture(t, false, state == "probe-recovered-input-change")
			parts := strings.Split(g.ID, "/")
			writer := &isolatedAccountRuntime{objects: m.c.objects}
			podPath := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
			rsPath := filepath.Join(m.c.objects, "ReplicaSet_"+parts[1]+"_"+g.ReplicaName+".json")
			var originalPod deploymentplan.Object
			if readExecutionJSON(podPath, &originalPod) != nil {
				t.Fatal("original Pod unavailable")
			}
			var status atomic.Int32
			status.Store(http.StatusOK)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(int(status.Load())) }))
			defer server.Close()
			container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])[0])
			container["readinessProbe"] = deploymentplan.Object{"httpGet": deploymentplan.Object{"path": "/readyz", "port": float64(12345)}}
			originalPod["spec"] = deploymentplan.Clone(environmentPKIPod(g.Object))
			if writer.writeObject(podPath, originalPod) != nil || writer.writeObject(rsPath, isolatedNativeReplicaObservation(g)) != nil || writer.writeObject(filepath.Join(m.c.objects, "Deployment_"+parts[1]+"_"+parts[2]+".json"), g.Object) != nil {
				t.Fatal("original observation update failed")
			}
			g.Targets[12345] = strings.TrimPrefix(server.URL, "http://")
			_, originalInputs, originalSnapshot, err := m.load(parts[0], parts[1], parts[2])
			if err != nil {
				t.Fatal("original HTTP-probe generation unavailable", err)
			}
			g.Inputs, g.Snapshot = originalInputs, originalSnapshot
			writeRecords := func() {
				t.Helper()
				raw, err := json.Marshal(records)
				if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
					t.Fatal("native inspection fixture unavailable", err)
				}
			}
			writeRecords()
			if err := m.VerifyInventory(t.Context(), "Deployment", parts[1], parts[2]); err != nil {
				t.Fatal("original Ready observation unavailable", err)
			}
			originalIDs := deploymentplan.Digest(g.Containers)
			originalParent := deploymentplan.Clone(g.Object)
			switch state {
			case "probe-503", "probe-recovered-desired-change", "probe-recovered-input-change":
				status.Store(http.StatusServiceUnavailable)
			case "owned-cid-exited":
				records[g.Containers["app"].ID][3], records[g.Containers["app"].ID][5] = false, float64(137)
				writeRecords()
			case "pending":
				if os.Remove(podPath) != nil || os.Remove(rsPath) != nil {
					t.Fatal("pending slots unavailable")
				}
				g.PodPublished, g.ReplicaPublished = false, false
				g.Containers, g.Initializers, g.Sandbox = map[string]isolatedDeploymentContainer{}, map[string]isolatedDeploymentContainer{}, ""
			}
			for range 2 {
				if err := m.VerifyInventory(t.Context(), "Deployment", parts[1], parts[2]); err != nil {
					t.Fatal("legal native lifecycle became an API access failure", err)
				}
			}
			var parent deploymentplan.Object
			if readExecutionJSON(filepath.Join(m.c.objects, "Deployment_"+parts[1]+"_"+parts[2]+".json"), &parent) != nil {
				t.Fatal("original parent unreadable")
			}
			if deploymentplan.Map(parent["metadata"])["uid"] != g.UID || deploymentplan.Map(parent["status"])["availableReplicas"] != float64(0) || deploymentplan.Map(parent["status"])["readyReplicas"] != float64(0) {
				t.Fatal("API retained stale positive readiness", parent["status"])
			}
			delete(parent, "status")
			delete(originalParent, "status")
			if deploymentplan.Digest(parent) != deploymentplan.Digest(originalParent) {
				t.Fatal("negative or pending read changed the original controller body")
			}
			if state == "pending" {
				for _, p := range []string{podPath, rsPath} {
					if _, err := os.Lstat(p); !os.IsNotExist(err) {
						t.Fatal("read created an unpublished child", p, err)
					}
				}
				return
			}
			var observed deploymentplan.Object
			if readExecutionJSON(podPath, &observed) != nil {
				t.Fatal("original Pod unreadable")
			}
			if deploymentplan.Digest(deploymentplan.Projection(observed)) != deploymentplan.Digest(deploymentplan.Projection(originalPod)) || deploymentplan.Digest(g.Containers) != originalIDs {
				t.Fatal("readiness observation changed original identity, spec or process binding")
			}
			for _, raw := range certIssuerObjectList(deploymentplan.Map(observed["status"])["conditions"]) {
				c := deploymentplan.Map(raw)
				if c["type"] == "Ready" && c["status"] == "True" {
					t.Fatal("API retained stale Pod Ready")
				}
			}
			app := managedNamedField(deploymentplan.Map(observed["status"])["containerStatuses"], "app")
			if app["ready"] != false || app["containerID"] != "docker://"+g.Containers["app"].ID {
				t.Fatal("original container state lost", app)
			}
			if state == "owned-cid-exited" && (deploymentplan.Map(deploymentplan.Map(app["state"])["terminated"])["exitCode"] != float64(137) || deploymentplan.Map(observed["status"])["phase"] != "Running") {
				t.Fatal("actual original process exit or default Always Pod phase was hidden", observed["status"])
			}
			if state == "probe-recovered-desired-change" {
				path := filepath.Join(m.c.objects, "Deployment_"+parts[1]+"_"+parts[2]+".json")
				var desired deploymentplan.Object
				if readExecutionJSON(path, &desired) != nil {
					t.Fatal("original controller unavailable")
				}
				c := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(desired)["containers"])[0])
				c["env"] = append(certIssuerObjectList(c["env"]), deploymentplan.Object{"name": "NEW_DESIRED_SETTING", "value": "pending-official-write"})
				if writer.writeObject(path, desired) != nil {
					t.Fatal("new desired template unavailable")
				}
			}
			if state == "probe-recovered-input-change" {
				path := filepath.Join(m.c.objects, "ConfigMap_"+parts[1]+"_native-observer-config.json")
				var desired deploymentplan.Object
				if readExecutionJSON(path, &desired) != nil {
					t.Fatal("original captured input unavailable")
				}
				deploymentplan.Map(desired["data"])["value"] = "pending-input-generation"
				if writer.writeObject(path, desired) != nil {
					t.Fatal("new desired input unavailable")
				}
			}
			status.Store(http.StatusOK)
			if err := m.VerifyInventory(t.Context(), "Deployment", parts[1], parts[2]); err != nil {
				t.Fatal("original negative observation became unreadable", err)
			}
			wantReady := state == "probe-503"
			if readExecutionJSON(podPath, &observed) != nil || managedNamedField(deploymentplan.Map(observed["status"])["containerStatuses"], "app")["ready"] != wantReady {
				t.Fatal("current native recovery differs from exact retained generation", observed["status"])
			}
			if readExecutionJSON(filepath.Join(m.c.objects, "Deployment_"+parts[1]+"_"+parts[2]+".json"), &parent) != nil || (deploymentplan.Map(parent["status"])["availableReplicas"] == float64(1)) != wantReady {
				t.Fatal("controller recovery claimed another desired template or missed healthy original", parent["status"])
			}
		})
	}
}

func TestIsolatedNativeAPIStillRejectsForeignProcessEvidence(t *testing.T) {
	for _, field := range []struct {
		name  string
		index int
		value any
	}{{"image-id", 1, "sha256:" + strings.Repeat("f", 64)}, {"image", 2, "foreign/image@sha256:" + strings.Repeat("f", 64)}, {"start", 4, "2026-11-23T00:00:00Z"}, {"owner", 6, "foreign-owner"}, {"deployment-owner", 7, "foreign-controller"}, {"template", 8, "foreign-template"}, {"network", 9, "foreign-network"}} {
		t.Run(field.name, func(t *testing.T) {
			m, g, records := isolatedNativeCurrentObservationFixture(t, false)
			records[g.Containers["app"].ID][field.index] = field.value
			raw, err := json.Marshal(records)
			if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
				t.Fatal(err)
			}
			parts := strings.Split(g.ID, "/")
			p := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
			before, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if m.VerifyInventory(t.Context(), "Deployment", parts[1], parts[2]) == nil {
				t.Fatal("foreign native identity became a legal readiness loss")
			}
			after, err := os.ReadFile(p)
			if err != nil || string(before) != string(after) {
				t.Fatal("foreign identity refusal mutated original observation", err)
			}
		})
	}
}

func TestIsolatedNativeInitialAPIObservesReadinessLoss(t *testing.T) {
	for _, role := range []string{"account-manager", "pki-controller"} {
		for _, state := range []string{"probe-down", "owned-cid-exited"} {
			t.Run(role+"/"+state, func(t *testing.T) {
				m, g, _ := isolatedNativeCurrentObservationFixture(t, false)
				namespace := "video-cloud-dev-account-manager"
				image, config := isolatedAccountNativeImage, isolatedAccountNativeConfig
				if role == "pki-controller" {
					namespace = "video-cloud-dev-video-cloud"
					image, config = isolatedPKINativeImage, isolatedPKINativeConfig
				}
				deploymentplan.Map(g.Object["metadata"])["name"], deploymentplan.Map(g.Object["metadata"])["namespace"] = role, namespace
				g.ID = deploymentplan.ID(g.Object)
				g.PodName, g.ReplicaName = role+"-isolated-0", role+"-isolated"
				g.Template = ""
				pod := environmentPKIPod(g.Object)
				delete(pod, "initContainers")
				c := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
				c["image"] = image
				app := g.Containers["app"]
				app.Image, app.ImageID = image, config
				g.Containers = map[string]isolatedDeploymentContainer{"app": app}
				g.Initializers = map[string]isolatedDeploymentContainer{}
				writer := &isolatedAccountRuntime{objects: m.c.objects}
				ns := deploymentplan.Object{"apiVersion": "v1", "kind": "Namespace", "metadata": deploymentplan.Object{"name": namespace, "uid": "original-initial-namespace"}}
				inputs := map[string]deploymentplan.Object{deploymentplan.ID(ns): ns}
				var serverCertificate tls.Certificate
				if role == "pki-controller" {
					_, _, transport, _, _ := activeTransportFixture(t)
					identity := transport.Identities[role]
					var err error
					serverCertificate, err = tls.X509KeyPair([]byte(identity.Certificate), []byte(identity.Key))
					if err != nil {
						t.Fatal(err)
					}
					secret := environmentCreateSecret(namespace, "pki-create-"+role+"-transport", map[string]string{"tls.crt": identity.Certificate, "tls.key": identity.Key, "ca.crt": transport.CACert}).Object
					deploymentplan.Map(secret["metadata"])["uid"] = "original-initial-transport"
					inputs[deploymentplan.ID(secret)] = secret
				}
				for _, o := range inputs {
					meta := deploymentplan.Map(o["metadata"])
					if writer.writeObject(filepath.Join(m.c.objects, deploymentplan.String(o["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"), o) != nil {
						t.Fatal("initial input unavailable")
					}
				}
				observed, err := isolatedNativePodObservation(g)
				if err != nil {
					t.Fatal(err)
				}
				observed["status"] = deploymentplan.Object{"phase": "Running", "conditions": []any{deploymentplan.Object{"type": "Ready", "status": "True"}}, "containerStatuses": []any{deploymentplan.Object{"name": "app", "image": image, "imageID": config, "containerID": "docker://" + app.ID, "ready": true, "state": deploymentplan.Object{"running": deploymentplan.Object{"startedAt": app.StartedAt}}}}}
				for _, o := range []deploymentplan.Object{g.Object, isolatedNativeReplicaObservation(g), observed} {
					meta := deploymentplan.Map(o["metadata"])
					if writer.writeObject(filepath.Join(m.c.objects, deploymentplan.String(o["kind"])+"_"+namespace+"_"+deploymentplan.String(meta["name"])+".json"), o) != nil {
						t.Fatal("initial original slot unavailable")
					}
				}
				source := &isolatedAccountRuntime{docker: m.docker, root: m.root, objects: m.c.objects, network: m.c.foundationNetwork, owner: m.c.foundationOwner, stack: "video-cloud-dev", image: image, original: "captured-original", replicaUID: g.ReplicaUID, podUID: g.PodUID, container: app.ID, imageID: config, startedAt: app.StartedAt, deploymentUID: g.UID}
				source.captureNativeInputs(g.Object, inputs)
				var status atomic.Int32
				status.Store(http.StatusServiceUnavailable)
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(int(status.Load()))
					_, _ = w.Write([]byte(`{"status":"ok"}`))
				}))
				if role == "pki-controller" {
					server.TLS = &tls.Config{Certificates: []tls.Certificate{serverCertificate}, MinVersion: tls.VersionTLS12}
					server.StartTLS()
				} else {
					server.Start()
				}
				defer server.Close()
				target := strings.TrimPrefix(strings.TrimPrefix(server.URL, "http://"), "https://")
				source.target = target
				if role == "pki-controller" && state == "probe-down" {
					source.target = ""
				}
				data := []any{app.ID, config, image, state != "owned-cid-exited", app.StartedAt, float64(137), source.owner, g.UID, nil, source.network, "10001:10001"}
				raw, err := json.Marshal(data)
				if err != nil || os.WriteFile(filepath.Join(m.root, "initial-state.json"), raw, 0600) != nil {
					t.Fatal(err)
				}
				script := `#!/usr/bin/env python3
import json,os,sys
with open(os.path.join(os.path.dirname(__file__),'initial-state.json')) as f:s=json.load(f)
a=sys.argv[1:]
if len(a)==5 and a[:3]==['network','inspect','--format'] and a[4]==s[9]:print(s[6]+'|true')
elif len(a)==4 and a[:2]==['inspect','--format'] and a[3]==s[0]:
 if '.State.ExitCode' in a[2]:print(json.dumps(s))
 else:print(json.dumps([s[0],s[1],s[2],s[3],s[4],s[6],s[9],s[10],s[7]]))
else:sys.exit(19)
`
				if os.WriteFile(m.docker, []byte(script), 0700) != nil {
					t.Fatal("initial inspection adapter unavailable")
				}
				m.active = map[string]*isolatedDeploymentGeneration{}
				if role == "account-manager" {
					m.initialAccount = source
				} else {
					m.initialPKI = map[string]*isolatedPKIRuntime{role: {isolatedAccountRuntime: source, name: role}}
				}
				for range 2 {
					if err := m.VerifyInventory(t.Context(), "Deployment", namespace, role); err != nil {
						t.Fatal("initial owned lifecycle became API access error", err)
					}
				}
				var after deploymentplan.Object
				if readExecutionJSON(filepath.Join(m.c.objects, "Pod_"+namespace+"_"+g.PodName+".json"), &after) != nil {
					t.Fatal("initial Pod unreadable")
				}
				if deploymentplan.Digest(deploymentplan.Projection(after)) != deploymentplan.Digest(deploymentplan.Projection(observed)) {
					t.Fatal("initial demotion changed original identity/spec")
				}
				actual := managedNamedField(deploymentplan.Map(after["status"])["containerStatuses"], "app")
				if actual["ready"] != false || actual["containerID"] != "docker://"+app.ID {
					t.Fatal("initial original state lost")
				}
				if state == "owned-cid-exited" && (deploymentplan.Map(deploymentplan.Map(actual["state"])["terminated"])["exitCode"] != float64(137) || deploymentplan.Map(after["status"])["phase"] != "Running") {
					t.Fatal("initial native exit or default Always Pod phase hidden")
				}
				status.Store(http.StatusOK)
				source.target = target
				for range 2 {
					if err := m.VerifyInventory(t.Context(), "Deployment", namespace, role); err != nil {
						t.Fatal("initial retained recovery is unreadable", err)
					}
				}
				if readExecutionJSON(filepath.Join(m.c.objects, "Pod_"+namespace+"_"+g.PodName+".json"), &after) != nil || managedNamedField(deploymentplan.Map(after["status"])["containerStatuses"], "app")["ready"] != (state == "probe-down") {
					t.Fatal("initial recovery differs from actual original process", after["status"])
				}
			})
		}
	}
}
