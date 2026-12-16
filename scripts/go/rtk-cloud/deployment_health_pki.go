package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The dev health task owns submission and drains all results, including after
// a timeout. Every in-flight reader must finish its UID-fenced Job cleanup.
type devHealthChecks struct {
	slots     chan struct{}
	pending   []<-chan error
	inventory []deploymentplan.Object
	once      sync.Once
	discovery *maintenanceRuntime
}

func (h *devHealthChecks) submit(ctx context.Context, check func() error) {
	select {
	case <-ctx.Done():
		return
	case h.slots <- struct{}{}:
	}
	result := make(chan error, 1)
	h.pending = append(h.pending, result)
	go func() {
		defer func() { <-h.slots }()
		if ctx.Err() != nil {
			result <- ctx.Err()
			return
		}
		result <- check()
	}()
}

func (h *devHealthChecks) finish() []string {
	var problems []string
	for _, result := range h.pending {
		if err := <-result; err != nil {
			problems = append(problems, err.Error())
		}
	}
	h.pending = nil
	return problems
}

// Only initial owner discovery shares observations within one invocation.
// The normal native reader performs all actual Job, Lease and freshness checks.
func (r *deploymentCheckRuntime) healthDiscoveryReader() *maintenanceRuntime {
	h := r.devHealth
	h.once.Do(func() {
		if h.inventory == nil {
			// No expired export required the full consumer inventory. Fetch
			// just the three controller kinds once for this invocation.
			raw, err := r.custodyReader.command(r.ctx, nil, "get", "pods,replicasets,deployments", "--all-namespaces", "-o", "json")
			var list struct {
				Items []deploymentplan.Object `json:"items"`
			}
			if err != nil || json.Unmarshal(raw, &list) != nil || len(list.Items) == 0 {
				h.discovery = r.custodyReader
				return
			}
			h.inventory = list.Items
		}
		objects := map[string]deploymentplan.Object{}
		pods := map[string][]deploymentplan.Object{}
		for _, o := range h.inventory {
			ns := deploymentplan.String(deploymentplan.Map(o["metadata"])["namespace"])
			switch o["kind"] {
			case "Pod":
				pods[ns] = append(pods[ns], o)
			case "ReplicaSet", "Deployment":
			default:
				continue
			}
			objects[deploymentplan.ID(o)] = o
		}
		h.discovery = &maintenanceRuntime{cfg: r.custodyReader.cfg, store: r.custodyReader.store, createExecution: r.custodyReader.createExecution}
		h.discovery.readOverride = func(ctx context.Context, id string) (deploymentplan.Object, error) {
			if objects[id] == nil {
				return nil, errors.New("missing CRL consumer owner")
			}
			return objects[id], ctx.Err()
		}
		h.discovery.commandOverride = func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
			if input != nil || len(args) != 6 || args[0] != "get" || args[1] != "pods" || args[2] != "--namespace" || args[4] != "-o" || args[5] != "json" {
				return nil, errors.New("unexpected discovery operation")
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"items": pods[args[3]]})
		}
	})
	return h.discovery
}
