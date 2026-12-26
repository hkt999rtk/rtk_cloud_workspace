package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

type interruptedReaderBackend struct {
	completedPublicationBackend
	fail     bool
	requests int
}

func (b *interruptedReaderBackend) Write(ctx context.Context, action string, body deploymentplan.Object, dry bool) (deploymentplan.Object, error) {
	if !dry && action == "retire" {
		b.requests++
		if b.fail {
			return nil, &deploymentRuntimeError{"KUBE_UNAVAILABLE", "transient"}
		}
	}
	return b.completedPublicationBackend.Write(ctx, action, body, dry)
}

func TestExportCleanupRetains165(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, store, op, a := createStateFixture(t, env)
			e, err := startEnvironmentCreateExecution(t.Context(), cfg, a, op, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			cfg.Values["PKI_STATE_BACKEND"] = "openbao"
			cfg.Values["PKI_STATE_KV_MOUNT"] = "identities"
			cfg.Values["PKI_STATE_LEASE_DURATION"] = "30s"
			b := &interruptedReaderBackend{completedPublicationBackend: completedPublicationBackend{freshStageBackend{&normalTailE2EBackend{e: e, objects: map[string]deploymentplan.Object{}, writes: map[string]int{}}}}}
			for i := 0; i < 159; i++ {
				now := time.Now().UTC()
				e.Journal.Entries = append(e.Journal.Entries, environmentCreateJournalEntry{Key: fmt.Sprintf("prior-%d", i), Phase: "bootstrap", IntentSHA256: deploymentplan.Digest(i), StartedAt: now, CompletedAt: now, State: "completed", Receipt: mustProviderRecoveryJSON(map[string]int{"prior": i})})
			}
			if err := e.save(); err != nil {
				t.Fatal(err)
			}
			check := func(ctx context.Context, _ *deploymentplan.Plan) error { return e.Check(ctx) }
			apply := func(ctx context.Context, stage string, p *deploymentplan.Plan) error {
				return executeEnvironmentCreateStagePlan(ctx, store, e, stage, p, b, check, check, check, func(context.Context) error { return nil }, io.Discard)
			}
			ns := e.Journal.Stack + "-video-cloud"
			owner := "video-cloud-api-app-pki"
			reader := "pki-export-" + owner + "-" + e.Journal.PlanSHA256[:12]
			rid := "Deployment/" + ns + "/" + reader
			body := func(kind, name string) deploymentplan.Object {
				return deploymentplan.Object{"apiVersion": "apps/v1", "kind": kind, "metadata": deploymentplan.Object{"namespace": ns, "name": name, "labels": deploymentplan.Object{"rtk.realtek.com/stack": e.Journal.Stack, "app.kubernetes.io/managed-by": "rtk-cloud"}}, "spec": deploymentplan.Object{"replicas": float64(1), "template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "custody", "image": "example.invalid/app@sha256:" + strings.Repeat("c", 64)}}}}}}
			}
			image := "ghcr.io/hkt999rtk/rtk_video_cloud@sha256:" + strings.Repeat("c", 64)
			parent := &environmentCreatePlan{Environment: env, Stack: e.Journal.Stack, ConfigurationSHA256: deploymentplan.Digest(cfg), Bootstrap: environmentCreateBootstrapPlan{Stack: e.Journal.Stack, Environment: env, Image: image}, Release: environmentRelease{Images: map[string]environmentReleaseImage{"LKE_VIDEO_CLOUD_IMAGE": {Reference: image}}}}
			compile := func(stage string, obj deploymentplan.Object, retire bool) *deploymentplan.Plan {
				phase := "bootstrap"
				var live []deploymentplan.Object
				if retire {
					phase = "retirement"
					live = []deploymentplan.Object{obj}
				}
				defs := []deploymentplan.Definition{{Object: obj, Phase: phase, Retire: retire}}
				p, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: env, Stack: e.Journal.Stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest(cfg), ReleaseSHA256: deploymentplan.Digest(parent.Release), BindingsSHA256: environmentCreateStageBindingsSHA(stage, defs)}, defs, live)
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			serverName := owner + "." + ns + ".svc"
			material := serverSecretFixture(t, e, serverName)
			root := material.Root
			host := body("Deployment", owner)
			configurePublicationHost(host, e, owner, image, root)
			if err := apply(t.Context(), "app-intermediate-trust", compile("app-intermediate-trust", host, false)); err != nil {
				t.Fatal(err)
			}
			settings := map[string]string{"PKI_ENVIRONMENT": env, "PKI_SERVER_DOMAIN": "service", "PKI_SERVER_NAME": serverName, "PKI_SERVER_DNS_NAMES": serverName, "PKI_SERVER_ROOT_SHA256": root, "PKI_SERVER_IDENTITY_STATE": "/var/lib/video-cloud-app-service/private/server.json", "PKI_SERVER_BOOTSTRAP_REQUEST_ID": "aaaaaaaa-1111-4111-8111-111111111111:" + owner + ":server", "PKI_SERVER_BOOTSTRAP_OWNER_CLIENT_STATE": "/var/lib/video-cloud-app-service/private/client.json", "PKI_SERVER_BOOTSTRAP_OWNER_CLIENT_SUBJECT": "service:video-cloud-api", "PKI_SERVER_BOOTSTRAP_OWNER_CLIENT_ROOT_SHA256": root}
			job := body("Job", "enroll")
			job["apiVersion"] = "batch/v1"
			deploymentplan.Map(environmentPKIPod(job)["containers"].([]any)[0])["env"] = environmentCreateEnv(settings)
			for _, pair := range []struct {
				stage string
				obj   deploymentplan.Object
			}{{"server-enrollment-" + owner, job}, {"server-custody-" + owner, body("Deployment", reader)}} {
				if err := apply(t.Context(), pair.stage, compile(pair.stage, pair.obj, false)); err != nil {
					t.Fatal(err)
				}
			}
			uid := deploymentplan.String(deploymentplan.Map(b.objects[rid]["metadata"])["uid"])
			binding := &environmentCustodyBinding{ServiceRootSHA256: root, Generation: e.Journal.PlanSHA256, OpenBaoRootSHA256: strings.Repeat("b", 64), Owners: []environmentCustodyOwnerBinding{{ID: owner, Namespace: ns, ServiceAccount: owner, StorageAliases: []string{"video-cloud-api-app-service-state"}}}}
			ref := func(file string) *environmentCustodyStateReference {
				r, err := newEnvironmentCustodyStateReference(cfg, binding, ns, "video-cloud-api-app-service-state", "/var/lib/video-cloud-app-service/private/"+file+".json", root)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			proof := createServerExportProof{Certificate: environmentPreflightBytesSHA256([]byte(material.Certificate)), Reader: uid, Pod: "aaaaaaaa-1111-4111-8111-111111111111", ReplicaSet: "bbbbbbbb-1111-4111-8111-111111111111", Server: owner + "." + ns + ".svc", Client: ref("client"), State: ref("server")}
			intent := deploymentplan.Object{"owner": owner, "namespace": ns, "reader_uid": uid, "pod_uid": proof.Pod, "replicaset_uid": proof.ReplicaSet, "server_name": proof.Server, "root_sha256": root, "client_state": proof.Client, "server_state": proof.State}
			key := "server-export-" + owner
			if err := e.BeginEntry(key, "bootstrap", mustProviderRecoveryJSON(intent), time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if err := e.RecordReceipt(key, mustProviderRecoveryJSON(proof)); err != nil {
				t.Fatal(err)
			}
			if err := e.CompleteEntry(key, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			prefix := deploymentplan.Digest(e.Journal.Entries)
			stage := "retire-" + reader
			if err := e.BeginEntry(stage, "bootstrap", mustProviderRecoveryJSON(deploymentplan.Object{"resource_id": rid, "uid": uid}), time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			p := compile(stage, deploymentplan.Clone(b.objects[rid]), true)
			b.fail = true
			if err := apply(t.Context(), stage, p); err == nil || !strings.Contains(err.Error(), "KUBE_UNAVAILABLE") {
				t.Fatal("expected interrupted DELETE", err)
			}
			if err := apply(t.Context(), stage, p); err == nil || b.requests != 1 {
				t.Fatal("ordinary apply replayed in-flight")
			}
			for name, corrupt := range map[string]func([]environmentCreateJournalEntry){
				"unfinished prefix": func(x []environmentCreateJournalEntry) { x[1].State = "pending" },
				"duplicate intent":  func(x []environmentCreateJournalEntry) { x[1].Key = x[0].Key },
				"unrelated child":   func(x []environmentCreateJournalEntry) { x[166].Key = "kubernetes/another-stage" },
				"pending receipt":   func(x []environmentCreateJournalEntry) { x[165].Receipt = x[0].Receipt },
				"missing receipt":   func(x []environmentCreateJournalEntry) { x[166].State = "allocated" },
			} {
				j := e.Journal
				j.Entries = append([]environmentCreateJournalEntry(nil), j.Entries...)
				corrupt(j.Entries)
				if _, err := exportCleanupStage(&environmentCreateExecution{Journal: j}); err == nil {
					t.Fatal("unsafe history admitted", name)
				}
			}
			if got, err := exportCleanupStage(e); err != nil || got != stage {
				t.Fatal("missing stage", err)
			}
			if err := checkExportRetirementStage(e, stage, p); err != nil {
				t.Fatal(err)
			}
			leases := e.Journal.KubernetesLeases
			e.Journal.KubernetesLeases = nil
			if checkExportRetirementStage(e, stage, p) == nil {
				t.Fatal("missing child Lease admitted")
			}
			e.Journal.KubernetesLeases = leases
			orig := e.Journal.Entries[165].IntentSHA256
			e.Journal.Entries[165].IntentSHA256 = deploymentplan.Digest("wrong UID")
			if checkExportRetirementStage(e, stage, p) == nil {
				t.Fatal("changed retirement intent admitted")
			}
			e.Journal.Entries[165].IntentSHA256 = orig
			if err := verifyCleanupExport(cfg, e, binding, p); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"reader_uid", "server_name", "certificate_sha256", "client_state", "server_state"} {
				j := e.Journal
				j.Entries = append([]environmentCreateJournalEntry(nil), j.Entries...)
				changed := jsonRawObject(j.Entries[164].Receipt)
				delete(changed, field)
				j.Entries[164].Receipt = mustProviderRecoveryJSON(changed)
				if verifyCleanupExport(cfg, &environmentCreateExecution{Journal: j, Store: store}, binding, p) == nil {
					t.Fatal("incomplete export admitted", field)
				}
			}
			other := *binding
			other.Generation = strings.Repeat("f", 64)
			if verifyCleanupExport(cfg, e, &other, p) == nil {
				t.Fatal("foreign custody admitted")
			}
			frozen, err := readEnvironmentCreateStageInput(store, e, stage)
			if err != nil || frozen == nil || frozen.SHA256() != p.SHA256() {
				t.Fatal("original input", err)
			}
			v, err := reviewExportCleanup(t.Context(), e, stage, frozen, b)
			if err != nil || v.State != "present" {
				t.Fatal("review", err)
			}
			b.fail = false
			outer := e.Journal.Entries[165]
			e.Journal.Entries[165].State = "allocated"
			e.Journal.Entries[165].Receipt = mustProviderRecoveryJSON(deploymentplan.Object{"resource_id": rid, "uid": uid, "absent": true})
			if checkExportRetirementStage(e, stage, p) == nil {
				t.Fatal("premature outer receipt admitted")
			}
			e.Journal.Entries[165] = outer
			before, err := os.ReadFile(e.JournalPath)
			if err != nil {
				t.Fatal(err)
			}
			checker, err := environmentPreflightCheckerSHA256()
			if err != nil {
				t.Fatal(err)
			}
			digest := exportCleanupDigest(e, checker, v)
			path := filepath.Join(e.Directory, "cleanup-source-"+digest+".json")
			interrupted := errors.New("stopped before outer receipt")
			calls := 0
			run := func(review string) error {
				return reconcileExportCleanup(t.Context(), e, stage, frozen, b, review, func(ctx context.Context) error {
					calls++
					if err := apply(ctx, stage, frozen); err != nil {
						return err
					}
					return interrupted
				})
			}
			if run("") != nil || run(deploymentplan.Digest("stale")) == nil || calls != 0 || b.requests != 1 {
				t.Fatal("unreviewed deletion")
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("review wrote an archive")
			}
			if err := run(digest); !errors.Is(err, interrupted) {
				t.Fatal("resume", err)
			}
			archived, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, archived) {
				t.Fatal("parent failure not preserved", err)
			}
			// Interruption between child completion and the final parent receipt.
			recorded, err := reviewExportCleanup(t.Context(), e, stage, frozen, b)
			if err != nil || recorded.State != "recorded" || b.requests != 2 {
				t.Fatal("recorded cleanup", err)
			}
			if err := finishExportCleanup(t.Context(), e, stage, p, b, deploymentplan.Digest("changed")); err == nil {
				t.Fatal("prefix drift accepted")
			}
			if run(digest) == nil || calls != 1 {
				t.Fatal("replayed stale review")
			}
			if err := run(exportCleanupDigest(e, checker, recorded)); err != nil || calls != 1 {
				t.Fatal("finish", err)
			}
			if got := deploymentplan.Digest(e.Journal.Entries[:165]); got != prefix || len(e.Journal.Entries) != 167 || e.Journal.Entries[165].State != "completed" || e.Journal.Entries[166].State != "completed" {
				t.Fatal("lost prefix or retirement evidence")
			}
			if _, err := exportCleanupStage(e); err == nil {
				t.Fatal("accepted a second cleanup")
			}
			if len(b.writes) != 3 || b.writes[rid] != 2 || b.writes["Job/"+ns+"/enroll"] != 1 || b.requests != 2 {
				t.Fatal("repeated allocation, enrollment or delete", b.writes, b.requests)
			}
			t.Run("recover-server-secret-retains-167", func(t *testing.T) { testServerSecretRecovery(t, cfg, e, parent, frozen, binding, b, material, owner) })
		})
	}
}

func TestExportCleanupDryRunRetriesOnly(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic string
		dry              bool
		want             int
	}{{"dry", "Service Unavailable", true, 3}, {"real", "Service Unavailable", false, 1}, {"denied", "Forbidden", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			calls := deploymentRuntimeTestKubectl(t, `cat >> "$RTK_CLEANUP_BODY"
printf '%s' "$RTK_CLEANUP_FAILURE" >&2; exit 1
`)
			if err := os.Symlink(os.Getenv("RTK_CLOUD_KUBECTL"), filepath.Join(dir, "kubectl")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			path := filepath.Join(dir, "body")
			t.Setenv("RTK_CLEANUP_BODY", path)
			t.Setenv("RTK_CLEANUP_FAILURE", tc.diagnostic)
			config, _ := yaml.Marshal(frozenKubernetesFixture(t))
			backend, err := newEnvironmentKubernetesBackend(string(config), "dev")
			if err != nil {
				t.Fatal(err)
			}
			_, err = backend.retire(t.Context(), deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": "reader", "namespace": "video-cloud-dev-video-cloud", "uid": "aaaaaaaa-1111-4111-8111-111111111111", "resourceVersion": "17"}}, tc.dry)
			if err == nil || deploymentRuntimeCallCount(t, calls) != tc.want {
				t.Fatal("incorrect retry count", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil || strings.Count(string(raw), `"resourceVersion":"17"`) != tc.want || strings.Count(string(raw), `"uid":"aaaaaaaa-1111-4111-8111-111111111111"`) != tc.want || tc.dry && strings.Count(string(raw), `"dryRun":["All"]`) != tc.want {
				t.Fatal("lost version or dry run precondition")
			}
		})
	}
}

func TestExportCleanupWatchReadback(t *testing.T) {
	for _, mode := range []string{"absent", "replaced", "forbidden", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			calls := deploymentRuntimeTestKubectl(t, `case " $* " in
  *" wait "*) if [ "$WATCH_TEST" = forbidden ]; then echo Forbidden >&2; else echo 'Service Unavailable' >&2; fi; exit 1 ;;
  *" get "*) if [ "$WATCH_TEST" = replaced ]; then printf '%s' "$WATCH_BODY"; fi; exit 0 ;;
  *) exit 1 ;;
esac
`)
			t.Setenv("WATCH_TEST", mode)
			t.Setenv("PATH", filepath.Dir(os.Getenv("RTK_CLOUD_KUBECTL"))+string(os.PathListSeparator)+os.Getenv("PATH"))
			config, _ := yaml.Marshal(frozenKubernetesFixture(t))
			b, err := newEnvironmentKubernetesBackend(string(config), "dev")
			if err != nil {
				t.Fatal(err)
			}
			b.RolloutTimeout = time.Minute
			name := "pki-export-video-cloud-api-app-pki-9123d3d03300"
			if mode == "unrelated" {
				name = "another-deployment"
			}
			obj := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": name, "namespace": "video-cloud-dev-video-cloud", "uid": "other"}}
			t.Setenv("WATCH_BODY", string(mustProviderRecoveryJSON(obj)))
			r := deploymentplan.Resource{ID: deploymentplan.ID(obj), Action: "retire", Phase: "retirement", UID: "original", Desired: obj, Baseline: obj}
			err = b.Wait(t.Context(), r)
			want := 2
			if mode == "forbidden" || mode == "unrelated" {
				want = 1
			}
			if (err == nil) != (mode == "absent") || deploymentRuntimeCallCount(t, calls) != want {
				t.Fatal("watch readback", err)
			}
		})
	}
}

func TestExportCleanupScope(t *testing.T) {
	sha := strings.Repeat("a", 64)
	for _, args := range [][]string{
		{"--environment", "prod", "--parent-plan-sha256", sha},
		{"--environment", "staging", "--parent-plan-sha256", sha, "--execute", "--review-sha256", sha, "--confirm", "video-cloud-dev"},
		{"--environment", "dev", "--parent-plan-sha256", sha, "--execute", "--confirm", "video-cloud-dev"},
		{"--environment", "staging", "--parent-plan-sha256", sha, "--review-sha256", sha},
	} {
		for _, cmd := range []string{"recover-create-cleanup", serverSecretRecoveryCommand} {
			if runDeployment(append([]string{cmd}, args...)) == nil {
				t.Fatal("invalid recovery arguments accepted", cmd)
			}
		}
	}
}
