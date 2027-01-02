package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func registrationTestPod(d deploymentplan.Object) deploymentplan.Object {
	type obj = deploymentplan.Object
	return obj{"kind": "Pod", "metadata": obj{"name": "account-pod", "namespace": deploymentplan.Map(d["metadata"])["namespace"], "uid": "a1234567-0000-4000-8000-000000000001", "ownerReferences": []any{obj{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": "account-rs", "uid": "rs", "controller": true}}}, "spec": deploymentplan.Clone(environmentPKIPod(d)), "status": obj{"phase": "Running", "conditions": []any{obj{"type": "Ready", "status": "True"}}}}
}
func registrationTestRS(uid string) deploymentplan.Object {
	type obj = deploymentplan.Object
	return obj{"metadata": obj{"uid": "rs", "ownerReferences": []any{obj{"apiVersion": "apps/v1", "kind": "Deployment", "name": "account-manager", "uid": uid, "controller": true}}}}
}

func TestRegistrationSyncMountedFile(t *testing.T) {
	for _, managed := range []bool{false, true} {
		f := newRegistrationPublicHealthFixture(t)
		account := f.account
		path := accountRegistrationCRLBundlePath
		if !managed {
			account = newRegistrationFixture(t).account
			path = staticRegistrationCRLPath
		}
		ns := "video-cloud-dev-account-manager"
		pod := registrationTestPod(account)
		rs := registrationTestRS(deploymentplan.String(deploymentplan.Map(account["metadata"])["uid"]))
		read := func(ctx context.Context, id string) (deploymentplan.Object, error) {
			switch id {
			case deploymentplan.ID(account):
				return account, nil
			case "ReplicaSet/" + ns + "/account-rs":
				return rs, nil
			case deploymentplan.ID(pod):
				return pod, nil
			}
			t.Fatal("unexpected read", id)
			return nil, nil
		}
		cmd := func(ctx context.Context, args ...string) ([]byte, error) {
			if args[2] == "get" {
				return json.Marshal(map[string]any{"items": []any{pod}})
			}
			if strings.Join(args, " ") != "-n "+ns+" exec pod/account-pod -c app -- cat "+path {
				t.Fatal("unexpected command", args)
			}
			return f.public, nil
		}
		checked := func() error {
			raw, _, err := mountedRegistrationCRL(t.Context(), ns, account, read, cmd)
			if err == nil && !bytes.Equal(raw, f.public) {
				t.Fatal("wrong file")
			}
			return err
		}
		if err := checked(); err != nil {
			t.Fatal(managed, err)
		}
		rs = registrationTestRS("foreign")
		if checked() == nil {
			t.Fatal("foreign owner accepted")
		}
		rs = registrationTestRS(deploymentplan.String(deploymentplan.Map(account["metadata"])["uid"]))
		app := managedNamedField(deploymentplan.Map(pod["spec"])["containers"], "app")
		deploymentplan.Map(certIssuerObjectList(app["volumeMounts"])[0])["subPath"] = "other"
		if checked() == nil {
			t.Fatal("mount drift accepted")
		}
	}
}

func TestRegistrationSyncRejectsUnsafeMounts(t *testing.T) {
	type obj = deploymentplan.Object
	base := newRegistrationFixture(t).account
	for _, name := range []string{"no app", "duplicate env", "indirect path", "wrong path", "missing mount", "writable", "masked file", "duplicate volumes", "wrong Secret", "partial Secret", "optional"} {
		t.Run(name, func(t *testing.T) {
			account := deploymentplan.Clone(base)
			spec := environmentPKIPod(account)
			app := managedNamedField(spec["containers"], "app")
			field := managedNamedField(app["env"], "ACCOUNT_MANAGER_SERVICE_REGISTRATION_CLIENT_CRL")
			var mount obj
			for _, v := range certIssuerObjectList(app["volumeMounts"]) {
				if deploymentplan.Map(v)["mountPath"] == "/etc/rtk-account-manager/service-registration" {
					mount = deploymentplan.Map(v)
				}
			}
			secret := deploymentplan.Map(managedNamedField(spec["volumes"], deploymentplan.String(mount["name"]))["secret"])
			switch name {
			case "no app":
				spec["containers"] = nil
			case "duplicate env":
				app["env"] = []any{field, field}
			case "indirect path":
				field["valueFrom"] = obj{}
			case "wrong path":
				field["value"] = "/tmp/file"
			case "missing mount":
				app["volumeMounts"] = nil
			case "writable":
				mount["readOnly"] = false
			case "masked file":
				mount["mountPath"] = staticRegistrationCRLPath
			case "duplicate volumes":
				spec["volumes"] = []any{obj{"name": "tls"}, obj{"name": "tls"}}
			case "wrong Secret":
				secret["secretName"] = "foreign"
			case "partial Secret":
				secret["items"] = []any{}
			case "optional":
				secret["optional"] = true
			}
			if _, err := registrationMountPath(account); err == nil {
				t.Fatal("admitted unsafe mount")
			}
		})
	}
}

func TestRegistrationSyncRejectsPodDrift(t *testing.T) {
	type obj = deploymentplan.Object
	account := newRegistrationFixture(t).account
	ns := "video-cloud-dev-account-manager"
	for _, name := range []string{"deleting deployment", "two pods", "foreign namespace", "not ready", "missing owner", "wrong owner", "foreign ReplicaSet", "missing deployment", "invalid UID", "replaced pod", "read failed", "empty file", "exec failed"} {
		t.Run(name, func(t *testing.T) {
			d := deploymentplan.Clone(account)
			pod := registrationTestPod(d)
			rs := registrationTestRS(deploymentplan.String(deploymentplan.Map(d["metadata"])["uid"]))
			meta := deploymentplan.Map(pod["metadata"])
			pods := []obj{pod}
			switch name {
			case "deleting deployment":
				deploymentplan.Map(d["metadata"])["deletionTimestamp"] = "now"
			case "two pods":
				pods = append(pods, pod)
			case "foreign namespace":
				meta["namespace"] = "elsewhere"
			case "not ready":
				deploymentplan.Map(pod["status"])["conditions"] = nil
			case "missing owner":
				meta["ownerReferences"] = nil
			case "wrong owner":
				deploymentplan.Map(certIssuerObjectList(meta["ownerReferences"])[0])["controller"] = false
			case "foreign ReplicaSet":
				deploymentplan.Map(rs["metadata"])["uid"] = "other"
			case "missing deployment":
				deploymentplan.Map(rs["metadata"])["ownerReferences"] = nil
			case "invalid UID":
				meta["uid"] = "invalid"
			}
			cmd := func(_ context.Context, args ...string) ([]byte, error) {
				if args[2] == "get" {
					return json.Marshal(obj{"items": pods})
				}
				if name == "exec failed" {
					return nil, context.DeadlineExceeded
				}
				if name == "empty file" {
					return nil, nil
				}
				if name == "replaced pod" {
					meta["uid"] = "a1234567-0000-4000-8000-000000000002"
				}
				return []byte("file"), nil
			}
			read := func(_ context.Context, id string) (obj, error) {
				if strings.HasPrefix(id, "ReplicaSet/") {
					return rs, nil
				}
				if name == "read failed" {
					return nil, context.Canceled
				}
				if id == deploymentplan.ID(pod) {
					return pod, nil
				}
				return d, nil
			}
			if _, _, err := mountedRegistrationCRL(t.Context(), ns, d, read, cmd); err == nil {
				t.Fatal("unverified Pod or file accepted")
			}
		})
	}
}

func TestRegistrationSyncProjectionDelay(t *testing.T) {
	old, current := []byte("v3"), []byte("v5")
	s := registrationCRLSync{PodUID: "original", MountedSHA: environmentPreflightBytesSHA256(old), TargetSHA: environmentPreflightBytesSHA256(current), Bundle: current}
	for _, name := range []string{"delayed", "pod replaced", "unknown file", "read failure", "canceled", "deadline"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			timeout := time.Minute
			if name == "deadline" {
				timeout = 50 * time.Millisecond
			}
			err := s.waitForProjection(ctx, timeout, time.Millisecond, func(ctx context.Context) ([]byte, string, error) {
				calls++
				if calls > 3 {
					t.Fatal("continued polling")
				}
				switch name {
				case "delayed":
					if calls == 3 {
						return current, s.PodUID, nil
					}
				case "pod replaced":
					return current, "other", nil
				case "unknown file":
					return []byte("unknown"), s.PodUID, nil
				case "read failure":
					return nil, "", io.ErrUnexpectedEOF
				case "canceled":
					cancel()
				case "deadline":
					if calls > 1 {
						<-ctx.Done()
						return current, s.PodUID, nil
					}
				}
				return old, s.PodUID, nil
			})
			switch name {
			case "delayed":
				if err != nil || calls != 3 {
					t.Fatal(err, calls)
				}
			case "deadline":
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "CRL_NOT_PROJECTED") {
					t.Fatal(err)
				}
			default:
				if err == nil || calls != 1 || name == "read failure" && !errors.Is(err, io.ErrUnexpectedEOF) || name == "canceled" && !errors.Is(err, context.Canceled) {
					t.Fatal(err, calls)
				}
			}
		})
	}
}

func TestRegistrationSyncV5(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			f := newManagedLateBootstrapChainFixture(t)
			s, now := f.ceremony, f.now
			root, ica := &s.Root, &s.Intermediate
			root.Environment, ica.Environment = env, env
			root.Domain, ica.Domain = "service", "service"
			root.Status, ica.Status = "active", "active"
			root.Kind, ica.Kind = "root", "intermediate"
			root.ID, ica.ID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
			ica.Document = map[string]any{"parent_issuer_id": root.ID, "certificate_fingerprint_sha256": environmentPreflightBytesSHA256(f.icaCertificate.Raw)}
			rootCRL := maintenanceSign(t, *root, f.rootKey, createRootCRLRequest{IssuerID: root.ID, Number: "2", ThisUpdate: now.Add(-time.Hour), NextUpdate: now.Add(time.Hour)})
			sign := func(n string, expiry time.Time) createRootCRLRecord {
				return maintenanceSign(t, *ica, f.icaKey, createRootCRLRequest{IssuerID: ica.ID, Number: n, ThisUpdate: now.Add(-time.Hour), NextUpdate: expiry})
			}
			five := sign("5", now.Add(time.Hour))
			crls, err := checkApplicationCRLs(env, []environmentCreateRegisteredIssuer{*root, *ica}, []createRootCRLRecord{rootCRL, five}, now, now.Add(40*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			v3 := sign("3", now.Add(-time.Minute))
			stale := []byte(rootCRL.PEM + v3.PEM)
			fresh := []byte(rootCRL.PEM + five.PEM)
			got, err := crls.registrationBundle(env, s, stale, now)
			if err != nil || !bytes.Equal(got, fresh) {
				t.Fatal("did not reuse signed v5", err)
			}
			for _, entry := range []createRootCRLRecord{five, sign("4", now.Add(50*time.Minute))} {
				raw := []byte(rootCRL.PEM + entry.PEM)
				got, err = crls.registrationBundle(env, s, raw, now)
				if err != nil || !bytes.Equal(got, raw) {
					t.Fatal("unnecessary replacement", err)
				}
			}
			for _, bad := range []string{rootCRL.PEM, rootCRL.PEM + rootCRL.PEM, rootCRL.PEM + sign("6", now.Add(time.Hour)).PEM, rootCRL.PEM + sign("5", now.Add(55*time.Minute)).PEM} {
				if _, err := crls.registrationBundle(env, s, []byte(bad), now); err == nil {
					t.Fatal("accepted foreign or ambiguous CRL")
				}
			}
			if _, err := crls.registrationBundle("prod", s, stale, now); err == nil {
				t.Fatal("cross-environment")
			}
			checkRegistrationForward(t, env, stale, fresh)
			three := maintenanceSign(t, *root, f.rootKey, createRootCRLRequest{IssuerID: root.ID, Number: "3", ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(time.Hour)})
			renewed, err := checkApplicationCRLs(env, []environmentCreateRegisteredIssuer{*root, *ica}, []createRootCRLRecord{three, five}, now, now.Add(40*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			checkPublishedRegistration(t, env, s, renewed, stale, []byte(three.PEM+five.PEM), now)
		})
	}
}

func registrationForwardFixture(env string, stale []byte) *applicationWorkloadRecovery {
	type obj = deploymentplan.Object
	stack := "video-cloud-" + env
	p := deploymentplan.Plan{Inputs: deploymentplan.Inputs{Environment: env, Stack: stack, Operation: "scoped", ReleaseSHA256: deploymentplan.Digest("original")}}
	j := deploymentplan.Journal{Owners: map[string]string{}}
	for i := 0; i < 370; i++ {
		o := obj{"kind": "Deployment", "metadata": obj{"name": fmt.Sprintf("worker-%d", i), "namespace": stack + "-video-cloud"}}
		phase, action := "workload", "retain"
		if i == 214 {
			o = obj{"kind": "Secret", "metadata": obj{"name": serviceRegistrationTLSSecretName, "namespace": stack + "-account-manager"}}
			phase = "configuration"
		}
		if i >= 365 {
			phase, action = "routing", "create"
		}
		if i == 364 {
			deploymentplan.Map(o["metadata"])["name"] = "video-cloud-mqttfoundation"
		}
		id := deploymentplan.ID(o)
		x := deploymentplan.Resource{ID: id, Phase: phase, Action: action, Desired: o}
		if i < 365 {
			x.UID = fmt.Sprintf("12345678-1234-4000-8000-%012d", i)
			x.Baseline = deploymentplan.Clone(o)
			deploymentplan.Map(x.Baseline["metadata"])["uid"] = x.UID
			j.Completed = append(j.Completed, id)
			j.Owners[id] = x.UID
			if i == 214 {
				x.Baseline["data"] = obj{"client.crl": base64.StdEncoding.EncodeToString(stale), "client-ca.crt": "CA", "tls.crt": "cert", "tls.key": "original"}
			}
		}
		p.Resources = append(p.Resources, x)
	}
	j.PlanSHA256 = p.SHA256()
	w := &applicationWorkloadRecovery{Plan: &p, Journal: j}
	previous := p
	previous.Resources = append([]deploymentplan.Resource(nil), p.Resources...)
	for i := 359; i < 365; i++ {
		x := &previous.Resources[i]
		x.Action = "update"
		x.Desired = deploymentplan.Clone(x.Desired)
		x.Desired["spec"] = obj{"retained": "grant"}
	}
	fj := j
	fj.PlanSHA256 = previous.SHA256()
	fj.Failed = fj.Completed[364]
	w.Forward = &completedRecordedSuccessorStage{Plan: &previous, Journal: fj, Written: true}
	return w
}

func checkPublishedRegistration(t *testing.T, env string, s environmentCreateServiceCeremony, crls *applicationCRLs, stale, fresh []byte, now time.Time) {
	t.Helper()
	w := registrationForwardFixture(env, stale)
	before := deploymentplan.Digest([]any{w.Plan, w.Journal, w.Forward})
	listener := registrationSecretWithCRL(w.Plan.Resources[214].Baseline, fresh)
	bind := func(o deploymentplan.Object, raw []byte) error {
		return w.bindPublishedRegistration(o, "pod", raw, crls, s, now)
	}
	for _, field := range []string{"tls.key", "tls.crt", "client-ca.crt", "extra", "uid", "labels", "annotations", "deletionTimestamp", "immutable", "type"} {
		obj := deploymentplan.Clone(listener)
		switch field {
		case "uid", "labels", "annotations", "deletionTimestamp":
			deploymentplan.Map(obj["metadata"])[field] = "changed"
		case "immutable", "type":
			obj[field] = true
		default:
			deploymentplan.Map(obj["data"])[field] = "changed"
		}
		if bind(obj, fresh) == nil || w.Registration != nil {
			t.Fatal("accepted drift", field)
		}
	}
	for _, raw := range [][]byte{stale, append([]byte("injected\n"), fresh...), fresh[:len(fresh)/2]} {
		if bind(registrationSecretWithCRL(listener, raw), raw) == nil {
			t.Fatal("accepted non-current bundle")
		}
	}
	if err := bind(listener, fresh); err != nil {
		t.Fatal(err)
	}
	next, err := w.registrationPlan(w.Forward.Plan)
	if err != nil {
		t.Fatal(err)
	}
	var live []deploymentplan.Object
	for i, x := range next.Resources {
		if i >= 365 {
			if deploymentplan.Digest(x) != deploymentplan.Digest(w.Plan.Resources[i]) {
				t.Fatal("routing drift")
			}
			continue
		}
		if x.Action != "retain" || x.UID != w.Journal.Owners[x.ID] {
			t.Fatal("replayed resource", i)
		}
		o := deploymentplan.Clone(w.Forward.Plan.Resources[i].Desired)
		deploymentplan.Map(o["metadata"])["uid"] = x.UID
		if i == 214 {
			o = deploymentplan.Clone(listener)
			if deploymentplan.Digest(x.Baseline) != deploymentplan.Digest(o) || !deploymentplan.Matches(x.Desired, o) {
				t.Fatal("retained stale CRLs")
			}
		}
		live = append(live, o)
	}
	read := func(ctx context.Context, id string) (deploymentplan.Object, error) {
		if id != deploymentplan.ID(listener) {
			t.Fatal("unexpected read", id)
		}
		return live[214], nil
	}
	if err = w.Registration.checkListener(t.Context(), next.Stack, read); err != nil {
		t.Fatal(err)
	}
	if err = w.bindOwners(t.Context(), next, live, nil); err != nil {
		t.Fatal(err)
	}
	deploymentplan.Map(live[214]["metadata"])["annotations"] = deploymentplan.Object{"injected": "true"}
	if w.Registration.checkListener(t.Context(), next.Stack, read) == nil {
		t.Fatal("accepted metadata drift before grant")
	}
	if w.bindOwners(t.Context(), next, live, nil) == nil {
		t.Fatal("accepted metadata drift after handoff")
	}
	w.Registration.Bundle[0] ^= 1
	if _, err = w.registrationPlan(w.Forward.Plan); err == nil {
		t.Fatal("changed proof")
	}
	if before != deploymentplan.Digest([]any{w.Plan, w.Journal, w.Forward}) {
		t.Fatal("rewrote history")
	}
}

func checkRegistrationForward(t *testing.T, env string, stale, fresh []byte) {
	w := registrationForwardFixture(env, stale)
	p, j, previous, fj := *w.Plan, w.Journal, *w.Forward.Plan, w.Forward.Journal
	before := deploymentplan.Digest([]any{p, j, previous, fj})
	listener := p.Resources[214].Baseline
	drift := deploymentplan.Clone(listener)
	deploymentplan.Map(drift["data"])["tls.key"] = "substitution"
	if w.bindRegistration(drift, "pod", stale, fresh) == nil {
		t.Fatal("private key drift")
	}
	if err := w.bindRegistration(listener, "pod", stale, fresh); err != nil {
		t.Fatal(err)
	}
	retry := previous
	retry.Resources = append([]deploymentplan.Resource(nil), previous.Resources...)
	reviewed, err := w.registrationPlan(w.Forward.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if before != deploymentplan.Digest([]any{p, j, previous, fj}) {
		t.Fatal("qualification rewrote prior plan")
	}
	w.Registration.Bundle[0] ^= 1
	if _, err := w.registrationPlan(w.Forward.Plan); err == nil {
		t.Fatal("accepted substituted bundle")
	}
	w.Registration.Bundle[0] ^= 1
	next, err := w.registrationPlan(&retry)
	if err != nil {
		t.Fatal(err)
	}
	if reviewed.SHA256() != next.SHA256() {
		t.Fatal("review and execution differ")
	}
	for i, x := range next.Resources {
		if i >= 365 {
			if deploymentplan.Digest(x) != deploymentplan.Digest(p.Resources[i]) {
				t.Fatal("replayed routing")
			}
			continue
		}
		if x.UID != j.Owners[x.ID] {
			t.Fatal("lost UID")
		}
		if i == 214 {
			expected := deploymentplan.Clone(listener)
			delete(deploymentplan.Map(expected["metadata"]), "uid")
			deploymentplan.Map(expected["data"])["client.crl"] = base64.StdEncoding.EncodeToString(fresh)
			if x.Action != "update" || deploymentplan.Digest(x.Desired) != deploymentplan.Digest(expected) {
				t.Fatal("listener scope")
			}
		} else if x.Action != "retain" || deploymentplan.Digest(x.Desired) != deploymentplan.Digest(previous.Resources[i].Desired) {
			t.Fatal("repeat write", i)
		}
	}
	if before != deploymentplan.Digest([]any{p, j, previous, fj}) {
		t.Fatal("history rewritten")
	}
	retry.Resources[360].UID = "foreign"
	if w.checkForward(&retry) == nil {
		t.Fatal("foreign UID")
	}
}

func checkRegistrationCheckpoint(t *testing.T, j environmentCreateJournal) {
	j.Entries = append(append([]environmentCreateJournalEntry(nil), j.Entries...), environmentCreateJournalEntry{Key: "kubernetes/" + applicationWorkloadStage, Phase: applicationWorkloadStage, StartedAt: j.Entries[len(j.Entries)-1].CompletedAt, IntentSHA256: deploymentplan.Digest("approved forward"), State: "pending"})
	h := applicationProductCheckpoint(j)
	if len(j.Entries) != 236 || h == nil || !h.registrationRetry || h.needsGrant() || !h.cleanupDone || h.forwardReview == "" {
		t.Fatal("unexpected registration checkpoint", len(j.Entries))
	}
	old := sessionRenewalUUID(j.PlanSHA256, h.ackReview, h.session)
	forward := sessionRenewalUUID(j.PlanSHA256, h.forwardReview, old)
	review := deploymentplan.Digest("registration-only ACK grant")
	next := sessionRenewalUUID(j.PlanSHA256, review, forward)
	prefix := deploymentplan.Digest(j)
	granted := appendTestACKGrant(t, j, h.ackReview, review, old, next)
	cp := applicationProductCheckpoint(granted)
	if cp == nil || cp.registrationReview != review || cp.currentReview() != review || cp.forwardReview != h.forwardReview || !cp.registrationRetry || deploymentplan.Digest(j) != prefix {
		t.Fatal("lost registration checkpoint after handoff")
	}
	r := createApplicationResume{products: cp, renewal: &applicationSessionRenewal{expiredForward: &expiredProductSession{}}}
	if r.needsACKGrant() {
		t.Fatal("signing after an accepted handoff")
	}
	for i := 236; i < 244; i++ {
		bad := granted
		bad.Entries = append([]environmentCreateJournalEntry(nil), granted.Entries...)
		bad.Entries[i].State = "pending"
		if applicationProductCheckpoint(bad) != nil {
			t.Fatal("partial registration handoff", i)
		}
	}
	for _, field := range []string{"phase", "state", "intent", "time", "receipt", "ack", "duplicate"} {
		bad := j
		bad.Entries = append([]environmentCreateJournalEntry(nil), j.Entries...)
		x := &bad.Entries[235]
		switch field {
		case "phase":
			x.Phase = "foreign"
		case "state":
			x.State = "completed"
		case "intent":
			x.IntentSHA256 = ""
		case "time":
			x.StartedAt = time.Time{}
		case "receipt":
			x.Receipt = []byte("{}")
		case "ack":
			bad.Entries[234].Receipt = nil
		case "duplicate":
			bad.Entries = append(bad.Entries, *x)
		}
		if applicationProductCheckpoint(bad) != nil {
			t.Fatal("invalid checkpoint admitted", field)
		}
	}
}

type registrationFailureBackend struct {
	freshStageBackend
	stop string
}

func (b registrationFailureBackend) Wait(ctx context.Context, x deploymentplan.Resource) error {
	if x.ID == b.stop {
		return fmt.Errorf("isolated readiness failure")
	}
	return b.freshStageBackend.Wait(ctx, x)
}

func TestRegistrationSyncReceipt(t *testing.T) {
	ctx := t.Context()
	store, e, p, backend := freshStageFixture(t)
	b := registrationFailureBackend{freshStageBackend: backend}
	ns := p.Stack + "-video-cloud"
	defs := applicationWorkloadTestDefinitions(ns)
	mqtt := deploymentplan.Clone(defs[0].Object)
	deploymentplan.Map(mqtt["metadata"])["name"] = "video-cloud-mqttfoundation"
	defs = append(defs[:1], deploymentplan.Definition{Object: mqtt, Phase: "workload"}, defs[1])
	check := func(ctx context.Context, _ *deploymentplan.Plan) error { return e.Check(ctx) }
	run := func(stage, stop string) *deploymentplan.Plan {
		in := p.Inputs
		in.BindingsSHA256 = environmentCreateStageBindingsSHA(stage, defs)
		var live []deploymentplan.Object
		for _, o := range b.objects {
			live = append(live, o)
		}
		plan, err := deploymentplan.Compile(in, defs, live)
		if err != nil {
			t.Fatal(err)
		}
		b.stop = stop
		err = executeEnvironmentCreateStagePlan(ctx, store, e, stage, plan, b, check, check, check, func(context.Context) error { return nil }, io.Discard)
		if (err != nil) != (stop != "") {
			t.Fatal(stage, err)
		}
		return plan
	}
	source := run("workload", deploymentplan.ID(defs[0].Object))
	j, ok, err := readEnvironmentCreateStageProgress(store, e, "workload", source)
	if err != nil || !ok || j.Failed != deploymentplan.ID(defs[0].Object) || len(j.Completed) != 2 {
		t.Fatal("API failure", err, j.Failed, len(j.Completed))
	}
	previous := run(applicationWorkloadStage, deploymentplan.ID(mqtt))
	f, err := readInterruptedForward(e)
	if err != nil {
		t.Fatal(err)
	}
	before := deploymentplan.Digest([]any{j, f.Journal})
	r := &createApplicationResume{count: len(e.Journal.Entries), prefixSHA: deploymentplan.Digest(e.Journal.Entries), workload: &applicationWorkloadRecovery{Plan: source, Journal: j, Forward: f}}
	if err := r.completeWorkload(ctx, e, previous); err == nil {
		t.Fatal("accepted failed child")
	}
	next := run(registrationForwardStage, "")
	if err := r.completeWorkload(ctx, e, next); err != nil {
		t.Fatal("closure", err)
	}
	accepted, actual, err := acceptedCreateStage(store, e, "kubernetes/workload")
	if err != nil || !actual.Accepted || accepted.SHA256() != next.SHA256() {
		t.Fatal("receipt readback", err)
	}
	for key, uid := range j.Owners {
		if actual.Owners[key] != uid {
			t.Fatal("owner drift")
		}
	}
	first, _, err := readEnvironmentCreateStageProgress(store, e, "workload", source)
	second, _, err2 := readEnvironmentCreateStageProgress(store, e, applicationWorkloadStage, previous)
	if err != nil || err2 != nil || before != deploymentplan.Digest([]any{first, second}) {
		t.Fatal("lost failure evidence", err, err2)
	}
	if _, err = verifyAcceptedStageAfterRecordedHistory(ctx, store, e, b, "kubernetes/workload"); err != nil {
		t.Fatal(err)
	}
	previousEntry := createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/"+applicationWorkloadStage)
	saved := previousEntry.Receipt
	forged := workloadReceiptTo(previous, f.Journal, next, registrationForwardStage)
	forged.OriginalJournal = deploymentplan.Digest("changed")
	previousEntry.Receipt = mustProviderRecoveryJSON(forged)
	if _, _, err = acceptedCreateStage(store, e, "kubernetes/workload"); err == nil {
		t.Fatal("accepted forged MQTT receipt")
	}
	previousEntry.Receipt = saved
	if r.completeWorkload(ctx, e, next) == nil {
		t.Fatal("duplicate receipt")
	}
}

func registrationSyncFixture(t *testing.T) (*registrationFixture, environmentCreateServiceCeremony, *applicationCRLs, []byte, []byte) {
	t.Helper()
	f := newRegistrationFixture(t)
	root := environmentCreateRegisteredIssuer{ID: "11111111-1111-4111-8111-111111111111", Environment: "dev", Domain: "service", Kind: "root", Status: "active", RootFingerprint: f.binding.ServiceRootSHA256, Certificate: string(f.root)}
	issuer := environmentCreateRegisteredIssuer{ID: "22222222-2222-4222-8222-222222222222", Environment: "dev", Domain: "service", Kind: "intermediate", Status: "active", RootFingerprint: root.RootFingerprint, Certificate: strings.TrimSuffix(f.rows[0]["chain"], string(f.root)), Document: map[string]any{"parent_issuer_id": root.ID, "certificate_fingerprint_sha256": environmentPreflightBytesSHA256(f.issuer.Raw)}}
	service := environmentCreateServiceCeremony{Root: root, Intermediate: issuer}
	now := f.now
	previousRoot := maintenanceSign(t, root, f.rootKey, createRootCRLRequest{IssuerID: root.ID, Number: "2", ThisUpdate: now.Add(-time.Hour), NextUpdate: now.Add(-time.Minute)})
	rootCRL := maintenanceSign(t, root, f.rootKey, createRootCRLRequest{IssuerID: root.ID, Number: "3", ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(time.Hour)})
	older := maintenanceSign(t, issuer, f.key, createRootCRLRequest{IssuerID: issuer.ID, Number: "3", ThisUpdate: now.Add(-time.Hour), NextUpdate: now.Add(-time.Minute)})
	current := maintenanceSign(t, issuer, f.key, createRootCRLRequest{IssuerID: issuer.ID, Number: "5", ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(time.Hour)})
	crls, err := checkApplicationCRLs("dev", []environmentCreateRegisteredIssuer{root, issuer}, []createRootCRLRecord{rootCRL, current}, now, now.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(previousRoot.PEM + older.PEM)
	healthy := []byte(rootCRL.PEM + current.PEM)
	return f, service, crls, raw, healthy
}

func TestRegistrationSyncPreflight(t *testing.T) {
	f, service, crls, raw, healthy := registrationSyncFixture(t)
	root, issuer := service.Root, service.Intermediate
	installed := &environmentProductIdentitySession{}
	var clients []managedSessionClient
	for _, row := range f.rows {
		leaf, err := parseFirstCertificatePEM([]byte(row["leaf"]))
		if err != nil {
			t.Fatal(err)
		}
		installed.Outputs = append(installed.Outputs, environmentProductIdentityReceipt{Subject: row["subject"], CertificateSHA256: environmentPreflightBytesSHA256(leaf.Raw)})
		clients = append(clients, managedSessionClient{Subject: row["subject"], Certificate: row["leaf"], Issuer: issuer.ID})
	}
	deploymentplan.Map(f.listener["data"])["client.crl"] = base64.StdEncoding.EncodeToString(raw)
	uid := "33333333-3333-4333-8333-333333333333"
	f.listener["kind"] = "Secret"
	f.listener["metadata"] = deploymentplan.Object{"name": serviceRegistrationTLSSecretName, "namespace": "video-cloud-dev-account-manager", "uid": uid}
	id := deploymentplan.ID(f.listener)
	f.plan.Resources = append(f.plan.Resources, deploymentplan.Resource{ID: id, UID: uid, Action: "retain", Phase: "configuration", Baseline: deploymentplan.Clone(f.listener)})
	w := &applicationWorkloadRecovery{Plan: f.plan, Journal: deploymentplan.Journal{Owners: map[string]string{id: uid}}, Forward: &completedRecordedSuccessorStage{}}
	r := &createApplicationResume{workload: w, crls: crls, records: &applicationProductRecords{installed: installed}}
	reader := f.runtime(t, true).custodyReader
	store := secretStore{Root: t.TempDir(), Environment: "dev"}
	check := func() error {
		return r.inspectRegistration(t.Context(), f.cfg, store, service, clients, reader.read, func(ctx context.Context, args ...string) ([]byte, error) { return reader.command(ctx, nil, args...) })
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	if w.Registration == nil || w.Registration.Bundle == nil || w.Registration.TargetSHA != environmentPreflightBytesSHA256(healthy) {
		t.Fatal("no exact v5 sync")
	}
	before := deploymentplan.Digest(f.listener)
	if w.bindRegistration(f.listener, uid, healthy, raw) == nil {
		t.Fatal("mount drift accepted")
	}
	for _, name := range []string{"wrong environment", "missing receipt", "extra field", "invalid serving key", "invalid issuer", "missing root", "missing client", "missing handoff"} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if w.Registration != nil {
					t.Fatal("stale repair retained")
				}
			}()
			switch name {
			case "wrong environment":
				store.Environment = "staging"
				defer func() { store.Environment = "dev" }()
			case "missing receipt":
				r.records.installed = nil
				defer func() { r.records.installed = installed }()
			case "extra field", "invalid serving key":
				original := f.listener
				f.listener = deploymentplan.Clone(original)
				defer func() { f.listener = original }()
				field := "extra"
				if name == "invalid serving key" {
					field = "tls.key"
				}
				deploymentplan.Map(f.listener["data"])[field] = "invalid"
			case "missing root":
				service.Root.Certificate = ""
				defer func() { service.Root = root }()
			case "missing client":
				old := clients[0]
				clients[0].Certificate = ""
				defer func() { clients[0] = old }()
			case "invalid issuer":
				service.Intermediate.Certificate = "bad"
				defer func() { service.Intermediate = issuer }()
			case "missing handoff":
				old := w.Plan
				w.Plan = &deploymentplan.Plan{}
				defer func() { w.Plan = old }()
			}
			if check() == nil {
				t.Fatal("unsafe repair admitted")
			}
		})
	}
	for i := range clients {
		orig := clients[i]
		clients[i].Certificate = clients[(i+1)%5].Certificate
		if check() == nil || w.Registration != nil {
			t.Fatal("changed client admitted", i)
		}
		clients[i] = orig
	}
	if before != deploymentplan.Digest(f.listener) {
		t.Fatal("preflight wrote listener")
	}
	r.workload = nil
	if check() == nil {
		t.Fatal("expired listener admitted without repair")
	}
	deploymentplan.Map(f.listener["data"])["client.crl"] = base64.StdEncoding.EncodeToString(healthy)
	if err := check(); err != nil {
		t.Fatal("current listener", err)
	}
	r.workload = w
	if err := check(); err != nil {
		t.Fatal("maintained listener v3/v5 rejected", err)
	}
	if w.Registration == nil || w.Registration.MountedSHA != w.Registration.TargetSHA || w.Registration.SecretSHA != deploymentplan.Digest(f.listener) {
		t.Fatal("current registration listener was not bound")
	}
	original := reader.commandOverride
	reader.commandOverride = func(ctx context.Context, in []byte, args ...string) ([]byte, error) {
		if args[len(args)-1] == staticRegistrationCRLPath {
			return raw, nil
		}
		return original(ctx, in, args...)
	}
	if err := check(); err == nil || !strings.Contains(err.Error(), "CRL_NOT_PROJECTED") {
		t.Fatal("Secret v5 with stale mount accepted", err)
	}
}

func TestRegistrationSyncSelectedProfile(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		image := environmentReleaseImage{Reference: "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("9", 64), SourceRevision: strings.Repeat("8", 40)}
		op := map[string]string{"ACCOUNT_MANAGER_SERVICE_REGISTRATION_CRL_REFRESH_PROFILE": accountRegistrationCRLRefreshProfile, environmentImagesKey: string(mustProviderRecoveryJSON(environmentImageSelection{Environment: env, Images: map[string]environmentReleaseImage{"LKE_PKI_MANAGEMENT_IMAGE": image}}))}
		values := map[string]string{}
		if err := projectAccountRegistrationCRLRefreshInputs(env, op, values); err != nil || values["PKI_MANAGEMENT_IMAGE"] != image.Reference {
			t.Fatal(env, err)
		}
		cfg, account, _ := registrationCRLRefreshFixture(t)
		cfg.Environment = env
		cfg.Values["CLOUD_STACK_NAME"] = "video-cloud-" + env
		deploymentplan.Map(account["metadata"])["namespace"] = cfg.Values["CLOUD_STACK_NAME"] + "-account-manager"
		d, err := environmentAccountRegistrationCRLRefreshDefinition(cfg, account, image.Reference)
		if err != nil {
			t.Fatal(err)
		}
		if path, err := registrationMountPath(d.Object); err != nil || path != accountRegistrationCRLBundlePath {
			t.Fatal(path, err)
		}
		other := "dev"
		if env == "dev" {
			other = "staging"
		}
		if projectAccountRegistrationCRLRefreshInputs(other, op, values) == nil {
			t.Fatal("cross-environment exporter")
		}
	}
}
