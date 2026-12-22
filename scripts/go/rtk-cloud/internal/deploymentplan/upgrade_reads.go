package deploymentplan

import (
	"context"
	"errors"
	"sync"
)

// Opt-in covers concurrent reads, Lease checks and ordinary Deployment waits.
// The returned backend must never perform native recovery on these waits.
type upgradeReadProvider interface {
	UpgradeReadBackend() Backend
}

func (p *Plan) upgradeReads(backend Backend) Backend {
	if opt, ok := backend.(upgradeReadProvider); ok && p.Environment == "dev" && p.Operation == "upgrade" {
		return opt.UpgradeReadBackend()
	}
	return nil
}

// Limit speculation to one contiguous wave of passive retains. Never read
// ahead across a mutation, a wait, a dependency in the wave or a phase fence.
func passiveWave(rs []Resource, limit int) []Resource {
	seen := make(map[string]bool)
	for i, r := range rs {
		if i >= limit || r.Phase != rs[0].Phase || r.Action != "retain" {
			return rs[:i]
		}
		switch r.Phase {
		case "namespace", "storage", "bootstrap", "configuration":
		default:
			return rs[:i]
		}
		switch String(r.Desired["kind"]) {
		case "Deployment", "StatefulSet", "DaemonSet", "Pod", "Job":
			return rs[:i]
		}
		for _, id := range r.Dependencies {
			if seen[id] {
				return rs[:i]
			}
		}
		seen[r.ID] = true
	}
	return rs
}

type upgradeReadFailure struct {
	id    string
	cause error
}

func (e *upgradeReadFailure) Error() string { return e.cause.Error() }
func (e *upgradeReadFailure) Unwrap() error { return e.cause }

func readGroup(ctx context.Context, rs []Resource, limit int, read func(Resource) error) (string, error) {
	batch := Plan{Resources: rs}
	err := batch.parallelChecks(ctx, limit, func(r Resource) error {
		if err := read(r); err != nil {
			return &upgradeReadFailure{r.ID, err}
		}
		return nil
	}, nil)
	var failure *upgradeReadFailure
	if errors.As(err, &failure) {
		return failure.id, failure.cause
	}
	if err != nil {
		return rs[0].ID, err
	}
	return "", nil
}

// Each member keeps its own Lease check. Join before any journal entry,
// then recheck ownership once more. The coordinator alone validates Body,
// publishes progress and saves the completed prefix in original plan order.
func readRetains(ctx context.Context, b Backend, lease ExecutionLease, wave []Resource) (map[string]Object, string, error) {
	result := make(map[string]Object, len(wave))
	var mu sync.Mutex
	id, err := readGroup(ctx, wave, len(wave), func(r Resource) error {
		if r.ID != wave[0].ID { // the coordinator checked the first member
			if err := lease.Check(ctx); err != nil {
				return blocked("deployment.execution.lease", r.ID, "execution ownership lost during retained reads", "verify the original execution owner before continuing")
			}
		}
		current, err := b.Read(ctx, r.ID)
		if err != nil {
			return preserveReadBlocker(err, blocked("deployment.access", r.ID, "cannot read the selected resource", "restore environment-local read access"))
		}
		mu.Lock()
		result[r.ID] = current
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, id, err
	}
	if err := lease.Check(ctx); err != nil {
		return nil, wave[0].ID, blocked("deployment.execution.lease", wave[0].ID, "execution ownership changed during retained reads", "review the original execution journal")
	}
	if err := ctx.Err(); err != nil {
		return nil, wave[0].ID, err
	}
	return result, "", nil
}
