package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// One transport per admission batch, using only the frozen operator context.
// No response cache, ambient credentials, redirects or cross-batch pooling.
type custodyProofClient struct {
	transport   *http.Transport
	base, token string
}

func newCustodyProofClient(b environmentKubernetesBackend) (*custodyProofClient, error) {
	invalid := &deploymentRuntimeError{"KUBE_CONFIG_UNAVAILABLE", "frozen custody reader identity is unavailable"}
	var cfg environmentKubeconfig
	if yaml.Unmarshal(b.KubeconfigContent, &cfg) != nil || len(cfg.Clusters) != 1 || len(cfg.Users) != 1 || len(cfg.Contexts) != 1 || cfg.Current == "" || cfg.Contexts[0].Name != cfg.Current || cfg.Contexts[0].Context["cluster"] != cfg.Clusters[0].Name || cfg.Contexts[0].Context["user"] != cfg.Users[0].Name {
		return nil, invalid
	}
	cluster, user := cfg.Clusters[0].Cluster, cfg.Users[0].User
	server := deploymentplan.String(cluster["server"])
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, invalid
	}
	roots := x509.NewCertPool()
	ca, err := base64.StdEncoding.Strict().DecodeString(deploymentplan.String(cluster["certificate-authority-data"]))
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return nil, invalid
	}
	config := &tls.Config{RootCAs: roots, ServerName: deploymentplan.String(cluster["tls-server-name"]), MinVersion: tls.VersionTLS12}
	token := deploymentplan.String(user["token"])
	if token == "" {
		cert, e1 := base64.StdEncoding.Strict().DecodeString(deploymentplan.String(user["client-certificate-data"]))
		key, e2 := base64.StdEncoding.Strict().DecodeString(deploymentplan.String(user["client-key-data"]))
		pair, e3 := tls.X509KeyPair(cert, key)
		if e1 != nil || e2 != nil || e3 != nil {
			return nil, invalid
		}
		config.Certificates = []tls.Certificate{pair}
	} else if user["client-certificate-data"] != nil || user["client-key-data"] != nil {
		return nil, invalid
	}
	return &custodyProofClient{transport: &http.Transport{TLSClientConfig: config, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 12, MaxConnsPerHost: 12, IdleConnTimeout: 30 * time.Second}, base: strings.TrimRight(server, "/"), token: token}, nil
}

func (c *custodyProofClient) get(ctx context.Context, path string, limit int64) ([]byte, error) {
	runtime := newDeploymentCheckRuntime(ctx, "dev")
	for attempt := 1; ; attempt++ {
		bounded, cancel := context.WithTimeout(ctx, runtime.requestTimeout)
		raw, err := c.read(bounded, path, limit)
		cancel()
		if err == nil || !transientDeploymentReadError(err) || attempt >= deploymentReadMaxAttempts || ctx.Err() != nil {
			return raw, err
		}
		select {
		case <-ctx.Done():
			return nil, classifyDeploymentRuntimeError(ctx, nil, ctx.Err(), false)
		case <-time.After(runtime.retryDelay):
		}
	}
}

func (c *custodyProofClient) read(ctx context.Context, path string, limit int64) (raw []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, &deploymentRuntimeError{"KUBE_CONFIG_UNAVAILABLE", "invalid custody endpoint"}
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Cache-Control", "no-store, no-cache")
	finish := beginDeploymentQuery(ctx, "kube-http")
	defer func() { finish(err) }()
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return nil, classifyDeploymentRuntimeError(ctx, []byte(err.Error()), err, false)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, classifyDeploymentRuntimeError(ctx, []byte(resp.Status), nil, false)
	}
	raw, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, classifyDeploymentRuntimeError(ctx, []byte(err.Error()), err, false)
	}
	if int64(len(raw)) > limit {
		return nil, &deploymentRuntimeError{"KUBE_INVALID_RESPONSE", "custody response exceeded limit"}
	}
	return raw, nil
}

func (b environmentKubernetesBackend) readCustodyObject(ctx context.Context, kind, namespace, name string) (deploymentplan.Object, error) {
	id := kind + "/" + namespace + "/" + name
	if b.custodyProof == nil {
		return b.Read(ctx, id)
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods/"
	if kind == "Job" {
		path = "/apis/batch/v1/namespaces/" + url.PathEscape(namespace) + "/jobs/"
	}
	raw, err := b.custodyProof.get(ctx, path+url.PathEscape(name), 32<<20)
	if err != nil {
		return nil, err
	}
	var o deploymentplan.Object
	if json.Unmarshal(raw, &o) != nil || deploymentplan.ID(o) != id {
		return nil, &deploymentRuntimeError{"KUBE_INVALID_RESPONSE", "custody object does not match selected resource"}
	}
	return o, nil
}
