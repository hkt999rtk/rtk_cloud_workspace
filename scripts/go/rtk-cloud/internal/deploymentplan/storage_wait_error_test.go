package deploymentplan

import (
	"context"
	"errors"
	"testing"
)

type storageWaitFailureBackend struct {
	*memoryBackend
	failure error
}

func (b *storageWaitFailureBackend) Wait(context.Context, Resource) error { return b.failure }

func TestStorageWaitPreservesReadinessFailure(t *testing.T) {
	id := "PersistentVolumeClaim/stack-platform/data-postgresql-0"
	plan := &Plan{Resources: []Resource{{ID: id, Desired: Object{"kind": "PersistentVolumeClaim"}}}}
	original := &Blocker{ID: "deployment.rollout.timeout", Resource: id, Cause: "resource readiness wait timed out", Next: "inspect original resource"}
	backend := &storageWaitFailureBackend{memoryBackend: &memoryBackend{}, failure: original}
	err := plan.Verify(context.Background(), backend)
	var got *Blocker
	if !errors.As(err, &got) || got.ID != original.ID || got.Resource != id || got.Cause != original.Cause {
		t.Fatalf("storage wait failure was misreported: %v", err)
	}
	backend.failure = errors.New("private transport details")
	err = plan.Verify(context.Background(), backend)
	if !errors.As(err, &got) || got.ID != "deployment.storage.binding" || got.Cause != "persistent storage binding could not be verified after consumer rollout" {
		t.Fatalf("unclassified storage wait was misreported: %v", err)
	}
}
