package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"time"

	"gopkg.in/yaml.v3"
)

// Sample the selected API clock once after listing the Leases. A workload's
// renewTime is never itself a clock source: all owners may have stopped.
// Use only the server and CA from the frozen single-cluster configuration.
// Neither a user credential nor a response body is needed to read Date.
func (b environmentKubernetesBackend) doctorLeaseClock(ctx context.Context) (time.Time, error) {
	unavailable := errors.New("kubernetes step=lease-clock [LEASE_CLOCK_UNAVAILABLE]")
	var config struct {
		Clusters []struct {
			Cluster struct {
				Server string `yaml:"server"`
				CA     string `yaml:"certificate-authority-data"`
				Name   string `yaml:"tls-server-name"`
			} `yaml:"cluster"`
		} `yaml:"clusters"`
	}
	if yaml.Unmarshal(b.KubeconfigContent, &config) != nil || len(config.Clusters) != 1 {
		return time.Time{}, unavailable
	}
	cluster := config.Clusters[0].Cluster
	api, err := url.Parse(cluster.Server)
	if err != nil || api.Scheme != "https" || api.Host == "" || api.User != nil || api.RawQuery != "" || api.Fragment != "" {
		return time.Time{}, unavailable
	}
	ca, err := base64.StdEncoding.Strict().DecodeString(cluster.CA)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return time.Time{}, unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api.JoinPath("version").String(), nil)
	if err != nil {
		return time.Time{}, unavailable
	}
	req.Header.Set("Cache-Control", "no-cache, no-store")
	// RoundTrip never follows redirects. Only the pinned TLS endpoint can
	// supply the clock, even when it denies anonymous discovery.
	transport := &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: cluster.Name, MinVersion: tls.VersionTLS12}}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}, errors.Join(unavailable, ctx.Err())
		}
		return time.Time{}, unavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusUnauthorized, http.StatusForbidden:
	default:
		return time.Time{}, unavailable
	}
	dates := resp.Header.Values("Date")
	ages := resp.Header.Values("Age")
	if len(dates) != 1 || len(ages) > 1 || len(ages) == 1 && ages[0] != "0" {
		return time.Time{}, unavailable
	}
	date, err := http.ParseTime(dates[0])
	if err != nil || date.IsZero() {
		return time.Time{}, unavailable
	}
	return date.UTC(), nil
}
