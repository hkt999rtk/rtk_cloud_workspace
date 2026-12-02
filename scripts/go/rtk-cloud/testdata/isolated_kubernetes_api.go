// Standalone external Kubernetes API transport for isolated native processes.
// This fixture owns no deployment journal, PKI registry, ACK or certificate.
package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const fixtureAudience = "https://kubernetes.default.svc.cluster.local"

var fixtureName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,252}$`)

type fixtureAPI struct {
	objects string
	key     *rsa.PublicKey
	admin   string
}
type fixtureClaims struct {
	NamespaceUID string   `json:"rtk.test/namespace-uid,omitempty"`
	Issuer       string   `json:"iss"`
	Subject      string   `json:"sub"`
	Audience     []string `json:"aud"`
	IssuedAt     int64    `json:"iat"`
	NotBefore    int64    `json:"nbf"`
	Expires      int64    `json:"exp"`
	Kubernetes   struct {
		Namespace      string `json:"namespace"`
		ServiceAccount struct {
			Name string `json:"name"`
			UID  string `json:"uid"`
		} `json:"serviceaccount"`
	} `json:"kubernetes.io"`
}

func fixtureJSON(raw []byte, target any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("extra JSON")
	}
	return nil
}
func fixtureRead(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return nil, errors.New("invalid fixture file")
	}
	return io.ReadAll(io.LimitReader(file, 4<<20))
}
func (a *fixtureAPI) object(kind, namespace, name string) (map[string]any, bool, error) {
	if !fixtureName.MatchString(name) || (namespace != "" && !fixtureName.MatchString(namespace)) {
		return nil, false, errors.New("invalid fixture resource")
	}
	raw, err := fixtureRead(filepath.Join(a.objects, kind+"_"+namespace+"_"+name+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var object map[string]any
	if json.Unmarshal(raw, &object) != nil {
		return nil, false, errors.New("invalid fixture object")
	}
	meta, ok := object["metadata"].(map[string]any)
	actualNamespace, _ := meta["namespace"].(string)
	if !ok || object["kind"] != kind || meta["name"] != name || actualNamespace != namespace {
		return nil, false, errors.New("foreign fixture object")
	}
	if uid, ok := meta["uid"].(string); !ok || uid == "" {
		return nil, false, errors.New("fixture owner absent")
	}
	return object, true, nil
}
func (a *fixtureAPI) claims(token string) (fixtureClaims, error) {
	var claims fixtureClaims
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(token) > 32<<10 {
		return claims, errors.New("invalid JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	var header struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
		KeyID     string `json:"kid,omitempty"`
	}
	if err != nil || fixtureJSON(raw, &header) != nil || header.Algorithm != "RS256" || header.Type != "JWT" {
		return claims, errors.New("invalid JWT header")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || a.key == nil || rsa.VerifyPKCS1v15(a.key, crypto.SHA256, sum[:], signature) != nil {
		return claims, errors.New("invalid JWT signature")
	}
	raw, err = base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(raw, &claims) != nil {
		return claims, errors.New("invalid JWT claims")
	}
	now := time.Now().Unix()
	ns, sa := claims.Kubernetes.Namespace, claims.Kubernetes.ServiceAccount
	if claims.Issuer != fixtureAudience || !fixtureName.MatchString(ns) || !fixtureName.MatchString(sa.Name) || sa.UID == "" || claims.Subject != "system:serviceaccount:"+ns+":"+sa.Name || claims.Expires <= now || claims.NotBefore > now || claims.IssuedAt > now+1 || claims.IssuedAt <= 0 || claims.Expires <= claims.IssuedAt || len(claims.Audience) == 0 {
		return claims, errors.New("invalid JWT binding")
	}
	seen := map[string]bool{}
	for _, aud := range claims.Audience {
		if aud == "" || seen[aud] {
			return claims, errors.New("invalid JWT audience")
		}
		seen[aud] = true
	}
	namespace, found, err := a.object("Namespace", "", ns)
	if err != nil || !found {
		return claims, errors.New("namespace absent")
	}
	if claims.NamespaceUID != "" && namespace["metadata"].(map[string]any)["uid"] != claims.NamespaceUID {
		return claims, errors.New("namespace replaced")
	}
	object, found, err := a.object("ServiceAccount", ns, sa.Name)
	if err != nil || !found || object["metadata"].(map[string]any)["uid"] != sa.UID {
		return claims, errors.New("ServiceAccount replaced")
	}
	return claims, nil
}
func (a *fixtureAPI) reviewer(claims fixtureClaims) bool {
	files, err := filepath.Glob(filepath.Join(a.objects, "ClusterRoleBinding__*.json"))
	if err != nil {
		return false
	}
	for _, path := range files {
		raw, err := fixtureRead(path)
		if err != nil {
			continue
		}
		var binding struct {
			Kind     string
			RoleRef  struct{ APIGroup, Kind, Name string }
			Subjects []struct{ Kind, Name, Namespace string }
		}
		if json.Unmarshal(raw, &binding) != nil || binding.Kind != "ClusterRoleBinding" || binding.RoleRef.APIGroup != "rbac.authorization.k8s.io" || binding.RoleRef.Kind != "ClusterRole" || binding.RoleRef.Name != "system:auth-delegator" {
			continue
		}
		for _, subject := range binding.Subjects {
			if subject.Kind == "ServiceAccount" && subject.Name == claims.Kubernetes.ServiceAccount.Name && subject.Namespace == claims.Kubernetes.Namespace {
				return true
			}
		}
	}
	return false
}

// Native cleanup must carry the exact Role/ClusterRole bindings installed by
// the unchanged recipe. Same-namespace JWT possession alone grants no access.
func (a *fixtureAPI) resourceAllowed(actor fixtureClaims, verb, group, resource, namespace, name string) bool {
	type bindingDocument struct {
		Kind     string
		RoleRef  struct{ APIGroup, Kind, Name string }
		Subjects []struct{ Kind, Name, Namespace string }
	}
	checkRules := func(kind, ns, role string) bool {
		object, found, err := a.object(kind, ns, role)
		if err != nil || !found {
			return false
		}
		raw, err := json.Marshal(object)
		if err != nil {
			return false
		}
		var document struct {
			Kind  string
			Rules []struct{ APIGroups, Resources, ResourceNames, Verbs []string }
		}
		if json.Unmarshal(raw, &document) != nil || document.Kind != kind {
			return false
		}
		for _, rule := range document.Rules {
			if slices.Contains(rule.APIGroups, group) && slices.Contains(rule.Resources, resource) && slices.Contains(rule.ResourceNames, name) && slices.Contains(rule.Verbs, verb) {
				return true
			}
		}
		return false
	}
	patterns := []string{filepath.Join(a.objects, "ClusterRoleBinding__*.json")}
	if namespace != "" {
		patterns = append(patterns, filepath.Join(a.objects, "RoleBinding_"+namespace+"_*.json"))
	}
	for _, pattern := range patterns {
		paths, err := filepath.Glob(pattern)
		if err != nil {
			return false
		}
		for _, path := range paths {
			kind, ns := "ClusterRoleBinding", ""
			if strings.HasPrefix(filepath.Base(path), "RoleBinding_") {
				kind, ns = "RoleBinding", namespace
			}
			bindingName := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), kind+"_"+ns+"_"), ".json")
			object, found, err := a.object(kind, ns, bindingName)
			if err != nil || !found {
				continue
			}
			raw, err := json.Marshal(object)
			var binding bindingDocument
			if err != nil || json.Unmarshal(raw, &binding) != nil || binding.RoleRef.APIGroup != "rbac.authorization.k8s.io" || !fixtureName.MatchString(binding.RoleRef.Name) {
				continue
			}
			matched := false
			for _, subject := range binding.Subjects {
				if subject.Kind == "ServiceAccount" && subject.Name == actor.Kubernetes.ServiceAccount.Name && subject.Namespace == actor.Kubernetes.Namespace {
					matched = true
				}
			}
			if !matched {
				continue
			}
			if binding.Kind == "ClusterRoleBinding" && binding.RoleRef.Kind == "ClusterRole" && checkRules("ClusterRole", "", binding.RoleRef.Name) {
				return true
			}
			if binding.Kind == "RoleBinding" && namespace != "" {
				if binding.RoleRef.Kind == "Role" && checkRules("Role", namespace, binding.RoleRef.Name) {
					return true
				}
				if binding.RoleRef.Kind == "ClusterRole" && checkRules("ClusterRole", "", binding.RoleRef.Name) {
					return true
				}
			}
		}
	}
	return false
}

// Published serviceidentity/owner_lease.go uses only GET and full-resource
// PUT on pre-created named Leases. Native acquisition/renewal/release remains
// entirely in that process; this boundary supplies Kubernetes RBAC and CAS.
func (a *fixtureAPI) lease(w http.ResponseWriter, r *http.Request, actor fixtureClaims, admin bool, parts []string) {
	deny := func(code int, reason string) {
		fmt.Fprintf(os.Stderr, "isolated Kubernetes API route=identity-lease method=%s status=%d\n", r.Method, code)
		fixtureStatus(w, code, reason)
	}
	if r.URL.Path != "/"+strings.Join(parts, "/") || len(parts) != 7 || parts[0] != "apis" || parts[1] != "coordination.k8s.io" || parts[2] != "v1" || parts[3] != "namespaces" || parts[5] != "leases" || !fixtureName.MatchString(parts[4]) || !fixtureName.MatchString(parts[6]) {
		deny(404, "NotFound")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		deny(405, "MethodNotAllowed")
		return
	}
	namespace, name := parts[4], parts[6]
	if admin || actor.Kubernetes.Namespace != namespace || actor.NamespaceUID == "" {
		deny(403, "Forbidden")
		return
	}
	originalNamespace, found, err := a.object("Namespace", "", namespace)
	if err != nil || !found || originalNamespace["metadata"].(map[string]any)["uid"] != actor.NamespaceUID {
		deny(403, "Forbidden")
		return
	}
	verb := "get"
	if r.Method == http.MethodPut {
		verb = "update"
	}
	if !a.resourceAllowed(actor, verb, "coordination.k8s.io", "leases", namespace, name) {
		deny(403, "Forbidden")
		return
	}
	current, found, err := a.object("Lease", namespace, name)
	if err != nil {
		deny(503, "Unavailable")
		return
	}
	if !found {
		deny(404, "NotFound")
		return
	}
	if current["apiVersion"] != "coordination.k8s.io/v1" {
		deny(503, "Unavailable")
		return
	}
	if r.Method == http.MethodGet {
		fixtureReply(w, current)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (64<<10)+1))
	var desired map[string]any
	if err != nil || len(raw) > 64<<10 || fixtureJSON(raw, &desired) != nil || desired == nil {
		deny(400, "BadRequest")
		return
	}
	oldMeta := current["metadata"].(map[string]any)
	meta, ok := desired["metadata"].(map[string]any)
	if !ok || desired["apiVersion"] != current["apiVersion"] || desired["kind"] != "Lease" || meta["namespace"] != namespace || meta["name"] != name {
		deny(400, "BadRequest")
		return
	}
	version, versionOK := oldMeta["resourceVersion"].(string)
	if !versionOK || version == "" || meta["uid"] != oldMeta["uid"] || meta["resourceVersion"] != version {
		deny(409, "Conflict")
		return
	}
	// Native updateBody preserves the original full object while changing only
	// these four Lease fields. Deployment metadata and other spec fields stay
	// under their original owner; no identity or acknowledgment data is written.
	spec, ok := desired["spec"].(map[string]any)
	if !ok {
		deny(400, "BadRequest")
		return
	}
	oldSpec, _ := current["spec"].(map[string]any)
	for key, value := range spec {
		if !slices.Contains([]string{"holderIdentity", "leaseDurationSeconds", "renewTime", "leaseTransitions"}, key) && !reflect.DeepEqual(value, oldSpec[key]) {
			deny(400, "BadRequest")
			return
		}
	}
	for key, value := range oldSpec {
		if !slices.Contains([]string{"holderIdentity", "leaseDurationSeconds", "renewTime", "leaseTransitions"}, key) && !reflect.DeepEqual(spec[key], value) {
			deny(400, "BadRequest")
			return
		}
	}
	for key, value := range desired {
		if key != "spec" && !reflect.DeepEqual(value, current[key]) {
			deny(400, "BadRequest")
			return
		}
	}
	for key, value := range current {
		if key != "spec" && !reflect.DeepEqual(value, desired[key]) {
			deny(400, "BadRequest")
			return
		}
	}
	if holder, exists := spec["holderIdentity"]; exists {
		value, ok := holder.(string)
		if !ok || value == "" || len(value) > 128 {
			deny(400, "BadRequest")
			return
		}
	}
	duration, durationOK := spec["leaseDurationSeconds"].(float64)
	transitions, transitionsOK := spec["leaseTransitions"].(float64)
	renewed, renewOK := spec["renewTime"].(string)
	_, timeErr := time.Parse("2006-01-02T15:04:05.000000Z07:00", renewed)
	if !durationOK || duration < 1 || duration > 3600 || duration != float64(int64(duration)) || !transitionsOK || transitions < 0 || transitions > 2147483647 || transitions != float64(int64(transitions)) || !renewOK || timeErr != nil {
		deny(400, "BadRequest")
		return
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		deny(503, "Unavailable")
		return
	}
	meta["resourceVersion"] = hex.EncodeToString(nonce)
	encoded, err := json.Marshal(desired)
	if err != nil {
		deny(503, "Unavailable")
		return
	}
	file, err := os.CreateTemp(a.objects, ".lease-api-")
	if err != nil {
		deny(503, "Unavailable")
		return
	}
	defer os.Remove(file.Name())
	if file.Chmod(0600) != nil {
		file.Close()
		deny(503, "Unavailable")
		return
	}
	_, writeErr := file.Write(encoded)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil || os.Rename(file.Name(), filepath.Join(a.objects, "Lease_"+namespace+"_"+name+".json")) != nil {
		deny(503, "Unavailable")
		return
	}
	fixtureReply(w, desired)
}

func fixtureStatus(w http.ResponseWriter, code int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Failure", "reason": reason, "code": code})
}
func fixtureReply(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}
func (a *fixtureAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	leaseRoute := strings.HasPrefix(r.URL.Path, "/apis/coordination.k8s.io/v1/")
	started := time.Now()
	defer func() {
		if leaseRoute && time.Since(started) >= time.Second {
			fmt.Fprintf(os.Stderr, "isolated Kubernetes API route=identity-lease elapsed-ms=%d\n", time.Since(started).Milliseconds())
		}
	}()
	if r.URL.RawQuery != "" || r.URL.RawPath != "" {
		fixtureStatus(w, 400, "BadRequest")
		return
	}
	info, err := os.Lstat(a.objects)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		fixtureStatus(w, 503, "Unavailable")
		return
	}
	fd, err := syscall.Open(filepath.Join(a.objects, ".lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		fixtureStatus(w, 503, "Unavailable")
		return
	}
	lock := os.NewFile(uintptr(fd), "inventory lock")
	defer lock.Close()
	// Authentication, GET and TokenReview read one consistent inventory but
	// must not serialize all native readers with owner-Lease renewals.
	mode := syscall.LOCK_EX
	if r.Method == http.MethodGet || r.Method == http.MethodPost && r.URL.Path == "/apis/authentication.k8s.io/v1/tokenreviews" {
		mode = syscall.LOCK_SH
	}
	for {
		if r.Context().Err() != nil {
			fmt.Fprintln(os.Stderr, "isolated Kubernetes API stage=inventory-lock status=request-canceled")
			fixtureStatus(w, 503, "Unavailable")
			return
		}
		err := syscall.Flock(fd, mode|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			fixtureStatus(w, 503, "Unavailable")
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	if r.Context().Err() != nil {
		fixtureStatus(w, 503, "Unavailable")
		return
	}
	authorization := r.Header.Get("Authorization")
	if !strings.HasPrefix(authorization, "Bearer ") {
		fixtureStatus(w, 401, "Unauthorized")
		return
	}
	token := strings.TrimPrefix(authorization, "Bearer ")
	admin := a.admin != "" && subtle.ConstantTimeCompare([]byte(token), []byte(a.admin)) == 1
	var actor fixtureClaims
	if !admin {
		actor, err = a.claims(token)
		if err != nil || !slices.Contains(actor.Audience, fixtureAudience) {
			if leaseRoute {
				fmt.Fprintln(os.Stderr, "isolated Kubernetes API route=identity-lease status=401 stage=caller-authentication")
			}
			fixtureStatus(w, 401, "Unauthorized")
			return
		}
	}
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
		if !admin {
			fixtureStatus(w, 403, "Forbidden")
			return
		}
		fixtureReply(w, map[string]bool{"ok": true})
		return
	}
	if r.URL.Path == "/apis/authentication.k8s.io/v1/tokenreviews" && r.Method == http.MethodPost {
		if !admin && !a.reviewer(actor) {
			fmt.Fprintln(os.Stderr, "isolated Kubernetes API method=POST path=/apis/authentication.k8s.io/v1/tokenreviews status=403 stage=reviewer-authorization")
			fixtureStatus(w, 403, "Forbidden")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		var review struct {
			APIVersion string          `json:"apiVersion"`
			Kind       string          `json:"kind"`
			Metadata   json.RawMessage `json:"metadata,omitempty"`
			Status     json.RawMessage `json:"status,omitempty"`
			Spec       struct {
				Token     string   `json:"token"`
				Audiences []string `json:"audiences"`
			} `json:"spec"`
		}
		decodeErr := fixtureJSON(raw, &review)
		// The typed endpoint supplies omitted TypeMeta. Native OpenBao sends
		// Spec only; explicit conflicting API versions or kinds remain invalid.
		if err != nil || decodeErr != nil || review.APIVersion != "" && review.APIVersion != "authentication.k8s.io/v1" || review.Kind != "" && review.Kind != "TokenReview" {
			fmt.Fprintf(os.Stderr, "isolated Kubernetes API method=POST path=/apis/authentication.k8s.io/v1/tokenreviews status=400 stage=request-schema decode-valid=%t api-version-present=%t kind-present=%t\n", decodeErr == nil, review.APIVersion != "", review.Kind != "")
			fixtureStatus(w, 400, "BadRequest")
			return
		}
		audiences := review.Spec.Audiences
		if len(audiences) == 0 {
			audiences = []string{fixtureAudience}
		}
		target, err := a.claims(review.Spec.Token)
		var accepted []string
		for _, aud := range audiences {
			if aud == "" || slices.Contains(accepted, aud) {
				fixtureStatus(w, 400, "BadRequest")
				return
			}
			if slices.Contains(target.Audience, aud) {
				accepted = append(accepted, aud)
			}
		}
		status := map[string]any{"authenticated": false}
		if err == nil && len(accepted) > 0 {
			status = map[string]any{"authenticated": true, "audiences": accepted, "user": map[string]any{"username": target.Subject, "uid": target.Kubernetes.ServiceAccount.UID, "groups": []string{"system:serviceaccounts", "system:serviceaccounts:" + target.Kubernetes.Namespace, "system:authenticated"}}}
		}
		fmt.Fprintf(os.Stderr, "isolated Kubernetes API method=POST path=/apis/authentication.k8s.io/v1/tokenreviews status=200 authenticated=%t\n", status["authenticated"] == true)
		fixtureReply(w, map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "status": status})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) >= 2 && parts[0] == "apis" && parts[1] == "coordination.k8s.io" {
		a.lease(w, r, actor, admin, parts)
		return
	}
	if len(parts) != 4 && len(parts) != 6 || len(parts) < 4 || parts[0] != "api" || parts[1] != "v1" || parts[2] != "namespaces" || !fixtureName.MatchString(parts[3]) {
		fixtureStatus(w, 404, "NotFound")
		return
	}
	namespace := parts[3]
	if !admin && actor.Kubernetes.Namespace != namespace {
		fixtureStatus(w, 403, "Forbidden")
		return
	}
	kind, name, objectNS := "Namespace", namespace, ""
	if len(parts) == 6 {
		if parts[4] != "secrets" || !fixtureName.MatchString(parts[5]) {
			fixtureStatus(w, 404, "NotFound")
			return
		}
		kind, name, objectNS = "Secret", parts[5], namespace
	}
	if r.Method != http.MethodGet && (r.Method != http.MethodDelete || kind != "Secret") {
		fixtureStatus(w, 405, "MethodNotAllowed")
		return
	}
	resource, verb := "namespaces", "get"
	if kind == "Secret" {
		resource = "secrets"
	}
	if r.Method == http.MethodDelete {
		verb = "delete"
	}
	if !admin && !a.resourceAllowed(actor, verb, "", resource, objectNS, name) {
		fixtureStatus(w, 403, "Forbidden")
		return
	}
	object, found, err := a.object(kind, objectNS, name)
	if err != nil {
		fixtureStatus(w, 503, "Unavailable")
		return
	}
	if !found {
		fixtureStatus(w, 404, "NotFound")
		return
	}
	if r.Method == http.MethodGet {
		fixtureReply(w, object)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	var options struct {
		APIVersion    string `json:"apiVersion"`
		Kind          string `json:"kind"`
		Preconditions struct {
			UID             string `json:"uid"`
			ResourceVersion string `json:"resourceVersion"`
		} `json:"preconditions"`
	}
	if err != nil || fixtureJSON(raw, &options) != nil || options.APIVersion != "v1" || options.Kind != "DeleteOptions" || options.Preconditions.UID == "" || options.Preconditions.ResourceVersion == "" {
		fixtureStatus(w, 400, "BadRequest")
		return
	}
	meta := object["metadata"].(map[string]any)
	if meta["uid"] != options.Preconditions.UID || meta["resourceVersion"] != options.Preconditions.ResourceVersion {
		fixtureStatus(w, 409, "Conflict")
		return
	}
	if os.Remove(filepath.Join(a.objects, "Secret_"+namespace+"_"+name+".json")) != nil {
		fixtureStatus(w, 503, "Unavailable")
		return
	}
	fixtureReply(w, map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Success", "code": 200})
}
func main() {
	listen := flag.String("listen", ":443", "fixture listener")
	objects := flag.String("objects", "", "isolated Kubernetes inventory")
	cert := flag.String("tls-cert", "", "fixture TLS certificate")
	key := flag.String("tls-key", "", "fixture TLS key")
	public := flag.String("public-key", "", "fixture JWT public key")
	admin := flag.String("admin-token", "", "parent readiness credential")
	flag.Parse()
	fail := func() { fmt.Fprintln(os.Stderr, "isolated Kubernetes API configuration invalid"); os.Exit(1) }
	if !filepath.IsAbs(*objects) || !filepath.IsAbs(*cert) || !filepath.IsAbs(*key) || !filepath.IsAbs(*public) || !filepath.IsAbs(*admin) || flag.NArg() != 0 {
		fail()
	}
	raw, err := fixtureRead(*public)
	if err != nil {
		fail()
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "PUBLIC KEY" || len(bytes.TrimSpace(rest)) != 0 {
		fail()
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		fail()
	}
	rsaKey, ok := parsed.(*rsa.PublicKey)
	if !ok || rsaKey.N.BitLen() < 2048 {
		fail()
	}
	token, err := fixtureRead(*admin)
	if err != nil || len(bytes.TrimSpace(token)) < 32 {
		fail()
	}
	pair, err := tls.LoadX509KeyPair(*cert, *key)
	if err != nil {
		fail()
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		fail()
	}
	fmt.Fprintln(os.Stdout, listener.Addr().String())
	server := &http.Server{Handler: &fixtureAPI{objects: *objects, key: rsaKey, admin: strings.TrimSpace(string(token))}, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 15 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}}
	if server.ServeTLS(listener, "", "") != nil {
		fmt.Fprintln(os.Stderr, "isolated Kubernetes API stopped")
		os.Exit(1)
	}
}
