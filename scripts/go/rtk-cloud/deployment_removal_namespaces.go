package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// Use the create catalog, never a namespace override from the caller's shell.
// Stop Billing first. Keep OpenBao and the platform databases available until
// the application controllers and their Pods are gone.
func removalNamespaces(stack, support string) []string {
	var names []string
	for _, ns := range lkeNamespaces(map[string]string{"CLOUD_STACK_NAME": stack, "SUPPORT_TICKETS_ENABLED": support}) {
		names = append(names, stack+"-"+ns.Key)
	}
	rank := func(name string) int {
		switch name {
		case stack + "-billing":
			return 0
		case stack + "-secrets":
			return 2
		case stack + "-platform":
			return 3
		default:
			return 1
		}
	}
	slices.SortStableFunc(names, func(a, b string) int { return rank(a) - rank(b) })
	return names
}

type removalNamespace struct{ Name, UID string }

// A stack prefix can flag unexpected resources, but never authorizes their removal.
func liveRemovalNamespaces(raw []byte, stack string, names []string, owners map[string]string) ([]removalNamespace, error) {
	var list struct {
		Items    []struct{ Metadata removalNamespace }
		Metadata struct{ Continue string }
	}
	if json.Unmarshal(raw, &list) != nil || list.Items == nil || list.Metadata.Continue != "" {
		return nil, errors.New("invalid removal namespace inventory")
	}
	live := map[string]string{}
	for _, item := range list.Items {
		m := item.Metadata
		if m.Name == "" || m.UID == "" {
			return nil, errors.New("incomplete removal namespace identity")
		}
		if !strings.HasPrefix(m.Name, stack+"-") {
			continue
		}
		if !slices.Contains(names, m.Name) || live[m.Name] != "" || (owners != nil && owners["Namespace//"+m.Name] != m.UID) {
			return nil, fmt.Errorf("unverified namespace in removal scope: %s", m.Name)
		}
		live[m.Name] = m.UID
	}
	var selected []removalNamespace
	for _, name := range names {
		if live[name] != "" {
			selected = append(selected, removalNamespace{name, live[name]})
		}
	}
	return selected, nil
}

func removalKubectl(kubeconfig string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kubeconfig)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

func verifyRemovalPodDrain(kubeconfig, ns string) error {
	body, err := removalKubectl(kubeconfig, "-n", ns, "get", "pods", "--field-selector=status.phase!=Succeeded,status.phase!=Failed", "-o", "json")
	if err != nil {
		return fmt.Errorf("verify stopped writers in %s: %w", ns, err)
	}
	var pods struct {
		Items    []json.RawMessage
		Metadata struct{ Continue string }
	}
	if json.Unmarshal(body, &pods) != nil || pods.Items == nil || pods.Metadata.Continue != "" {
		return fmt.Errorf("invalid Pod inventory in %s", ns)
	}
	if len(pods.Items) != 0 {
		return fmt.Errorf("writers not drained in %s: %d non-terminal Pods", ns, len(pods.Items))
	}
	return nil
}

func cleanupRemovalNamespaces(kubeconfig, stack, support string, owners map[string]string, purge bool) error {
	expected := removalNamespaces(stack, support)
	inventory := func() ([]removalNamespace, error) {
		raw, err := removalKubectl(kubeconfig, "get", "namespaces", "-o", "json")
		if err != nil {
			return nil, fmt.Errorf("read removal namespaces: %w", err)
		}
		return liveRemovalNamespaces(raw, stack, expected, owners)
	}
	initial, err := inventory()
	if err != nil {
		return err
	}
	// Other workloads can take minutes to terminate. Reconfirm the same namespace
	// identities and the first writer group at both destructive boundaries.
	recheck := func() error {
		current, err := inventory()
		if err != nil {
			return err
		}
		if !slices.Equal(initial, current) {
			return errors.New("namespace identity changed during removal")
		}
		if len(current) > 0 && current[0].Name == stack+"-billing" {
			return verifyRemovalPodDrain(kubeconfig, current[0].Name)
		}
		return nil
	}
	// Foreground deletion drains Jobs/ReplicaSets too. A standalone or terminating
	// Pod is not proof of a stopped writer, even if the parent has disappeared.
	for _, target := range initial {
		ns := target.Name
		if ns == stack+"-platform" {
			if err := recheck(); err != nil {
				return err
			}
		}
		for _, group := range []string{"cronjob", "deployment,statefulset,daemonset,job"} {
			if _, err := removalKubectl(kubeconfig, "-n", ns, "delete", group, "--all", "--ignore-not-found=true", "--cascade=foreground", "--wait=true", "--timeout=2m"); err != nil {
				return fmt.Errorf("stop writers in %s (%s): %w", ns, group, err)
			}
		}

		if err := verifyRemovalPodDrain(kubeconfig, ns); err != nil {
			return err
		}
	}
	if err := recheck(); err != nil {
		return err
	}
	// Do not touch storage, service identities or policies until every drain passed.
	for _, target := range initial {
		ns := target.Name
		for _, group := range []string{"service,ingress,networkpolicy", "configmap,secret,serviceaccount,role,rolebinding", "horizontalpodautoscaler,poddisruptionbudget"} {
			if _, err := removalKubectl(kubeconfig, "-n", ns, "delete", group, "--all", "--ignore-not-found=true"); err != nil {
				return fmt.Errorf("clean %s in %s: %w", group, ns, err)
			}
		}
		if !purge {
			continue
		}
		if _, err := removalKubectl(kubeconfig, "-n", ns, "delete", "pvc", "--all", "--ignore-not-found=true"); err != nil {
			return fmt.Errorf("clean PVCs in %s: %w", ns, err)
		}
		if _, err := removalKubectl(kubeconfig, "delete", "namespace", ns, "--ignore-not-found=true"); err != nil {
			return fmt.Errorf("clean namespace %s: %w", ns, err)
		}
	}
	return nil
}
