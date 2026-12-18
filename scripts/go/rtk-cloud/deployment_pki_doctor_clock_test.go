package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func doctorClockFixture(t *testing.T, status int, dates ...string) environmentKubernetesBackend {
	t.Helper()
	return doctorClockResponse(t, status, dates, nil)
}

func doctorClockResponse(t *testing.T, status int, dates, ages []string) environmentKubernetesBackend {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.URL.Path != "/api-prefix/version" || req.Header.Get("Authorization") != "" || req.Header.Get("Cache-Control") == "" {
			t.Error("unexpected clock request")
		}
		w.Header()["Date"] = dates
		w.Header()["Age"] = ages
		if status == http.StatusFound {
			w.Header().Set("Location", "/do-not-follow")
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	raw, err := json.Marshal(map[string]any{"clusters": []any{map[string]any{"cluster": map[string]string{
		"server": server.URL + "/api-prefix", "certificate-authority-data": base64.StdEncoding.EncodeToString(ca),
	}}}, "users": []any{map[string]any{"user": map[string]string{"token": "fixture-private"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return environmentKubernetesBackend{KubeconfigContent: raw}
}

func TestPKIDoctorLeaseClock(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, offset := range []time.Duration{-15 * time.Second, 4 * time.Second, 15 * time.Second} {
		stamp := now.Add(offset)
		b := doctorClockFixture(t, http.StatusOK, stamp.Format(http.TimeFormat))
		got, err := b.doctorLeaseClock(t.Context())
		if err != nil || !got.Equal(stamp) {
			t.Fatalf("offset %v: %v %v", offset, got, err)
		}
	}
	date := now.Format(http.TimeFormat)
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		got, err := doctorClockFixture(t, status, date).doctorLeaseClock(t.Context())
		if err != nil || !got.Equal(now) {
			t.Fatal(got, err)
		}
	}
	mismatch := doctorClockFixture(t, http.StatusOK, date)
	mismatch.KubeconfigContent = bytes.Replace(mismatch.KubeconfigContent, []byte(`"server":`), []byte(`"tls-server-name":"other.invalid","server":`), 1)
	for _, b := range []environmentKubernetesBackend{
		{}, mismatch,
		doctorClockFixture(t, http.StatusOK),
		doctorClockFixture(t, http.StatusOK, "fixture-private"),
		doctorClockFixture(t, http.StatusOK, date, date),
		doctorClockResponse(t, http.StatusOK, []string{date}, []string{"30"}),
		doctorClockResponse(t, http.StatusOK, []string{date}, []string{"0", "30"}),
		doctorClockFixture(t, http.StatusFound, date),
		doctorClockFixture(t, http.StatusServiceUnavailable, date),
	} {
		stamp, err := b.doctorLeaseClock(t.Context())
		if err == nil || !stamp.IsZero() || !strings.Contains(err.Error(), "LEASE_CLOCK_UNAVAILABLE") || strings.Contains(err.Error(), "fixture-private") {
			t.Fatal(stamp, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := doctorClockFixture(t, 200, date).doctorLeaseClock(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
