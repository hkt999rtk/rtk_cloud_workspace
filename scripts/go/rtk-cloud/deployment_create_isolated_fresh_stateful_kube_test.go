package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// installIsolatedFreshStatefulKube creates an empty, private simulated API.
// No controller readiness is inferred from a stored object.  The caller must
// explicitly connect separate verified runtime bridges for supported workloads.
func installIsolatedFreshStatefulKube(t *testing.T, store secretStore, kube []byte, bin string) (map[string]string, string) {
	t.Helper()
	if len(kube) == 0 || !filepath.IsAbs(bin) {
		t.Fatal("isolated kubeconfig and binary directory required")
	}
	frozen, err := newEnvironmentKubernetesBackend(string(kube), store.Environment)
	if err != nil || frozen.Store.Root != store.Root {
		t.Fatal("selected synthetic Kubernetes identity cannot be frozen", err)
	}
	_, dir, calls := unifiedSessionNativeBackend(t, store, map[string]deploymentplan.Object{}, nil)
	// The numbered t.TempDir child inherits umask; this shared API inventory
	// must be private independently of the caller's test process permissions.
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal("private isolated Kubernetes inventory unavailable", err)
	}
	expected := filepath.Join(dir, "expected-kubeconfig")
	if err := os.WriteFile(expected, frozen.KubeconfigContent, 0600); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(dir, "unified-kubectl.py")
	source, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	code := string(source)
	oldKube := "    if f.read() != b'isolated-native-kubeconfig': sys.exit(72)"
	newKube := "    if f.read() != open(os.environ['RTK_FRESH_EXPECTED_KUBECONFIG'], 'rb').read(): sys.exit(72)"
	oldWait := "    elif ('rollout' in a and 'status' in a) or 'wait' in a:\n        if os.path.exists(os.path.join(root, 'fail-ready')): fail('not ready')"
	newWait := `    elif ('rollout' in a and 'status' in a) or 'wait' in a:
        args = list(a)
        if len(args) != 6 or args[0] not in ('--namespace','-n') or args[2:4] != ['wait','--for=delete'] or not re.fullmatch(r'--timeout=[1-9][0-9]*s', args[5]): fail('isolated controller readiness is not implemented')
        namespace, target = args[1], args[4].split('/')
        if len(target) != 2 or not namespace.startswith('video-cloud-'+os.environ['RTK_FRESH_ENVIRONMENT']+'-'): fail('unsupported deletion wait')
        kind = {'deployment':'Deployment','job':'Job','pod':'Pod'}.get(target[0].lower())
        name = target[1]
        if kind is None or not re.fullmatch(r'[a-z0-9]([-a-z0-9]*[a-z0-9])?', name): fail('unsupported deletion wait')
        if kind == 'Job' and not re.fullmatch(r'pki-custody-inspect-[0-9a-f]{32}', name) or kind == 'Pod' and name != 'openbao-0': fail('unsupported deletion wait')
        if load(path(kind, namespace, name)) is not None: fail('original resource still exists')`
	oldGet := "    if a[0] == 'get':\n"
	newGet := `    # The custody helper uses kubectl's split --raw argument form.
    if len(a) == 5 and a[:2] == ['delete','--raw'] and a[3:] == ['-f','-']:
        a = ['delete','--raw='+a[2],'-f','-']
    # Canonicalize read-only namespace flags without changing exec/wait RPCs.
    if len(a) >= 3 and a[0] in ('-n', '--namespace') and a[2] == 'get':
        a = a[2:] + ['--namespace', a[1]]
    elif len(a) >= 2 and a[0].startswith('--namespace=') and a[1] == 'get':
        a = a[1:] + ['--namespace', a[0].split('=', 1)[1]]
    if a and a[0] == 'get':
        normalized = []
        for arg in a:
            if arg == '-n': normalized.append('--namespace')
            elif arg == '-A': normalized.append('--all-namespaces')
            elif arg.startswith('--namespace='): normalized.extend(['--namespace', arg.split('=', 1)[1]])
            elif arg == '--selector': normalized.append('-l')
            elif arg.startswith('--selector=') or arg.startswith('-l='): normalized.extend(['-l', arg.split('=', 1)[1]])
            else: normalized.append(arg)
        a = normalized
        positions = [i for i, arg in enumerate(a) if arg == '--namespace']
        if len(positions) > 1 or (positions and '--all-namespaces' in a): fail('ambiguous read namespace')
        if positions and (positions[0] + 1 >= len(a) or not a[positions[0]+1] or a[positions[0]+1].startswith('-')): fail('invalid read namespace')
        positions = [i for i, arg in enumerate(a) if arg == '-l']
        if len(positions) > 1 or positions and (positions[0] + 1 >= len(a) or not a[positions[0]+1] or a[positions[0]+1].startswith('-')): fail('invalid read selector')
    if a == ['get', '--raw=/readyz']:
        print('ok')
    elif a[0] == 'get':
        if len(a) > 2 and not a[2].startswith('-'):
            kinds = ('Node Namespace Deployment StatefulSet DaemonSet ReplicaSet Pod Job CronJob Service ConfigMap Secret PersistentVolume PersistentVolumeClaim ServiceAccount Role RoleBinding NetworkPolicy Ingress PodDisruptionBudget HorizontalPodAutoscaler Lease ClusterRole ClusterRoleBinding IngressClass ValidatingWebhookConfiguration StorageClass').split()
            canonical = {kind.lower(): kind for kind in kinds}
            canonical.update({(key[:-1]+'ies' if key.endswith('y') else key+'es' if key.endswith('s') else key+'s'): value for key,value in list(canonical.items())})
            kind = canonical.get(a[1].lower())
            if kind is None: fail('unsupported named read kind')
            namespace = a[a.index('--namespace')+1] if '--namespace' in a else ''
            cluster = kind in ('Node','Namespace','PersistentVolume','ClusterRole','ClusterRoleBinding','IngressClass','ValidatingWebhookConfiguration','StorageClass')
            if cluster: namespace = ''
            elif not namespace or '--all-namespaces' in a: fail('named read requires one namespace')
            tail = a[3:]
            output = False
            while tail:
                if len(tail) >= 2 and tail[:2] == ['-o','json']: output = True; tail = tail[2:]
                elif len(tail) >= 2 and tail[0] == '--namespace': tail = tail[2:]
                elif tail[0] == '--ignore-not-found=true': tail = tail[1:]
                else: fail('unsupported named read arguments')
            if not output: fail('named read requires JSON output')
            obj = load(path(kind, namespace, a[2]))
            if obj is None:
                if '--ignore-not-found=true' not in a: fail('NotFound')
            else:
                meta = obj.get('metadata', {})
                if obj.get('kind') != kind or meta.get('name') != a[2] or meta.get('namespace','') != namespace: fail('named read owner differs')
                print(json.dumps(obj))
            sys.exit(0)
`
	oldList := `            if kind == 'namespace': items = [o for o in objs if o.get('kind') == 'Namespace']
            elif kind == 'validatingwebhookconfiguration': items = [o for o in objs if o.get('kind') == 'ValidatingWebhookConfiguration']
            elif ns is not None: items = [o for o in objs if o.get('metadata', {}).get('namespace', '') == ns]
            elif '-l' in a:
                label = a[a.index('-l')+1].split('=', 1)
                items = [o for o in objs if not o.get('metadata', {}).get('namespace') and o.get('metadata', {}).get('labels', {}).get(label[0]) == label[1]]
            else: fail('unsupported inventory')`
	newList := `            aliases = {'namespaces':'namespace','pods':'pod','deployments':'deployment','statefulsets':'statefulset','daemonsets':'daemonset','nodes':'node','ingresses':'ingress','replicasets':'replicaset','services':'service','configmaps':'configmap','secrets':'secret','persistentvolumeclaims':'persistentvolumeclaim','persistentvolumes':'persistentvolume','serviceaccounts':'serviceaccount','leases':'lease','jobs':'job','cronjobs':'cronjob','roles':'role','rolebindings':'rolebinding','networkpolicies':'networkpolicy','poddisruptionbudgets':'poddisruptionbudget','horizontalpodautoscalers':'horizontalpodautoscaler','clusterroles':'clusterrole','clusterrolebindings':'clusterrolebinding','ingressclasses':'ingressclass','validatingwebhookconfigurations':'validatingwebhookconfiguration'}
            known = set('node namespace deployment statefulset daemonset replicaset pod job cronjob service configmap secret persistentvolume persistentvolumeclaim serviceaccount role rolebinding networkpolicy ingress poddisruptionbudget horizontalpodautoscaler lease clusterrole clusterrolebinding ingressclass validatingwebhookconfiguration'.split())
            requested = {aliases.get(k, k) for k in kind.lower().split(',')}
            if not requested or not requested.issubset(known): fail('unsupported inventory kind')
            items = [o for o in objs if o.get('kind', '').lower() in requested]
            if ns is not None: items = [o for o in items if o.get('metadata', {}).get('namespace', '') == ns]
            elif not requested.issubset({'node', 'namespace', 'persistentvolume', 'validatingwebhookconfiguration'}) and '-l' not in a and '--all-namespaces' not in a: fail('unsupported inventory scope')
            if '-l' in a:
                selectors = []
                for part in a[a.index('-l')+1].split(','):
                    equality = re.fullmatch(r'\s*([^=!,()\s]+)\s*(?:==|=)\s*([^=!,()\s]*)\s*', part)
                    if equality is None: fail('unsupported read selector')
                    selectors.append(equality.groups())
                items = [o for o in items if all(o.get('metadata', {}).get('labels', {}).get(k) == v for k, v in selectors)]`
	oldDelete := `        url = urllib.parse.urlparse(a[1][6:]); parts = url.path.split('/')
        if len(parts) != 8 or parts[1:4] != ['apis','coordination.k8s.io','v1'] or parts[4] != 'namespaces' or parts[6] != 'leases': fail('unsupported delete')`
	newDelete := `        url = urllib.parse.urlparse(a[1][6:]); parts = url.path.split('/')
        if len(parts) == 7 and parts[1:4] == ['api','v1','namespaces'] and parts[5] == 'secrets':
            namespace, name = urllib.parse.unquote(parts[4]), urllib.parse.unquote(parts[6])
            stack = 'video-cloud-'+os.environ['RTK_FRESH_ENVIRONMENT']
            session = re.fullmatch(r'service-bootstrap-([a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12})', name)
            if url.scheme or url.netloc or url.fragment or url.query or not re.fullmatch(r'[a-z0-9]([-a-z0-9]*[a-z0-9])?', namespace) or not namespace.startswith(stack+'-') or session is None or url.path != '/api/v1/namespaces/'+namespace+'/secrets/'+name: fail('unsupported bootstrap Secret delete')
            raw = sys.stdin.buffer.read((64 << 10)+1)
            if len(raw) > 64 << 10: fail('invalid bootstrap Secret DeleteOptions')
            try: options = json.loads(raw)
            except (ValueError, TypeError): fail('invalid bootstrap Secret DeleteOptions')
            if not isinstance(options, dict) or set(options) - {'apiVersion','kind','preconditions','dryRun'} or options.get('apiVersion') != 'v1' or options.get('kind') != 'DeleteOptions' or ('dryRun' in options and options['dryRun'] != ['All']): fail('invalid bootstrap Secret DeleteOptions')
            file = path('Secret', namespace, name); old = load(file)
            if old is None: fail('NotFound')
            meta = old.get('metadata', {})
            labels = meta.get('labels', {})
            if old.get('apiVersion') != 'v1' or old.get('kind') != 'Secret' or meta.get('namespace') != namespace or meta.get('name') != name or not isinstance(meta.get('uid'), str) or not meta['uid'] or not isinstance(meta.get('resourceVersion'), str) or not meta['resourceVersion'] or meta.get('deletionTimestamp') is not None or not isinstance(labels, dict) or labels.get('rtk.realtek.com/stack') != stack or labels.get('rtk.cloud/bootstrap-session') != session[1]: fail('bootstrap Secret owner differs')
            if options.get('preconditions') != {'uid':meta['uid'],'resourceVersion':meta['resourceVersion']}: fail('Conflict')
            # Production owns the original frozen retirement intent and writes
            # its absence receipt after this real conditional API deletion.
            if 'dryRun' not in options: os.unlink(file)
            print('{}')
            sys.exit(0)
        if len(parts) == 7 and parts[1:4] == ['api','v1','namespaces'] and parts[5] == 'pods':
            namespace, name = urllib.parse.unquote(parts[4]), urllib.parse.unquote(parts[6])
            if url.scheme or url.netloc or url.fragment or name != 'openbao-0' or not namespace.endswith('-'+os.environ['RTK_FRESH_ENVIRONMENT']+'-secrets') or url.path != '/api/v1/namespaces/'+namespace+'/pods/'+name: fail('unsupported Pod delete')
            query = urllib.parse.parse_qs(url.query, keep_blank_values=True)
            if query and query != {'dryRun':['All']}: fail('unsupported Pod delete query')
            raw = sys.stdin.buffer.read((64 << 10)+1)
            if len(raw) > 64 << 10: fail('invalid Pod DeleteOptions')
            try: options = json.loads(raw)
            except (ValueError, TypeError): fail('invalid Pod DeleteOptions')
            if not isinstance(options, dict) or set(options) - {'apiVersion','kind','propagationPolicy','preconditions','dryRun'} or options.get('apiVersion') != 'v1' or options.get('kind') != 'DeleteOptions' or options.get('propagationPolicy') != 'Foreground' or ('dryRun' in options and options['dryRun'] != ['All']): fail('invalid Pod DeleteOptions')
            file = path('Pod', namespace, name); old = load(file)
            if old is None: fail('NotFound')
            meta = old.get('metadata', {})
            controller = load(path('StatefulSet', namespace, 'openbao')) or {}
            ownermeta = controller.get('metadata', {})
            stack = ownermeta.get('labels', {}).get('rtk.realtek.com/stack', '')
            owners = meta.get('ownerReferences', [])
            if old.get('apiVersion') != 'v1' or old.get('kind') != 'Pod' or meta.get('namespace') != namespace or meta.get('name') != name or not meta.get('uid') or not meta.get('resourceVersion'): fail('Pod owner differs')
            if controller.get('apiVersion') != 'apps/v1' or controller.get('kind') != 'StatefulSet' or ownermeta.get('namespace') != namespace or ownermeta.get('name') != 'openbao' or not ownermeta.get('uid') or not stack or namespace != stack+'-secrets' or len(owners) != 1: fail('Pod controller differs')
            owner = owners[0]
            if not isinstance(owner, dict) or owner.get('apiVersion') != 'apps/v1' or owner.get('kind') != 'StatefulSet' or owner.get('name') != 'openbao' or owner.get('uid') != ownermeta['uid'] or owner.get('controller') is not True: fail('Pod controller differs')
            if options.get('preconditions') != {'uid':meta['uid'],'resourceVersion':meta['resourceVersion']}: fail('Conflict')
            if 'dryRun' not in options and 'dryRun' not in query: os.unlink(file)
            print('{}')
            sys.exit(0)
        if len(parts) == 8 and parts[1:4] == ['apis','apps','v1'] and parts[4] == 'namespaces' and parts[6] == 'deployments':
            namespace, name = urllib.parse.unquote(parts[5]), urllib.parse.unquote(parts[7])
            if url.scheme or url.netloc or url.fragment or not re.fullmatch(r'[a-z0-9]([-a-z0-9]*[a-z0-9])?', namespace) or not re.fullmatch(r'[a-z0-9]([-a-z0-9]*[a-z0-9])?', name) or url.path != '/apis/apps/v1/namespaces/'+namespace+'/deployments/'+name: fail('unsupported Deployment delete')
            query = urllib.parse.parse_qs(url.query, keep_blank_values=True)
            if query and query != {'dryRun':['All']}: fail('unsupported Deployment delete query')
            raw = sys.stdin.buffer.read((64 << 10)+1)
            if len(raw) > 64 << 10: fail('invalid Deployment DeleteOptions')
            try: options = json.loads(raw)
            except (ValueError, TypeError): fail('invalid Deployment DeleteOptions')
            if not isinstance(options, dict) or set(options) - {'apiVersion','kind','propagationPolicy','preconditions','dryRun'} or options.get('apiVersion') != 'v1' or options.get('kind') != 'DeleteOptions' or options.get('propagationPolicy') != 'Foreground' or ('dryRun' in options and options['dryRun'] != ['All']): fail('invalid Deployment DeleteOptions')
            file = path('Deployment', namespace, name); old = load(file)
            if old is None: fail('NotFound')
            meta = old.get('metadata', {})
            stack = meta.get('labels', {}).get('rtk.realtek.com/stack', '')
            if old.get('apiVersion') != 'apps/v1' or old.get('kind') != 'Deployment' or meta.get('namespace') != namespace or meta.get('name') != name or not meta.get('uid') or not meta.get('resourceVersion') or meta.get('deletionTimestamp') is not None: fail('Deployment owner differs')
            if stack != 'video-cloud-'+os.environ['RTK_FRESH_ENVIRONMENT'] or not namespace.startswith(stack+'-'): fail('Deployment stack owner differs')
            if options.get('preconditions') != {'uid':meta['uid'],'resourceVersion':meta['resourceVersion']}: fail('Conflict')
            # The authenticated native controller hook owns actual process stop
            # and UID-bound child GC. This API deletes only the admitted parent.
            if 'dryRun' not in options and 'dryRun' not in query: os.unlink(file)
            print('{}')
            sys.exit(0)
        if len(parts) == 8 and parts[1:4] == ['apis','batch','v1'] and parts[4] == 'namespaces' and parts[6] == 'jobs':
            namespace, name = urllib.parse.unquote(parts[5]), urllib.parse.unquote(parts[7])
            if url.scheme or url.netloc or url.fragment or url.query or not re.fullmatch(r'pki-custody-inspect-[0-9a-f]{32}', name) or url.path != '/apis/batch/v1/namespaces/'+namespace+'/jobs/'+name: fail('unsupported custody Job delete')
            raw = sys.stdin.buffer.read((64 << 10)+1)
            if len(raw) > 64 << 10: fail('invalid custody Job DeleteOptions')
            try: options = json.loads(raw)
            except (ValueError, TypeError): fail('invalid custody Job DeleteOptions')
            if not isinstance(options, dict) or set(options) != {'apiVersion','kind','preconditions','gracePeriodSeconds','propagationPolicy'} or options.get('apiVersion') != 'v1' or options.get('kind') != 'DeleteOptions' or type(options.get('gracePeriodSeconds')) is not int or options['gracePeriodSeconds'] != 0 or options.get('propagationPolicy') != 'Foreground': fail('invalid custody Job DeleteOptions')
            file = path('Job', namespace, name); old = load(file)
            if old is None: fail('NotFound')
            meta = old.get('metadata', {})
            stack = 'video-cloud-'+os.environ['RTK_FRESH_ENVIRONMENT']
            if old.get('apiVersion') != 'batch/v1' or old.get('kind') != 'Job' or meta.get('namespace') != namespace or meta.get('name') != name or not meta.get('uid') or meta.get('deletionTimestamp') is not None or meta.get('labels', {}).get('rtk.realtek.com/stack') != stack or not namespace.startswith(stack+'-'): fail('custody Job owner differs')
            if options.get('preconditions') != {'uid':meta['uid']}: fail('Conflict')
            # The native custody controller owns actual process stop and Pod GC.
            os.unlink(file)
            print('{}')
            sys.exit(0)
        if len(parts) != 8 or parts[1:4] != ['apis','coordination.k8s.io','v1'] or parts[4] != 'namespaces' or parts[6] != 'leases': fail('unsupported delete')`
	oldUID := "            meta['uid'] = 'fixture-' + uuid.uuid4().hex"
	newUID := "            meta['uid'] = str(uuid.uuid4())"
	oldSave := "        if '--dry-run=server' not in a: save(file, obj)"
	newSave := `        if kind in ('Deployment', 'StatefulSet', 'DaemonSet'):
            if old is None: meta['generation'] = 1
            else:
                generation = old.get('metadata', {}).get('generation')
                if type(generation) != int or generation < 1: fail('invalid generation')
                meta['generation'] = generation + (1 if old.get('spec') != obj.get('spec') else 0)
        if '--dry-run=server' not in a:
            namespace_ca = None
            publisher = os.path.join(root, '.namespace-ca.json')
            if kind == 'Namespace' and a[0] == 'create' and os.path.lexists(publisher):
                try:
                    fd = os.open(publisher, os.O_RDONLY | os.O_NOFOLLOW)
                    with os.fdopen(fd) as source:
                        info = os.fstat(source.fileno())
                        if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) != 0o600 or info.st_size > 4 << 20: fail('original namespace CA configuration unavailable')
                        binding = json.load(source)
                except (OSError, ValueError): fail('original namespace CA configuration unavailable')
                if not isinstance(binding, dict) or set(binding) != {'schema','ca_pem','namespaces'} or binding['schema'] != 'rtk.test.namespace-ca/v1' or not isinstance(binding['ca_pem'], str) or not binding['ca_pem'] or not isinstance(binding['namespaces'], dict): fail('original namespace CA configuration differs')
                if ns or not meta.get('uid') or meta.get('deletionTimestamp') is not None or name in binding['namespaces']: fail('original namespace CA owner differs')
                ca_file = path('ConfigMap', name, 'kube-root-ca.crt')
                if os.path.lexists(ca_file): fail('original namespace CA inventory already exists')
                ca_uid = str(uuid.uuid4())
                ca = {'apiVersion':'v1','kind':'ConfigMap','metadata':{'name':'kube-root-ca.crt','namespace':name,'uid':ca_uid,'resourceVersion':'1'},'data':{'ca.crt':binding['ca_pem']}}
                binding['namespaces'][name] = {'namespace_uid':meta['uid'],'configmap_uid':ca_uid,'configmap_version':'1'}
                namespace_ca = (ca_file, ca, binding)
            save(file, obj)
            if namespace_ca is not None:
                save(namespace_ca[0], namespace_ca[1])
                save(publisher, namespace_ca[2])`
	if strings.Count(code, oldKube) != 1 || strings.Count(code, oldWait) != 1 || strings.Count(code, oldGet) != 1 || strings.Count(code, oldList) != 1 || strings.Count(code, oldDelete) != 1 || strings.Count(code, oldUID) != 1 || strings.Count(code, oldSave) != 1 {
		t.Fatal("existing isolated Kubernetes protocol changed")
	}
	code = strings.Replace(code, oldKube, newKube, 1)
	code = strings.Replace(code, oldWait, newWait, 1)
	code = strings.Replace(code, oldGet, newGet, 1)
	code = strings.Replace(code, oldList, newList, 1)
	code = strings.Replace(code, oldDelete, newDelete, 1)
	code = strings.Replace(code, oldUID, newUID, 1)
	code = strings.Replace(code, oldSave, newSave, 1)
	code = strings.Replace(code, "import fcntl, glob, json, os, re, sys, time, urllib.parse, uuid", "import fcntl, glob, json, os, re, stat, sys, time, urllib.parse, uuid", 1)
	if err := os.WriteFile(scriptPath, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	launcher := `#!/bin/sh
umask 077
"$RTK_UNIFIED_PYTHON" "$RTK_UNIFIED_KUBECTL" "$@"
status=$?
shift 3
if [ "${1-}" = --namespace ]; then shift 2; fi
action=${1-other}
case "$action" in get|create|replace|delete|wait|rollout|auth) ;; *) action=other;; esac
kind=${2-other}
case "$kind" in namespace|Namespace|namespaces|pod|pods|deployment|Deployment|statefulset|StatefulSet|clusterrole|ClusterRole|configmap|ConfigMap|storageclass|StorageClass|validatingwebhookconfiguration|__NAMESPACED__|__CLUSTER__) ;; *) kind=other;; esac
printf '%s %s %s\n' "$action" "$kind" "$status" >> "$RTK_FRESH_SAFE_CALLS"
exit "$status"
`
	launcher = strings.ReplaceAll(launcher, "__NAMESPACED__", environmentNamespacedInventoryKinds)
	launcher = strings.ReplaceAll(launcher, "__CLUSTER__", environmentClusterInventoryKinds)
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{
		"RTK_UNIFIED_PYTHON":            os.Getenv("RTK_UNIFIED_PYTHON"),
		"RTK_UNIFIED_KUBECTL":           scriptPath,
		"RTK_LATE_NATIVE_OBJECTS":       dir,
		"RTK_LATE_NATIVE_CALLS":         calls,
		"RTK_FRESH_EXPECTED_KUBECONFIG": expected,
		"RTK_FRESH_ENVIRONMENT":         store.Environment,
		"RTK_FRESH_SAFE_CALLS":          filepath.Join(dir, "safe-calls.log"),
	}
	for k, v := range vars {
		if v == "" {
			t.Fatalf("missing private fixture variable %s", k)
		}
	}
	return vars, dir
}

func TestIsolatedFreshStatefulKubeStartsEmptyAndFailsClosed(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	bin := t.TempDir()
	ca := base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))
	kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
	vars, _ := installIsolatedFreshStatefulKube(t, store, kube, bin)
	frozen, err := newEnvironmentKubernetesBackend(string(kube), store.Environment)
	if err != nil || bytes.Equal(kube, frozen.KubeconfigContent) {
		t.Fatal("fixture must exercise the native kubeconfig normalization", err)
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, frozen.KubeconfigContent, 0600); err != nil {
		t.Fatal(err)
	}
	invoke := func(stdin []byte, args ...string) ([]byte, error) {
		c := exec.Command(filepath.Join(bin, "kubectl"), append([]string{"--kubeconfig", path, "--request-timeout=90s"}, args...)...)
		c.Env = []string{"PATH=/usr/bin:/bin"}
		for k, v := range vars {
			c.Env = append(c.Env, k+"="+v)
		}
		c.Stdin = bytes.NewReader(stdin)
		return c.CombinedOutput()
	}
	got, err := invoke(nil, "get", "Namespace", "example", "--ignore-not-found=true", "-o", "json")
	if err != nil || len(got) != 0 {
		t.Fatal("new inventory must be empty", string(got), err)
	}
	got, err = invoke(nil, "get", "--raw=/readyz")
	if err != nil || strings.TrimSpace(string(got)) != "ok" {
		t.Fatal("isolated API readiness is unavailable", string(got), err)
	}
	obj := []byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"example","labels":{"rtk.realtek.com/stack":"video-cloud-dev"}}}`)
	raw, err := invoke(obj, "create", "-f", "-", "-o", "json")
	if err != nil {
		t.Fatal("create failed", string(raw), err)
	}
	var created map[string]any
	if json.Unmarshal(raw, &created) != nil || !environmentBootstrapOwnerUUID.MatchString(deploymentplan.String(deploymentplan.Map(created["metadata"])["uid"])) {
		t.Fatal("missing native owner UID")
	}
	got, err = invoke(nil, "get", "Namespace", "example", "--ignore-not-found=true", "-o", "json")
	if err != nil || !bytes.Contains(got, []byte(deploymentplan.String(deploymentplan.Map(created["metadata"])["uid"]))) {
		t.Fatal("created owner missing", string(got), err)
	}
	for _, body := range []string{
		`{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"in-scope","labels":{"rtk.realtek.com/stack":"video-cloud-dev"}}}`,
		`{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"other-stack","labels":{"rtk.realtek.com/stack":"other"}}}`,
		`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"in-ns","namespace":"example"}}`,
		`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"other-ns","namespace":"foreign"}}`,
	} {
		if raw, err := invoke([]byte(body), "create", "-f", "-", "-o", "json"); err != nil {
			t.Fatal("cannot create isolated test object", string(raw), err)
		}
	}
	got, err = invoke(nil, "get", environmentClusterInventoryKinds, "-l", "rtk.realtek.com/stack=video-cloud-dev", "-o", "json")
	var clusterList struct {
		Items []deploymentplan.Object `json:"items"`
	}
	if err != nil || json.Unmarshal(got, &clusterList) != nil || len(clusterList.Items) != 1 || clusterList.Items[0]["kind"] != "ClusterRole" || deploymentplan.Map(clusterList.Items[0]["metadata"])["name"] != "in-scope" {
		t.Fatal("cluster inventory must filter type and stack", string(got), err)
	}
	got, err = invoke(nil, "get", environmentNamespacedInventoryKinds, "--namespace", "example", "-o", "json")
	var namespaceList struct {
		Items []deploymentplan.Object `json:"items"`
	}
	if err != nil || json.Unmarshal(got, &namespaceList) != nil || len(namespaceList.Items) != 1 || namespaceList.Items[0]["kind"] != "ConfigMap" || deploymentplan.Map(namespaceList.Items[0]["metadata"])["name"] != "in-ns" {
		t.Fatal("namespace inventory must filter type and namespace", string(got), err)
	}
	got, err = invoke(nil, "get", "persistentvolumes", "-o", "json")
	var volumes struct {
		Items []deploymentplan.Object `json:"items"`
	}
	if err != nil || json.Unmarshal(got, &volumes) != nil || volumes.Items == nil || len(volumes.Items) != 0 {
		t.Fatal("empty isolated PV inventory unavailable", string(got), err)
	}
	volume := []byte(`{"apiVersion":"v1","kind":"PersistentVolume","metadata":{"name":"test-pv"},"spec":{"claimRef":{"name":"test-pvc","namespace":"example"}}}`)
	if raw, err := invoke(volume, "create", "-f", "-", "-o", "json"); err != nil {
		t.Fatal("cannot create isolated PV object", string(raw), err)
	}
	got, err = invoke(nil, "get", "persistentvolumes", "-o", "json")
	if err != nil || json.Unmarshal(got, &volumes) != nil || len(volumes.Items) != 1 || volumes.Items[0]["kind"] != "PersistentVolume" || deploymentplan.Map(volumes.Items[0]["metadata"])["name"] != "test-pv" {
		t.Fatal("PV inventory includes wrong objects", string(got), err)
	}
	for _, kind := range []string{"Deployment", "StatefulSet"} {
		body := deploymentplan.Object{"apiVersion": "apps/v1", "kind": kind, "metadata": deploymentplan.Object{"name": "generation-test", "namespace": "example"}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "app", "image": "synthetic"}}}}}}
		raw, _ := json.Marshal(body)
		dry, err := invoke(raw, "create", "-f", "-", "-o", "json", "--dry-run=server")
		var predicted deploymentplan.Object
		if err != nil || json.Unmarshal(dry, &predicted) != nil || deploymentplan.Map(predicted["metadata"])["generation"] != float64(1) {
			t.Fatal("dry-run creation generation differs", kind, err)
		}
		got, err := invoke(nil, "get", kind, "generation-test", "--namespace", "example", "--ignore-not-found=true", "-o", "json")
		if err != nil || len(got) != 0 {
			t.Fatal("dry-run wrote the resource", kind, err)
		}
		createdRaw, err := invoke(raw, "create", "-f", "-", "-o", "json")
		var created deploymentplan.Object
		if err != nil || json.Unmarshal(createdRaw, &created) != nil || deploymentplan.Map(created["metadata"])["generation"] != float64(1) {
			t.Fatal("initial generation missing", kind, err)
		}
		meta := deploymentplan.Map(created["metadata"])
		meta["labels"] = deploymentplan.Object{"isolated": "true"}
		metadataRaw, _ := json.Marshal(created)
		updatedRaw, err := invoke(metadataRaw, "replace", "-f", "-", "-o", "json")
		var updated deploymentplan.Object
		if err != nil || json.Unmarshal(updatedRaw, &updated) != nil || deploymentplan.Map(updated["metadata"])["generation"] != float64(1) {
			t.Fatal("metadata-only update changed generation", kind, err)
		}
		deploymentplan.Map(updated["spec"])["replicas"] = float64(2)
		replaceRaw, _ := json.Marshal(updated)
		changedRaw, err := invoke(replaceRaw, "replace", "-f", "-", "-o", "json")
		var changed deploymentplan.Object
		if err != nil || json.Unmarshal(changedRaw, &changed) != nil || deploymentplan.Map(changed["metadata"])["generation"] != float64(2) {
			t.Fatal("spec update did not advance generation", kind, err)
		}
		deploymentplan.Map(changed["spec"])["replicas"] = float64(3)
		dryRaw, _ := json.Marshal(changed)
		if _, err := invoke(dryRaw, "replace", "-f", "-", "-o", "json", "--dry-run=server"); err != nil {
			t.Fatal("dry-run replace failed", kind, err)
		}
		readback, err := invoke(nil, "get", kind, "generation-test", "--namespace", "example", "--ignore-not-found=true", "-o", "json")
		var retained deploymentplan.Object
		if err != nil || json.Unmarshal(readback, &retained) != nil || deploymentplan.Map(retained["metadata"])["generation"] != float64(2) || deploymentplan.Map(retained["spec"])["replicas"] != float64(2) {
			t.Fatal("dry-run replacement changed stored resource", kind, err)
		}
		deploymentplan.Map(retained["metadata"])["uid"] = "foreign"
		foreign, _ := json.Marshal(retained)
		if _, err := invoke(foreign, "replace", "-f", "-", "-o", "json"); err == nil {
			t.Fatal("foreign UID replacement accepted", kind)
		}
	}
	for _, kind := range []string{"secrets", "deployments,statefulsets,daemonsets,pods", "ingresses"} {
		got, err := invoke(nil, "get", kind, "--all-namespaces", "-o", "json")
		var inventory struct {
			Items []deploymentplan.Object `json:"items"`
		}
		if err != nil || json.Unmarshal(got, &inventory) != nil || inventory.Items == nil {
			t.Fatal("health inventory unavailable", kind, string(got), err)
		}
	}
	got, err = invoke(nil, "get", "nodes", "-o", "json")
	var nodes struct {
		Items []deploymentplan.Object `json:"items"`
	}
	if err != nil || json.Unmarshal(got, &nodes) != nil || nodes.Items == nil || len(nodes.Items) != 0 {
		t.Fatal("unallocated synthetic node inventory must be empty", string(got), err)
	}
	if raw, err := invoke([]byte(`{"apiVersion":"v1","kind":"Node","metadata":{"name":"synthetic-node"},"spec":{"providerID":"linode://123"}}`), "create", "-f", "-", "-o", "json"); err != nil {
		t.Fatal("cannot create synthetic transport Node", string(raw), err)
	}
	for _, kind := range []string{"Node", "node", "nodes"} {
		got, err := invoke(nil, "get", kind, "synthetic-node", "-o", "json")
		var node deploymentplan.Object
		if err != nil || json.Unmarshal(got, &node) != nil || node["kind"] != "Node" || deploymentplan.Map(node["spec"])["providerID"] != "linode://123" {
			t.Fatal("original Node read unavailable", kind, string(got), err)
		}
	}
	if _, err := invoke(nil, "get", "Node", "absent-node", "-o", "json"); err == nil {
		t.Fatal("missing Node read was accepted")
	}
	// Actual health helpers place namespace flags before get and use lowercase
	// named resources without --ignore-not-found. Preserve the exact owner.
	for _, args := range [][]string{
		{"-n", "example", "get", "configmap", "in-ns", "-o", "json"},
		{"--namespace", "example", "get", "configmaps", "in-ns", "-o", "json"},
		{"--namespace=example", "get", "ConfigMap", "in-ns", "-o", "json"},
		{"get", "configmap", "in-ns", "-n", "example", "-o", "json"},
	} {
		got, err := invoke(nil, args...)
		var current deploymentplan.Object
		if err != nil || json.Unmarshal(got, &current) != nil || current["kind"] != "ConfigMap" || deploymentplan.Map(current["metadata"])["namespace"] != "example" || deploymentplan.Map(current["metadata"])["name"] != "in-ns" {
			t.Fatal("health named read lost exact namespace/owner", string(got), err)
		}
	}
	got, err = invoke(nil, "-n", "example", "get", "configmaps", "-o", "json")
	if err != nil || json.Unmarshal(got, &namespaceList) != nil || len(namespaceList.Items) != 1 || deploymentplan.Map(namespaceList.Items[0]["metadata"])["namespace"] != "example" {
		t.Fatal("namespace-first health inventory lost scope", string(got), err)
	}
	for _, args := range [][]string{
		{"-n", "foreign", "get", "configmap", "in-ns", "-o", "json"},
		{"-n", "example", "get", "unknownkind", "in-ns", "-o", "json"},
		{"-n", "example", "get", "configmaps", "--namespace", "foreign", "-o", "json"},
		{"-n", "example", "get", "configmaps", "--all-namespaces", "-o", "json"},
	} {
		if _, err := invoke(nil, args...); err == nil {
			t.Fatal("unknown or ambiguous health read accepted")
		}
	}
	got, err = invoke(nil, "-n", "foreign", "get", "configmap", "in-ns", "--ignore-not-found=true", "-o", "json")
	if err != nil || len(got) != 0 {
		t.Fatal("missing foreign-namespace owner fell back to another namespace", string(got), err)
	}
	if _, err = invoke(nil, "get", "unknownkind", "--namespace", "example", "-o", "json"); err == nil {
		t.Fatal("unknown inventory kind was accepted")
	}
	if _, err = invoke(nil, "--namespace", "example", "rollout", "status", "deployment/example", "--timeout=1s"); err == nil {
		t.Fatal("unimplemented rollout was accepted")
	}
	if _, err = invoke(nil, "--namespace", "example", "wait", "--for=condition=complete", "Job/example", "--timeout=1s"); err == nil {
		t.Fatal("unimplemented Job was accepted")
	}
	if err := os.WriteFile(path, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = invoke(nil, "get", "Namespace", "example", "--ignore-not-found=true", "-o", "json"); err == nil {
		t.Fatal("foreign Kubernetes identity accepted")
	}
	calls, err := os.ReadFile(vars["RTK_FRESH_SAFE_CALLS"])
	if err != nil || !bytes.Contains(calls, []byte("get Namespace 0")) || bytes.Contains(calls, []byte("example")) || bytes.Contains(calls, []byte("foreign")) {
		t.Fatal("isolated call summary includes unexpected raw arguments", err)
	}
}

// The production retirement adapter must delete only its exact original
// OpenBao Pod. This API boundary never stops a process or generates a receipt.
func TestIsolatedFreshStatefulKubeRawPodDeleteKeepsConditionalOwner(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	bin := t.TempDir()
	ca := base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))
	kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
	vars, objects := installIsolatedFreshStatefulKube(t, store, kube, bin)
	for key, value := range vars {
		t.Setenv(key, value)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", filepath.Join(bin, "kubectl"))
	b, err := newEnvironmentKubernetesBackend(string(kube), store.Environment)
	if err != nil {
		t.Fatal(err)
	}
	const namespace = "video-cloud-dev-secrets"
	controller, err := b.command(t.Context(), []byte(`{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"openbao","namespace":"video-cloud-dev-secrets","labels":{"rtk.realtek.com/stack":"video-cloud-dev"}},"spec":{}}`), "create", "-f", "-", "-o", "json")
	var set deploymentplan.Object
	if err != nil || json.Unmarshal(controller, &set) != nil {
		t.Fatal("original conditional-delete controller unavailable", err)
	}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "openbao-0", "namespace": namespace, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "openbao", "uid": deploymentplan.Map(set["metadata"])["uid"], "controller": true}}}}
	created, err := b.command(t.Context(), mustProviderRecoveryJSON(pod), "create", "-f", "-", "-o", "json")
	if err != nil || json.Unmarshal(created, &pod) != nil {
		t.Fatal("original conditional-delete Pod unavailable", err)
	}
	file := filepath.Join(objects, "Pod_"+namespace+"_openbao-0.json")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := func() {
		t.Helper()
		after, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("dry-run or rejected conditional delete changed original Pod", err)
		}
	}
	// This sends the maintained adapter's real URL and DeleteOptions body.
	if _, err := b.retire(context.Background(), pod, true); err != nil {
		t.Fatal("maintained dry-run Pod retirement failed", err)
	}
	unchanged()
	meta := deploymentplan.Map(pod["metadata"])
	options := deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground", "preconditions": deploymentplan.Object{"uid": meta["uid"], "resourceVersion": meta["resourceVersion"]}}
	url := "--raw=/api/v1/namespaces/" + namespace + "/pods/openbao-0"
	for _, mode := range []string{"body-dry-run", "query-dry-run", "wrong-uid", "stale-rv", "missing-preconditions", "unknown-field", "wrong-path", "wrong-query", "foreign-controller"} {
		t.Run(mode, func(t *testing.T) {
			body, target, wantError := deploymentplan.Clone(options), url, true
			switch mode {
			case "body-dry-run":
				body["dryRun"], wantError = []any{"All"}, false
			case "query-dry-run":
				target, wantError = url+"?dryRun=All", false
			case "wrong-uid":
				deploymentplan.Map(body["preconditions"])["uid"] = "replacement"
			case "stale-rv":
				deploymentplan.Map(body["preconditions"])["resourceVersion"] = "stale"
			case "missing-preconditions":
				delete(body, "preconditions")
			case "unknown-field":
				body["force"] = true
			case "wrong-path":
				target = "--raw=/api/v1/namespaces/foreign-dev-secrets/pods/openbao-0"
			case "wrong-query":
				target = url + "?dryRun=unknown"
			case "foreign-controller":
				foreign := deploymentplan.Clone(set)
				deploymentplan.Map(foreign["metadata"])["uid"] = "replacement"
				if err := os.WriteFile(filepath.Join(objects, "StatefulSet_"+namespace+"_openbao.json"), mustProviderRecoveryJSON(foreign), 0600); err != nil {
					t.Fatal(err)
				}
				defer os.WriteFile(filepath.Join(objects, "StatefulSet_"+namespace+"_openbao.json"), controller, 0600)
			}
			_, err := b.command(t.Context(), mustProviderRecoveryJSON(body), "delete", target, "-f", "-")
			if (err != nil) != wantError {
				t.Fatal("conditional Pod delete outcome differs", err)
			}
			unchanged()
		})
	}
	if _, err := b.retire(t.Context(), pod, false); err != nil {
		t.Fatal("maintained conditional Pod retirement failed", err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("conditional DELETE did not remove original Pod", err)
	}
	if _, err := b.retire(t.Context(), pod, false); err == nil {
		t.Fatal("missing original Pod deletion was accepted")
	}
}

func TestIsolatedFreshStatefulKubeRawDeploymentDeleteKeepsConditionalOwner(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	bin := t.TempDir()
	ca := base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))
	kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
	vars, objects := installIsolatedFreshStatefulKube(t, store, kube, bin)
	for key, value := range vars {
		t.Setenv(key, value)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", filepath.Join(bin, "kubectl"))
	b, err := newEnvironmentKubernetesBackend(string(kube), store.Environment)
	if err != nil {
		t.Fatal(err)
	}
	b.RolloutTimeout = 30 * time.Second
	const namespace, name = "video-cloud-dev-video-cloud", "pki-bootstrap-custody-0123456789ab"
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}
	bootstrap := environmentCreateBootstrapPlan{Environment: "dev", Stack: "video-cloud-dev", Image: "example.test/isolated/api@sha256:" + strings.Repeat("a", 64)}
	service := environmentCreateServiceCeremony{CustodyReader: name, BootstrapCredentialNamespace: namespace, BootstrapClaim: "original-bootstrap-claim", BootstrapSessionID: "11111111-1111-4111-8111-111111111111"}
	definition := renderEnvironmentCreateCustodyReader(cfg, bootstrap, service)
	if deploymentplan.Map(deploymentplan.Map(definition.Object["metadata"])["labels"])["rtk.realtek.com/stack"] != nil {
		t.Fatal("test must exercise the actual unlabeled custody renderer")
	}
	plan, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: "dev", Stack: bootstrap.Stack, Operation: "create", ConfigurationSHA256: deploymentplan.Digest("isolated-config"), ReleaseSHA256: deploymentplan.Digest("isolated-release"), BindingsSHA256: deploymentplan.Digest(definition)}, []deploymentplan.Definition{definition}, nil)
	if err != nil || len(plan.Resources) != 1 {
		t.Fatal("maintained custody reader failed formal compilation", err)
	}
	object, err := plan.Resources[0].Body(nil)
	if err != nil || deploymentplan.Map(deploymentplan.Map(object["metadata"])["labels"])["rtk.realtek.com/stack"] != bootstrap.Stack {
		t.Fatal("formal compiled custody reader lacks its selected stack ownership", err)
	}
	created, err := b.command(t.Context(), mustProviderRecoveryJSON(object), "create", "-f", "-", "-o", "json")
	if err != nil || json.Unmarshal(created, &object) != nil {
		t.Fatal("original temporary Deployment unavailable", err)
	}
	file := filepath.Join(objects, "Deployment_"+namespace+"_"+name+".json")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	meta := deploymentplan.Map(object["metadata"])
	child := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": name + "-original", "namespace": namespace, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "name": name, "uid": meta["uid"], "controller": true}}}}
	childRaw, err := b.command(t.Context(), mustProviderRecoveryJSON(child), "create", "-f", "-", "-o", "json")
	if err != nil {
		t.Fatal("original native-controller child unavailable", err)
	}
	childFile := filepath.Join(objects, "ReplicaSet_"+namespace+"_"+name+"-original.json")
	options := deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground", "preconditions": deploymentplan.Object{"uid": meta["uid"], "resourceVersion": meta["resourceVersion"]}}
	url := "--raw=/apis/apps/v1/namespaces/" + namespace + "/deployments/" + name
	if _, err := b.retire(t.Context(), object, true); err != nil {
		t.Fatal("maintained Deployment retirement dry-run failed", err)
	}
	for _, mode := range []string{"body-dry-run", "query-dry-run", "wrong-uid", "stale-rv", "missing-preconditions", "unknown-field", "wrong-query", "foreign-stack", "wrong-kind"} {
		t.Run(mode, func(t *testing.T) {
			body, target, wantError := deploymentplan.Clone(options), url, true
			switch mode {
			case "body-dry-run":
				body["dryRun"], wantError = []any{"All"}, false
			case "query-dry-run":
				target, wantError = url+"?dryRun=All", false
			case "wrong-uid":
				deploymentplan.Map(body["preconditions"])["uid"] = "replacement"
			case "stale-rv":
				deploymentplan.Map(body["preconditions"])["resourceVersion"] = "stale"
			case "missing-preconditions":
				delete(body, "preconditions")
			case "unknown-field":
				body["force"] = true
			case "wrong-query":
				target += "?dryRun=unknown"
			case "foreign-stack", "wrong-kind":
				foreign := deploymentplan.Clone(object)
				if mode == "foreign-stack" {
					deploymentplan.Map(deploymentplan.Map(foreign["metadata"])["labels"])["rtk.realtek.com/stack"] = "foreign"
				} else {
					foreign["kind"] = "StatefulSet"
				}
				if err := os.WriteFile(file, mustProviderRecoveryJSON(foreign), 0600); err != nil {
					t.Fatal(err)
				}
				defer os.WriteFile(file, before, 0600)
			}
			current, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			_, err = b.command(t.Context(), mustProviderRecoveryJSON(body), "delete", target, "-f", "-")
			if (err != nil) != wantError {
				t.Fatal("conditional Deployment delete outcome differs", err)
			}
			after, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(current, after) {
				t.Fatal("dry-run or rejected conditional delete changed Deployment", err)
			}
		})
	}
	retained, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, retained) {
		t.Fatal("retirement dry-run lost the original Deployment", err)
	}
	if _, err := b.command(t.Context(), nil, "--namespace", namespace, "wait", "--for=delete", "Deployment/"+name, "--timeout=30s"); err == nil {
		t.Fatal("Deployment deletion wait accepted a live original parent")
	}
	if _, err := b.retire(t.Context(), object, false); err != nil {
		t.Fatal("maintained conditional Deployment retirement failed", err)
	}
	if _, err := b.command(t.Context(), nil, "--namespace", namespace, "wait", "--for=delete", "Deployment/"+name, "--timeout=30s"); err != nil {
		t.Fatal("Deployment deletion wait rejected actual parent absence", err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("actual original Deployment deletion not observed", err)
	}
	retainedChild, err := os.ReadFile(childFile)
	var beforeChild, afterChild deploymentplan.Object
	if err != nil || json.Unmarshal(childRaw, &beforeChild) != nil || json.Unmarshal(retainedChild, &afterChild) != nil || deploymentplan.Digest(beforeChild) != deploymentplan.Digest(afterChild) {
		t.Fatal("API delete bypassed original native process/child GC authority", err)
	}
	if _, err := b.retire(t.Context(), object, false); err == nil {
		t.Fatal("missing original Deployment deletion was accepted")
	}
}

func TestIsolatedFreshStatefulKubeRawCustodyJobDeleteKeepsOriginalUID(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	bin := t.TempDir()
	ca := base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))
	kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
	vars, objects := installIsolatedFreshStatefulKube(t, store, kube, bin)
	for key, value := range vars {
		t.Setenv(key, value)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", filepath.Join(bin, "kubectl"))
	b, err := newEnvironmentKubernetesBackend(string(kube), store.Environment)
	if err != nil {
		t.Fatal(err)
	}
	b.RolloutTimeout = 30 * time.Second
	const namespace, name = "video-cloud-dev-video-cloud", "pki-custody-inspect-0123456789abcdef0123456789abcdef"
	job := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"name": name, "namespace": namespace, "labels": deploymentplan.Object{"rtk.realtek.com/stack": "video-cloud-dev"}}}
	created, err := b.command(t.Context(), mustProviderRecoveryJSON(job), "create", "-f", "-", "-o", "json")
	if err != nil || json.Unmarshal(created, &job) != nil {
		t.Fatal("original dynamic custody Job unavailable", err)
	}
	file := filepath.Join(objects, "Job_"+namespace+"_"+name+".json")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	meta := deploymentplan.Map(job["metadata"])
	options := deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": deploymentplan.Object{"uid": meta["uid"]}, "gracePeriodSeconds": float64(0), "propagationPolicy": "Foreground"}
	endpoint := "/apis/batch/v1/namespaces/" + namespace + "/jobs/" + name
	wait := []string{"--namespace", namespace, "wait", "--for=delete", "Job/" + name, "--timeout=30s"}
	if _, err := b.command(t.Context(), nil, wait...); err == nil {
		t.Fatal("custody Job deletion wait accepted a live original owner")
	}
	for _, mode := range []string{"wrong-uid", "extra-rv", "grace", "propagation", "query", "unknown-job"} {
		t.Run(mode, func(t *testing.T) {
			body, target := deploymentplan.Clone(options), endpoint
			switch mode {
			case "wrong-uid":
				deploymentplan.Map(body["preconditions"])["uid"] = "replacement"
			case "extra-rv":
				deploymentplan.Map(body["preconditions"])["resourceVersion"] = meta["resourceVersion"]
			case "grace":
				body["gracePeriodSeconds"] = float64(1)
			case "propagation":
				body["propagationPolicy"] = "Background"
			case "query":
				target += "?propagationPolicy=Background"
			case "unknown-job":
				target = "/apis/batch/v1/namespaces/" + namespace + "/jobs/arbitrary"
			}
			if _, err := b.command(t.Context(), mustProviderRecoveryJSON(body), "delete", "--raw", target, "-f", "-"); err == nil {
				t.Fatal("unsupported or foreign custody Job deletion accepted")
			}
			after, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("rejected dynamic Job deletion changed its original owner", err)
			}
		})
	}
	if _, err := b.command(t.Context(), mustProviderRecoveryJSON(options), "delete", "--raw", endpoint, "-f", "-"); err != nil {
		t.Fatal("maintained exact custody Job cleanup failed", err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("actual dynamic Job deletion not observed", err)
	}
	if _, err := b.command(t.Context(), nil, wait...); err != nil {
		t.Fatal("maintained dynamic Job deletion wait rejected actual absence", err)
	}
}

// Bind an explicitly synthetic Node inventory before the provider allocates its
// original cluster. Reads never generate missing Nodes or change their owners.
func bindIsolatedFreshProviderNodes(t *testing.T, provider *isolatedFreshProvider, cfg deploymentConfig, objects string) {
	t.Helper()
	info, err := os.Lstat(objects)
	if provider == nil || cfg.Environment != "dev" || !isolatedScriptTempPath(objects) || err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Mode()&os.ModeSymlink != 0 || cfg.Values["NODE_CLASS_LABEL_KEY"] == "" {
		t.Fatal("original isolated provider and private Node model are required")
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	existing, err := filepath.Glob(filepath.Join(objects, "Node__*.json"))
	if err != nil || len(existing) != 0 || provider.nodeObjects != "" || len(provider.resources["/lke/clusters"]) != 0 {
		t.Fatal("synthetic Node model must bind before the original cluster allocation")
	}
	provider.nodeObjects, provider.nodeClassLabel = objects, cfg.Values["NODE_CLASS_LABEL_KEY"]
}

// Called once under the provider lock by its original successful cluster POST.
// IPs and Nodes describe the external simulator only, never real LKE readiness.
func (f *isolatedFreshProvider) observeIsolatedProviderNodes(cluster map[string]any) error {
	clusterID := fmt.Sprint(cluster["id"])
	if !isolatedScriptTempPath(f.nodeObjects) || f.nodeClassLabel == "" || clusterID == "" {
		return errors.New("isolated Node model is unavailable")
	}
	for _, pool := range f.resources["/lke/pools/"+clusterID] {
		labels, ok := pool["labels"].(map[string]any)
		if !ok || labels[f.nodeClassLabel] == nil {
			return errors.New("isolated Node class is unavailable")
		}
		for _, raw := range pool["nodes"].([]any) {
			id := fmt.Sprint(raw.(map[string]any)["instance_id"])
			instance := f.find("/linode/instances", id)
			if instance == nil || instance["isolated_worker"] != true {
				return errors.New("original isolated worker is unavailable")
			}
			privateIP := ""
			for _, address := range instance["ipv4"].([]string) {
				if ip := net.ParseIP(address); ip != nil && isPrivateNetIP(ip) {
					privateIP = address
					break
				}
			}
			if privateIP == "" {
				return errors.New("original isolated worker private address is unavailable")
			}
			uid, err := isolatedOpenBaoMockUUID()
			if err != nil {
				return err
			}
			name := "isolated-worker-" + id
			node := deploymentplan.Object{
				"apiVersion": "v1", "kind": "Node",
				"metadata": deploymentplan.Object{"name": name, "uid": uid, "labels": deploymentplan.Object{f.nodeClassLabel: labels[f.nodeClassLabel], "rtk.test/synthetic-node": "true"}, "annotations": deploymentplan.Object{"rtk.test/provider-cluster-id": clusterID, "rtk.test/provider-pool-id": fmt.Sprint(pool["id"])}},
				"spec":     deploymentplan.Object{"providerID": "linode://" + id},
				"status":   deploymentplan.Object{"addresses": []any{deploymentplan.Object{"type": "InternalIP", "address": privateIP}}},
			}
			body, err := json.Marshal(node)
			if err != nil {
				return err
			}
			path := filepath.Join(f.nodeObjects, "Node__"+name+".json")
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, writeErr := file.Write(body)
			closeErr := file.Close()
			if writeErr != nil {
				return writeErr
			}
			if closeErr != nil {
				return closeErr
			}
		}
	}
	return nil
}

func TestIsolatedFreshStatefulKubeBootstrapSecretDeleteKeepsConditionalOwner(t *testing.T) {
	store, execution, _, _ := freshStageFixture(t)
	bin := t.TempDir()
	ca := base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))
	kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
	vars, objects := installIsolatedFreshStatefulKube(t, store, kube, bin)
	for key, value := range vars {
		t.Setenv(key, value)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", filepath.Join(bin, "kubectl"))
	backend, err := newEnvironmentKubernetesBackend(string(kube), store.Environment)
	if err != nil {
		t.Fatal(err)
	}
	const session = "11111111-1111-4111-8111-111111111111"
	stack := execution.Journal.Stack
	namespace, name := stack+"-account-manager", "service-bootstrap-"+session
	definition := environmentCreateSecret(namespace, name, map[string]string{"tls.key": "synthetic-original-bootstrap-key", "tls.crt": "synthetic-original-bootstrap-cert", "ca.crt": "synthetic-original-root"})
	definition.Object["immutable"] = true
	deploymentplan.Map(definition.Object["metadata"])["labels"] = deploymentplan.Object{"rtk.realtek.com/stack": stack, "rtk.cloud/bootstrap-session": session}
	created, err := backend.command(t.Context(), mustProviderRecoveryJSON(definition.Object), "create", "-f", "-", "-o", "json")
	var original deploymentplan.Object
	if err != nil || json.Unmarshal(created, &original) != nil {
		t.Fatal("original bootstrap credential unavailable", err)
	}
	file := filepath.Join(objects, "Secret_"+namespace+"_"+name+".json")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	meta := deploymentplan.Map(original["metadata"])
	options := deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": deploymentplan.Object{"uid": meta["uid"], "resourceVersion": meta["resourceVersion"]}}
	url := "--raw=/api/v1/namespaces/" + namespace + "/secrets/" + name
	protected := map[string][]byte{}
	otherOptions := map[string]deploymentplan.Object{}
	for _, other := range []struct{ namespace, name string }{{namespace, "pki-verifier-database"}, {"video-cloud-staging-account-manager", name}} {
		object := deploymentplan.Clone(definition.Object)
		otherMeta := deploymentplan.Map(object["metadata"])
		otherMeta["namespace"], otherMeta["name"] = other.namespace, other.name
		raw, err := backend.command(t.Context(), mustProviderRecoveryJSON(object), "create", "-f", "-", "-o", "json")
		var actual deploymentplan.Object
		if err != nil || json.Unmarshal(raw, &actual) != nil {
			t.Fatal("protected foreign target unavailable", err)
		}
		actualMeta := deploymentplan.Map(actual["metadata"])
		otherOptions[other.namespace+"/"+other.name] = deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": deploymentplan.Object{"uid": actualMeta["uid"], "resourceVersion": actualMeta["resourceVersion"]}}
		otherFile := filepath.Join(objects, "Secret_"+other.namespace+"_"+other.name+".json")
		protected[otherFile], err = os.ReadFile(otherFile)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"body-dry-run", "wrong-uid", "stale-rv", "missing-preconditions", "unknown-field", "query", "foreign-stack", "wrong-session", "wrong-kind", "unrelated-secret", "foreign-namespace"} {
		t.Run(mode, func(t *testing.T) {
			body, target, wantError := deploymentplan.Clone(options), url, true
			current := deploymentplan.Clone(original)
			switch mode {
			case "body-dry-run":
				body["dryRun"], wantError = []any{"All"}, false
			case "wrong-uid":
				deploymentplan.Map(body["preconditions"])["uid"] = "replacement"
			case "stale-rv":
				deploymentplan.Map(body["preconditions"])["resourceVersion"] = "stale"
			case "missing-preconditions":
				delete(body, "preconditions")
			case "unknown-field":
				body["force"] = true
			case "query":
				target += "?dryRun=All"
			case "foreign-stack":
				deploymentplan.Map(deploymentplan.Map(current["metadata"])["labels"])["rtk.realtek.com/stack"] = "foreign"
			case "wrong-session":
				deploymentplan.Map(deploymentplan.Map(current["metadata"])["labels"])["rtk.cloud/bootstrap-session"] = "22222222-2222-4222-8222-222222222222"
			case "wrong-kind":
				current["kind"] = "ConfigMap"
			case "unrelated-secret":
				target = "--raw=/api/v1/namespaces/" + namespace + "/secrets/pki-verifier-database"
				body = deploymentplan.Clone(otherOptions[namespace+"/pki-verifier-database"])
			case "foreign-namespace":
				target = "--raw=/api/v1/namespaces/video-cloud-staging-account-manager/secrets/" + name
				body = deploymentplan.Clone(otherOptions["video-cloud-staging-account-manager/"+name])
			}
			currentBytes := mustProviderRecoveryJSON(current)
			if err := os.WriteFile(file, currentBytes, 0600); err != nil {
				t.Fatal(err)
			}
			defer os.WriteFile(file, before, 0600)
			_, err := backend.command(t.Context(), mustProviderRecoveryJSON(body), "delete", target, "-f", "-")
			if (err != nil) != wantError {
				t.Fatal("scoped bootstrap Secret DELETE outcome differs", mode, err)
			}
			after, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(currentBytes, after) {
				t.Fatal("dry-run or rejected bootstrap delete changed original bytes", err)
			}
			for path, bytesBefore := range protected {
				bytesAfter, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(bytesBefore, bytesAfter) {
					t.Fatal("scoped deletion changed an unrelated or foreign Secret", err)
				}
			}
		})
	}
	cfg := deploymentConfig{Environment: store.Environment, Values: map[string]string{"CLOUD_STACK_NAME": stack}}
	runtime := environmentCreateBootstrapRuntime{Backend: backend, Execution: execution, ExecutionSHA256: execution.Journal.PlanSHA256}
	ceremony := environmentCreateServiceCeremony{BootstrapSessionID: session, BootstrapCredentialSecret: name, BootstrapCredentialNamespace: stack + "-video-cloud", BootstrapCredentialNamespaces: []string{stack + "-video-cloud", namespace}, CredentialUIDs: map[string]string{namespace: deploymentplan.String(meta["uid"])}}
	if err := removeEnvironmentCreateCredentialCopy(t.Context(), cfg, runtime, ceremony, namespace); err != nil {
		t.Fatal("official original credential-copy retirement failed", err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("original credential not actually removed", err)
	}
	entry := createOpenBaoACKCompletionEntry(execution.Journal, "bootstrap-copy-retire-"+namespace+"-"+session)
	if entry == nil || entry.State != "completed" {
		t.Fatal("official deletion did not record its original absence proof")
	}
	if _, err := backend.command(t.Context(), mustProviderRecoveryJSON(options), "delete", url, "-f", "-"); err == nil {
		t.Fatal("missing original credential deletion was accepted")
	}
	if actual, err := backend.Read(t.Context(), deploymentplan.ID(original)); err != nil || actual != nil {
		t.Fatal("official readback did not observe actual absence", err)
	}
}

func TestIsolatedFreshStatefulKubeSelectorAliasesSelectOriginalExportPod(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	bin := t.TempDir()
	ca := base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))
	kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
	vars, _ := installIsolatedFreshStatefulKube(t, store, kube, bin)
	for key, value := range vars {
		t.Setenv(key, value)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", filepath.Join(bin, "kubectl"))
	backend, err := newEnvironmentKubernetesBackend(string(kube), store.Environment)
	if err != nil {
		t.Fatal(err)
	}
	_, plan, _, service := createServiceRecipeFixture(t, "dev")
	namespace, name := plan.Stack+"-account-manager", "pki-export-account-manager-0123456789ab"
	definition := environmentCreateOwnedServerReader(plan, service, namespace, name, "account-manager", environmentCreateServiceOwnerClaim("account-manager"), environmentCreateServiceState, environmentCreateServiceState+"/private/client.json", environmentCreateServiceState+"/private/server.json", "account-manager."+namespace+".svc.cluster.local", true)
	create := func(object deploymentplan.Object) deploymentplan.Object {
		t.Helper()
		raw, err := backend.command(t.Context(), mustProviderRecoveryJSON(object), "create", "-f", "-", "-o", "json")
		var actual deploymentplan.Object
		if err != nil || json.Unmarshal(raw, &actual) != nil {
			t.Fatal("original selector inventory unavailable", err)
		}
		return actual
	}
	reader := create(definition.Object)
	readerMeta := deploymentplan.Map(reader["metadata"])
	template := deploymentplan.Map(deploymentplan.Map(reader["spec"])["template"])
	labels := deploymentplan.Map(deploymentplan.Map(template["metadata"])["labels"])
	replica := create(deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": name + "-replica", "namespace": namespace, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "name": name, "uid": readerMeta["uid"], "controller": true}}}, "spec": deploymentplan.Object{"template": deploymentplan.Clone(template)}})
	replicaMeta := deploymentplan.Map(replica["metadata"])
	podLabels := deploymentplan.Clone(labels)
	podLabels["fixture.empty"] = ""
	pod := create(deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": name + "-pod", "namespace": namespace, "labels": podLabels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": replicaMeta["name"], "uid": replicaMeta["uid"], "controller": true}}}, "spec": deploymentplan.Clone(deploymentplan.Map(template["spec"])), "status": deploymentplan.Object{"phase": "Running"}})
	for _, other := range []struct{ namespace, name, label string }{{namespace, "unrelated-pod", "unrelated"}, {plan.Stack + "-video-cloud", "same-label-other-namespace", name}} {
		create(deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": other.name, "namespace": other.namespace, "labels": deploymentplan.Object{"app.kubernetes.io/name": other.label}}, "spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "unrelated", "image": "synthetic"}}}})
	}
	for _, flags := range [][]string{{"-l", "app.kubernetes.io/name=" + name}, {"--selector", "app.kubernetes.io/name=" + name}, {"--selector=app.kubernetes.io/name=" + name}, {"-l=app.kubernetes.io/name=" + name}, {"--selector", "app.kubernetes.io/name==" + name}, {"--selector", " app.kubernetes.io/name = " + name + " , fixture.empty = "}} {
		args := []string{"get", "pods", "--namespace", namespace}
		args = append(args, flags...)
		args = append(args, "-o", "json")
		raw, err := backend.command(t.Context(), nil, args...)
		var list struct{ Items []deploymentplan.Object }
		if err != nil || json.Unmarshal(raw, &list) != nil || len(list.Items) != 1 || deploymentplan.Map(list.Items[0]["metadata"])["uid"] != deploymentplan.Map(pod["metadata"])["uid"] {
			t.Fatal("selector alias did not select the original namespaced Pod", flags, err)
		}
	}
	selected, err := selectEnvironmentCreateExportPod(t.Context(), backend, reader, deploymentplan.String(readerMeta["uid"]))
	if err != nil || selected.UID != deploymentplan.Map(pod["metadata"])["uid"] {
		t.Fatal("maintained export selector did not retain original ownership", err)
	}
	for _, flags := range [][]string{{"--selector"}, {"--selector="}, {"--selector", ""}, {"--selector", "=unscoped"}, {"--selector", "app.kubernetes.io/name===" + name}, {"--selector", "app.kubernetes.io/name=" + name + ","}, {"-l", "app.kubernetes.io/name=" + name, "--selector=app.kubernetes.io/name=" + name}} {
		args := []string{"get", "pods", "--namespace", namespace}
		args = append(args, flags...)
		args = append(args, "-o", "json")
		if _, err := backend.command(t.Context(), nil, args...); err == nil {
			t.Fatal("ambiguous, empty or malformed selector accepted", flags)
		}
	}
}
