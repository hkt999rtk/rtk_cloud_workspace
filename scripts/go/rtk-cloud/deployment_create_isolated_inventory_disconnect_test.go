package main

import (
	"encoding/json"
	"net"
	"testing"
	"time"
)

// kubectl may time out before the bridge's safety deadline. Its disconnected
// read must release generation waits instead of surviving into later checks.
func TestIsolatedInventoryDisconnectCancelsOriginalRead(t *testing.T) {
	m, g, _ := isolatedNativeCurrentObservationFixture(t, false)
	wait := make(chan struct{})
	done := make(chan struct{})
	g.Preparing = wait
	defer func() {
		m.mu.Lock()
		g.Preparing = nil
		m.mu.Unlock()
		close(wait)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("inventory handler did not finish during cleanup")
		}
	}()
	c := &isolatedMigrationController{capability: "original-test-capability", deployments: m}
	server, client := net.Pipe()
	go func() { c.handle(server); close(done) }()
	defer client.Close()
	if err := json.NewEncoder(client).Encode(map[string]string{"action": "native-inventory-verify", "capability": c.capability}); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("disconnected inventory read retained its generation wait")
	}
}

func TestIsolatedInventoryBridgeKeepsConnectedRead(t *testing.T) {
	c := &isolatedMigrationController{capability: "original-test-capability"}
	server, client := net.Pipe()
	defer client.Close()
	go c.handle(server)
	if err := client.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(client).Encode(map[string]string{"action": "native-inventory-verify", "capability": c.capability}); err != nil {
		t.Fatal(err)
	}
	var result isolatedMigrationResult
	if err := json.NewDecoder(client).Decode(&result); err != nil || result.Code != 0 || result.Error {
		t.Fatalf("connected original read failed: %v %+v", err, result)
	}
}
