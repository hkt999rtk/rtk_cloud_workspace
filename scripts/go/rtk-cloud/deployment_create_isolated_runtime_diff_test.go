package main

import (
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedRuntimeInputDifferenceNamesOnly(t *testing.T) {
	object := func(kind, name, uid, value string) deploymentplan.Object {
		return deploymentplan.Object{"kind": kind, "metadata": deploymentplan.Object{"namespace": "synthetic", "name": name, "uid": uid}, "data": deploymentplan.Object{"key": value}}
	}
	old := map[string]deploymentplan.Object{
		"ConfigMap/synthetic/session":   object("ConfigMap", "session", "one", "secret-old"),
		"StatefulSet/synthetic/openbao": object("StatefulSet", "openbao", "two", "same"),
	}
	current := map[string]deploymentplan.Object{
		"ConfigMap/synthetic/session": object("ConfigMap", "session", "one", "secret-new"),
		"Secret/synthetic/new":        object("Secret", "new", "three", "hidden"),
	}
	got := isolatedRuntimeInputDifference(old, current)
	if got != "added Secret/synthetic/new; changed ConfigMap/synthetic/session; missing StatefulSet/synthetic/openbao" {
		t.Fatalf("unexpected runtime difference: %s", got)
	}
	if strings.Contains(got, "secret-old") || strings.Contains(got, "secret-new") || strings.Contains(got, "hidden") {
		t.Fatal("runtime diagnostic exposed input content")
	}
	if got := isolatedRuntimeInputDifference(old, old); got != "no changed input identities" {
		t.Fatalf("identical inputs: %s", got)
	}
}
