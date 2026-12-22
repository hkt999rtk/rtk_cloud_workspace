package deploymentplan

import "context"

// Workload readiness can depend on a peer whose native owner is later in the
// same contiguous phase block. Successful native effects keep their ordinary
// prefix/owner journal; readiness is mandatory before crossing that block.
func deferredWorkloadReadiness(r Resource) bool {
	if r.Phase != "workload" || r.Action == "retire" {
		return false
	}
	switch String(r.Desired["kind"]) {
	case "Deployment", "StatefulSet", "DaemonSet", "Pod":
		return true
	}
	return false
}

func (p *Plan) workloadReadinessBlock(index int) (int, int) {
	start, end := index, index+1
	for start > 0 && p.Resources[start-1].Phase == p.Resources[index].Phase {
		start--
	}
	for end < len(p.Resources) && p.Resources[end].Phase == p.Resources[index].Phase {
		end++
	}
	return start, end
}

func workloadReadinessOwnerMatches(r Resource, owner string, current Object) error {
	if err := recordedResourceMatches(r, owner, current); err != nil {
		return err
	}
	if r.Action == "retain" {
		_, err := r.Body(current)
		return err
	}
	return nil
}

func waitRecordedWorkloadReadiness(ctx context.Context, backend Backend, r Resource, owner string, current Object, check func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if check != nil {
		if err := check(ctx); err != nil {
			return err
		}
	}
	if err := workloadReadinessOwnerMatches(r, owner, current); err != nil {
		return err
	}
	// Reuse only the current, owner-checked observation. A stale generation
	// or incomplete rollout still needs the native waiter. Always fence both
	// sides and recheck readiness if the fast observation was used.
	reader, _ := backend.(interface{ DeploymentReady(Object) bool })
	ready := reader != nil && check != nil && r.Desired["kind"] == "Deployment" && reader.DeploymentReady(current)
	if !ready {
		if err := backend.Wait(ctx, r); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
	if check != nil {
		if err := check(ctx); err != nil {
			return err
		}
	}
	after, err := backend.Read(ctx, r.ID)
	if err != nil {
		return preserveReadBlocker(err, blocked("deployment.access", r.ID, "recorded workload owner cannot be read after readiness", "restore read access and retain the execution journal"))
	}
	if err := workloadReadinessOwnerMatches(r, owner, after); err != nil {
		return err
	}
	if ready && !reader.DeploymentReady(after) {
		return blocked("deployment.rollout", r.ID, "deployment readiness changed during verification", "check current rollout status before continuing")
	}
	return ctx.Err()
}

func (p *Plan) waitWorkloadReadinessBlock(ctx context.Context, backend, reads Backend, j Journal, index int, check func(context.Context) error, progress func(int, Resource) error) (string, error) {
	start, end := p.workloadReadinessBlock(index)
	if len(j.Completed) < end {
		return p.Resources[index].ID, blocked("deployment.execution", p.Resources[index].ID, "workload phase native effects are incomplete", "resume the exact recorded phase before checking readiness")
	}
	wait := func(b Backend, r Resource) error {
		current, err := b.Read(ctx, r.ID)
		if err != nil {
			return preserveReadBlocker(err, blocked("deployment.access", r.ID, "recorded workload owner cannot be read before readiness", "restore read access and retain the execution journal"))
		}
		return waitRecordedWorkloadReadiness(ctx, b, r, j.Owners[r.ID], current, check)
	}
	for i := start; i < end; i++ {
		r := p.Resources[i]
		if !deferredWorkloadReadiness(r) {
			continue
		}
		// All writes and explicit ready-before-dependent waits are already
		// complete. Keep StatefulSets (including OpenBao) and Jobs serial.
		if reads != nil && r.Desired["kind"] == "Deployment" {
			next := i
			for next < end && deferredWorkloadReadiness(p.Resources[next]) && p.Resources[next].Desired["kind"] == "Deployment" {
				if progress != nil {
					if err := progress(next, p.Resources[next]); err != nil {
						return p.Resources[next].ID, err
					}
				}
				next++
			}
			if id, err := readGroup(ctx, p.Resources[i:next], retainedConcurrency(reads), func(item Resource) error { return wait(reads, item) }); err != nil {
				return id, err
			}
			i = next - 1
			continue
		}
		if progress != nil {
			if err := progress(i, r); err != nil {
				return r.ID, err
			}
		}
		if err := wait(backend, r); err != nil {
			return r.ID, err
		}
	}
	return "", nil
}

// An explicit workload dependency retains its ready-before-dependent contract.
// Only undeclared peer startup coupling is handled by the phase barrier.
func (p *Plan) waitWorkloadReadinessDependencies(ctx context.Context, backend Backend, j Journal, r Resource, check func(context.Context) error) error {
	for _, id := range r.Dependencies {
		for _, dependency := range p.Resources {
			if dependency.ID != id || !deferredWorkloadReadiness(dependency) {
				continue
			}
			current, err := backend.Read(ctx, id)
			if err != nil {
				return preserveReadBlocker(err, blocked("deployment.access", id, "explicit workload dependency cannot be read", "restore read access and retain the execution journal"))
			}
			if err := waitRecordedWorkloadReadiness(ctx, backend, dependency, j.Owners[id], current, check); err != nil {
				return err
			}
		}
	}
	return nil
}
