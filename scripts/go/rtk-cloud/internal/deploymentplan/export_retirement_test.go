package deploymentplan

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type interruptedExportBackend struct {
	*knownRetireResponseBackend
	mode  string
	calls int
}
type deleteFailure string

func (e deleteFailure) Error() string     { return string(e) }
func (e deleteFailure) CheckCode() string { return string(e) }
func (b *interruptedExportBackend) CheckParentExecution(ctx context.Context, p *Plan, root string) error {
	return ctx.Err()
}
func (b *interruptedExportBackend) RecordParentExecutionLease(ctx context.Context, p *Plan, owner LeaseOwner) error {
	return ctx.Err()
}
func (b *interruptedExportBackend) Write(ctx context.Context, action string, body Object, dry bool) (Object, error) {
	if dry {
		return b.knownRetireResponseBackend.Write(ctx, action, body, true)
	}
	if !b.leaseHeld || action != "retire" || ID(body) != b.firstID || Map(body["metadata"])["uid"] != "owner" || Map(body["metadata"])["resourceVersion"] != "4" {
		panic("unexpected or unfenced write")
	}
	b.calls++
	if b.mode == "original" {
		return nil, deleteFailure("KUBE_UNAVAILABLE")
	}
	if b.mode == "forbidden" {
		return nil, deleteFailure("KUBE_FORBIDDEN")
	}
	actual, err := b.knownRetireResponseBackend.Write(ctx, action, body, false)
	if b.mode == "lost" {
		return nil, deleteFailure("KUBE_TIMEOUT")
	}
	return actual, err
}

func TestInterruptedExportRetirement(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		for _, mode := range []string{"present", "absent", "terminating", "lost", "lost-terminating", "forbidden", "foreign", "drift", "version", "busy", "second-error", "cancel", "read-error", "changed-journal"} {
			t.Run(env+"/"+mode, func(t *testing.T) {
				in, d, live := fixture(t, env, "Deployment")
				in.Operation = "scoped"
				d.Retire, d.Phase = true, "retirement"
				Map(d.Object["metadata"])["uid"] = "owner"
				for _, obj := range []Object{live, d.Object} {
					Map(obj["metadata"])["name"] = "pki-export-video-cloud-api-app-pki-9123d3d03300"
				}
				p, err := Compile(in, []Definition{d}, []Object{live})
				if err != nil {
					t.Fatal(err)
				}
				id := ID(live)
				b := &interruptedExportBackend{knownRetireResponseBackend: &knownRetireResponseBackend{memoryBackend: &memoryBackend{objects: map[string]Object{id: live}}, firstID: id}, mode: "original"}
				root := t.TempDir()
				if err := os.Chmod(root, 0700); err != nil {
					t.Fatal(err)
				}
				check := func(context.Context, *Plan) error { return nil }
				if mode == "lost" || mode == "lost-terminating" {
					b.mode = "lost"
					b.terminating = mode == "lost-terminating"
				}
				if mode == "forbidden" {
					b.mode = "forbidden"
				}
				err = p.ExecuteResumable(t.Context(), b, p.SHA256(), root, check, check, check)
				if b.calls != 1 {
					t.Fatal("expected one guarded DELETE", b.calls, err)
				}
				if b.mode == "lost" {
					if err != nil || len(b.written) != 1 {
						t.Fatal("unable to confirm lost response", err)
					}
					return
				}
				if err == nil {
					t.Fatal("unknown outcome automatically replayed")
				}
				if mode == "forbidden" {
					if !errors.Is(err, deleteFailure("KUBE_FORBIDDEN")) {
						t.Fatal(err)
					}
					return
				}
				if err = p.ExecuteResumable(t.Context(), b, p.SHA256(), root, check, check, check); err == nil || b.calls != 1 {
					t.Fatal("normal resume bypassed review")
				}
				dir := filepath.Join(root, "deployment/rollback", p.SHA256())
				raw, err := os.ReadFile(filepath.Join(dir, "journal.json"))
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "absent":
					delete(b.objects, id)
				case "terminating":
					Map(live["metadata"])["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339Nano)
				case "foreign":
					Map(live["metadata"])["uid"] = "other"
				case "drift":
					Map(live["spec"])["replicas"] = float64(2)
				case "read-error":
					b.readErrorID = id
				}
				v, err := p.ReviewExportRetirement(t.Context(), b, root)
				if mode == "foreign" || mode == "drift" || mode == "read-error" {
					if err == nil {
						t.Fatal("unsafe observation admitted")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				b.mode = "ok"
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				switch mode {
				case "version":
					Map(live["metadata"])["resourceVersion"] = "5"
				case "busy":
					b.leaseHeld = true
				case "cancel":
					cancel()
				case "second-error":
					b.mode = "original"
				case "changed-journal":
					if err := os.WriteFile(filepath.Join(dir, "journal.json"), append(raw, ' '), 0600); err != nil {
						t.Fatal(err)
					}
				}
				run := func() error { return p.ResumeExportRetirement(ctx, b, root, v, check, check, check) }
				err = run()
				if mode == "second-error" {
					if err == nil || run() == nil || b.calls != 2 || len(b.written) != 0 {
						t.Fatal("repeated an uncertain retry", err)
					}
					return
				}
				if mode == "version" || mode == "busy" || mode == "cancel" || mode == "changed-journal" {
					if err == nil || b.calls != 1 {
						t.Fatal("unsafe recovery", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				expected := 1
				if mode == "present" {
					expected++
				}
				if b.calls != expected || len(b.written) != expected-1 || run() == nil || b.calls != expected {
					t.Fatal("duplicate deletion", b.calls)
				}
				archived, err := os.ReadFile(filepath.Join(dir, "export-retirement-failed.json"))
				if err != nil || !bytes.Equal(raw, archived) {
					t.Fatal("failed evidence lost")
				}
				j, ok, err := p.ReadExecution(root)
				if err != nil || !ok || !j.Accepted || j.InFlight != "" || j.Owners[id] != "owner" {
					t.Fatal("missing acceptance", err)
				}
			})
		}
	}
}
