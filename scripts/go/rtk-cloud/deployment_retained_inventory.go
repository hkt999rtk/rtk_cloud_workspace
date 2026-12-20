package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func (b environmentKubernetesBackend) retainedList(ctx context.Context, stage string, args ...string) ([]deploymentplan.Object, error) {
	ctx, done := acceptanceStage(ctx, stage)
	defer done()
	raw, err := b.command(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []deploymentplan.Object `json:"items"`
	}
	start := time.Now()
	if json.Unmarshal(raw, &list) != nil || list.Items == nil {
		return nil, errors.New("invalid retained Kubernetes collection")
	}
	if counters, ok := ctx.Value(acceptanceCounterKey{}).(*acceptanceCounters); ok {
		counters.detail = fmt.Sprintf(" resources=%d requested_kinds=%d response_bytes=%d decode_us=%d", len(list.Items), strings.Count(args[1], ",")+1, len(raw), time.Since(start).Microseconds())
	}
	return list.Items, nil
}

func (b environmentKubernetesBackend) retainedInventory(ctx context.Context, stack string) ([]deploymentplan.Object, error) {
	all, err := b.retainedList(ctx, "inventory-namespaces", "get", "namespace", "-o", "json")
	if err != nil {
		return nil, err
	}
	var namespaces []deploymentplan.Object
	for _, ns := range all {
		name := deploymentplan.String(deploymentplan.Map(ns["metadata"])["name"])
		if strings.HasPrefix(name, stack+"-") {
			if ns["kind"] != "Namespace" || !secretEnvironmentPattern.MatchString(name) || len(name) > 63 || strings.HasSuffix(name, "-") {
				return nil, errors.New("invalid retained namespace identity")
			}
			namespaces = append(namespaces, ns)
		}
	}
	// One shared limit, including both cluster reads. Join before publishing
	// in stable namespace order, independent of completion order.
	batches := make([][]deploymentplan.Object, len(namespaces)+2)
	err = runLimitedInspections(ctx, len(batches), environmentDeploymentCheckConcurrency, func(ctx context.Context, i int) error {
		var err error
		switch i {
		case 0:
			batches[i], err = b.retainedList(ctx, "inventory-cluster", "get", retainedClusterKinds, "-l", "rtk.realtek.com/stack="+stack, "-o", "json")
		case 1:
			batches[i], err = b.retainedList(ctx, "inventory-webhooks", "get", "validatingwebhookconfiguration", "-o", "json")
		default:
			name := deploymentplan.String(deploymentplan.Map(namespaces[i-2]["metadata"])["name"])
			batches[i], err = b.retainedList(ctx, "inventory-namespace-"+name, "get", environmentNamespacedInventoryKinds, "--namespace", name, "-o", "json")
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	resources := make([]deploymentplan.Object, 0, len(namespaces))
	for i, ns := range namespaces {
		resources = append(resources, ns)
		resources = append(resources, batches[i+2]...)
	}
	resources = append(resources, batches[0]...)
	// One unfiltered list must cover both stack-labelled and Helm-owned webhooks.
	for _, o := range batches[1] {
		if o["kind"] != "ValidatingWebhookConfiguration" {
			return nil, errors.New("invalid webhook inventory kind")
		}
		labels := deploymentplan.Map(deploymentplan.Map(o["metadata"])["labels"])
		if labels["rtk.realtek.com/stack"] == stack || environmentIngressAdmissionOwner(o, stack) {
			resources = append(resources, o)
		}
	}
	return resources, ctx.Err()
}
