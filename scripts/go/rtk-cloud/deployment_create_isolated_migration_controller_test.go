package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

type isolatedMigrationResult struct {
	Code   int    `json:"code"`
	Error  bool   `json:"error"`
	Output string `json:"output,omitempty"`
}
type isolatedMigrationPending struct {
	done     chan struct{}
	snapshot string
	result   isolatedMigrationResult
}
type isolatedMigrationController struct {
	custodyJobs                                              *isolatedCustodyJobs
	publicTransport                                          *isolatedPublicCertIssuerTransport
	deployments                                              *isolatedDeploymentRuntime
	workloads                                                *isolatedKubernetesWorkloadModel
	account                                                  *isolatedAccountRuntime
	pki                                                      map[string]*isolatedPKIRuntime
	claims                                                   *isolatedClaimController
	foundation                                               *isolatedOpenBaoFirstController
	diagnostic                                               string
	listener                                                 net.Listener
	capability, objects, root, docker, network, owner, stack string
	selected                                                 map[string]string
	mu                                                       sync.Mutex
	runs                                                     map[string]*isolatedMigrationPending
	traceMu                                                  sync.Mutex
	requests, authenticated, eligible, executed, succeeded   int
}

func isolatedMigrationControllerRootValid(root string) bool {
	info, err := os.Lstat(root)
	return err == nil && isolatedScriptTempPath(root) && info.IsDir() && info.Mode().Perm() == 0700 && info.Mode()&os.ModeSymlink == 0
}

// installIsolatedMigrationController overlays only the four early migration
// Job waits on the existing file-backed Kubernetes simulator. A private TCP
// port can be allowlisted in the subprocess sandbox; Docker is invoked only by
// this parent process, never exposed to the sandboxed script.
func installIsolatedMigrationController(t *testing.T, store secretStore, objects, docker, network, owner, stack string, selected map[string]string, roots ...string) (*isolatedMigrationController, int) {
	t.Helper()
	fallback := os.Getenv("RTK_CLOUD_KUBECTL")
	if !filepath.IsAbs(fallback) || !filepath.IsAbs(objects) || stack == "" || len(selected) != 4 {
		t.Fatal("exact isolated migration controller inputs are required")
	}
	for _, name := range []string{"pki-migrate", "pki-grants", "pki-create-database-logins", "account-manager-migrate"} {
		if !immutableEnvironmentImage.MatchString(selected[name]) {
			t.Fatal("selected immutable Job image is unavailable")
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// The same private fake inventory must retain an in-flight intent even if
	// this test controller process is restarted. A new controller may not
	// replay a Job whose outcome is unknown.
	if len(roots) > 1 {
		listener.Close()
		t.Fatal("one isolated controller root is required")
	}
	root := ""
	if len(roots) == 1 {
		root = roots[0]
	} else {
		root = t.TempDir()
		if err := os.Chmod(root, 0700); err != nil {
			listener.Close()
			t.Fatal(err)
		}
	}
	if !isolatedMigrationControllerRootValid(root) {
		listener.Close()
		t.Fatal("private isolated controller state is unavailable")
	}
	var capBytes [32]byte
	if _, err := rand.Read(capBytes[:]); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	c := &isolatedMigrationController{listener: listener, capability: hex.EncodeToString(capBytes[:]), objects: objects, root: root, docker: docker, network: network, owner: owner, stack: stack, selected: selected, runs: map[string]*isolatedMigrationPending{}}
	go c.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		// t.TempDir owns cleanup; re-created controllers reuse this exact root.
	})
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(root, "kubectl")
	program := `#!/usr/bin/env python3
import base64,hmac,json,os,re,socket,subprocess,sys,urllib.parse
args=sys.argv[1:]
if len(args)<4 or args[0]!='--kubeconfig' or not args[2].startswith('--request-timeout='): sys.exit(71)
try:
 with open(args[1],'rb') as a, open(os.environ['RTK_TEST_JOB_KUBECONFIG'],'rb') as b:
  if not hmac.compare_digest(a.read(),b.read()):sys.exit(72)
except OSError:sys.exit(72)
a=args[3:]
if len(a)==5 and a[:2]==['delete','--raw'] and a[3:]==['-f','-']:a=['delete','--raw='+a[2],'-f','-']
# Normalize equivalent kubectl exec namespace orderings before dispatch. Unknown
# or conflicting scopes remain rejected; command bytes after -- stay unchanged.
if a and a[0]=='exec' and '--' in a:
 end=a.index('--');head=a[1:end];scope=[];rest=[];i=0
 while i<len(head):
  if head[i] in ('-n','--namespace'):
   if i+1>=len(head):sys.exit(74)
   scope.append(head[i+1]);i+=2
  elif head[i].startswith('--namespace='):
   scope.append(head[i].split('=',1)[1]);i+=1
  else:rest.append(head[i]);i+=1
 if len(scope)!=1 or not re.fullmatch(r'[a-z0-9][a-z0-9.-]*',scope[0]):sys.exit(74)
 a=['--namespace',scope[0],'exec']+rest+a[end:]
if len(a)>2 and a[0]=='-n':a=['--namespace']+a[1:]
args=args[:3]+a
ns=os.environ['RTK_TEST_JOB_PLATFORM_NAMESPACE']
def bridge(request):
 request['capability']=os.environ['RTK_TEST_JOB_CAPABILITY']
 host,port=os.environ['RTK_TEST_JOB_BRIDGE'].split(':')
 with socket.create_connection((host,int(port)),timeout=10) as sock:
  sock.settimeout(360);sock.sendall((json.dumps(request)+'\n').encode());data=b''
  while b'\n' not in data and len(data)<8388608:
   chunk=sock.recv(65536)
   if not chunk:break
   data+=chunk
 result=json.loads(data)
 if result.get('error'):raise ValueError('native boundary rejected')
 return result
# Validate fresh native processes before returning their stored Kubernetes
# observations. This never starts actors or rewrites an identity/status.
read=a
scope=''
if len(read)>2 and read[0]=='--namespace':scope,read=read[1],read[2:]
if len(read)>1 and read[0]=='get':
 if '--namespace' in read:
  position=read.index('--namespace')
  if position+1>=len(read) or scope and scope!=read[position+1]:sys.exit(74)
  scope=read[position+1]
 kinds={'pod':'Pod','pods':'Pod','deployment':'Deployment','deployments':'Deployment','statefulset':'StatefulSet','statefulsets':'StatefulSet','replicaset':'ReplicaSet','replicasets':'ReplicaSet'}
 selected=[]
 for resource in read[1].split(','):
  parts=resource.split('/',1);kind=kinds.get(parts[0].lower());name=parts[1] if len(parts)==2 else ''
  if len(read)>2 and not name and not read[2].startswith('-'):name=read[2]
  if kind is not None:selected.append((kind,name))
 # A filtered list observes only the actors returned by the original API.
 # Probing every workload in its namespace makes an unrelated rollout block
 # a completed custody Job and can exhaust the caller's short read deadline.
 filtered=any(flag in ('--selector','-l') or flag.startswith(('--selector=','-l=')) for flag in read)
 if selected and filtered and all(not name for _,name in selected):
  try:
   actual=subprocess.run([os.environ['RTK_TEST_JOB_FALLBACK']]+args,stdout=subprocess.PIPE,stderr=subprocess.PIPE,timeout=90)
   if actual.returncode:
    sys.stdout.buffer.write(actual.stdout);sys.stderr.buffer.write(actual.stderr);sys.exit(actual.returncode)
   payload=json.loads(actual.stdout)
   if not isinstance(payload,dict) or not isinstance(payload.get('items'),list):sys.exit(74)
   expected={kind for kind,_ in selected}
   for item in payload['items']:
    if not isinstance(item,dict) or item.get('kind') not in expected or not isinstance(item.get('metadata'),dict):sys.exit(74)
    meta=item['metadata'];namespace=meta.get('namespace','');name=meta.get('name','')
    if not all(isinstance(value,str) and re.fullmatch(r'[a-z0-9][a-z0-9.-]*',value) for value in (namespace,name)) or scope and namespace!=scope:sys.exit(74)
    if bridge({'action':'native-inventory-verify','kind':item['kind'],'namespace':namespace,'name':name}).get('code')!=0:sys.exit(75)
   sys.stdout.buffer.write(actual.stdout);sys.stderr.buffer.write(actual.stderr);sys.exit(0)
  except Exception:sys.exit(76)
 # The maintained complete inventory requests all four kinds together. Verify
 # each actual generation once rather than once per API representation.
 if set(selected)=={('Pod',''),('Deployment',''),('StatefulSet',''),('ReplicaSet','')}:selected=[('','')]
 for kind,name in selected:
  try:
   if bridge({'action':'native-inventory-verify','kind':kind,'namespace':scope,'name':name}).get('code')!=0:sys.exit(75)
  except Exception:sys.exit(76)
# A real original conditional API delete separates the two native generations.
# Read-only dry-runs go through the API without either lifecycle hook.
retirement=None
if len(a)==4 and a[0]=='delete' and a[1].startswith('--raw=') and a[2:]==['-f','-']:
 url=urllib.parse.urlparse(a[1][6:]);parts=url.path.split('/')
 if url.path=='/api/v1/namespaces/'+ns.removesuffix('-platform')+'-secrets/pods/openbao-0':
  retirement=('openbao',ns.removesuffix('-platform')+'-secrets','openbao-0')
 elif len(parts)==8 and parts[1:5]==['apis','apps','v1','namespaces'] and parts[6]=='deployments':
  namespace,name=urllib.parse.unquote(parts[5]),urllib.parse.unquote(parts[7])
  if namespace.startswith(ns.removesuffix('-platform')+'-') and all(re.fullmatch(r'[a-z0-9][a-z0-9.-]*',v) for v in (namespace,name)):
   retirement=('deployment',namespace,name)
 elif len(parts)==8 and parts[1:5]==['apis','batch','v1','namespaces'] and parts[6]=='jobs' and re.fullmatch(r'pki-custody-inspect-[0-9a-f]{32}',parts[7]):
  namespace,name=urllib.parse.unquote(parts[5]),urllib.parse.unquote(parts[7])
  if namespace.startswith(ns.removesuffix('-platform')+'-') and re.fullmatch(r'[a-z0-9][a-z0-9.-]*',namespace):retirement=('custody',namespace,name)
if retirement is not None:
 try:
  body=sys.stdin.buffer.read(4194305)
  if len(body)>4194304:sys.exit(74)
  options=json.loads(body)
  dry=bool(options.get('dryRun')) or bool(urllib.parse.parse_qs(url.query).get('dryRun'))
  prefix,namespace,name=retirement
  request={'action':prefix+'-delete-prepare','namespace':namespace,'name':name,'input':base64.b64encode(body).decode()}
  if not dry and bridge(request).get('code')!=0:sys.exit(75)
  actual=subprocess.run([os.environ['RTK_TEST_JOB_FALLBACK']]+args,input=body,stdout=subprocess.PIPE,stderr=subprocess.PIPE,timeout=90)
  sys.stdout.buffer.write(actual.stdout);sys.stderr.buffer.write(actual.stderr)
  if actual.returncode:sys.exit(actual.returncode)
  request['action']=prefix+'-delete-after'
  if not dry and bridge(request).get('code')!=0:sys.exit(75)
  sys.exit(0)
 except Exception:sys.exit(76)
# Runtime custody Jobs use the actual external API before native launch.
if a==['create','-f','-','-o','json']:
 try:
  body=sys.stdin.buffer.read(4194305)
  if len(body)>4194304:sys.exit(74)
  object=json.loads(body);meta=object.get('metadata',{})
  actual=subprocess.run([os.environ['RTK_TEST_JOB_FALLBACK']]+args,input=body,stdout=subprocess.PIPE,stderr=subprocess.PIPE,timeout=90)
  if actual.returncode:
   sys.stdout.buffer.write(actual.stdout);sys.stderr.buffer.write(actual.stderr);sys.exit(actual.returncode)
  if object.get('kind')=='Job' and re.fullmatch(r'pki-custody-inspect-[0-9a-f]{32}',meta.get('name','')):
   result=bridge({'action':'custody-admit','namespace':meta.get('namespace',''),'name':meta['name']})
   if result.get('code')!=0:sys.exit(75)
  sys.stdout.buffer.write(actual.stdout);sys.stderr.buffer.write(actual.stderr);sys.exit(0)
 except Exception:sys.exit(76)
request=None
if len(a)==6 and a[0]=='--namespace' and a[2:4]==['wait','--for=condition=Ready'] and a[4].startswith('pod/pki-custody-inspect-') and a[5].startswith('--timeout='):
 request={'action':'custody-ready','namespace':a[1],'name':a[4].split('/',1)[1]}
if len(a)==7 and a[0]=='--namespace' and a[2]=='logs' and a[3].startswith('Pod/pki-custody-inspect-') and a[4:]==['--container','inspect','--limit-bytes=65536']:
 request={'action':'custody-logs','namespace':a[1],'name':a[3].split('/',1)[1],'container':'inspect'}
if len(a)==6 and a[0] in ('--namespace','-n') and a[2:4]==['rollout','status'] and '/' in a[4] and a[5].startswith('--timeout='):
 kind,name=a[4].split('/',1)
 if (a[1],kind,name) not in ((ns,'Deployment','redis'),(ns,'StatefulSet','postgresql'),(ns.removesuffix('-platform')+'-secrets','StatefulSet','openbao')):
  request={'action':'workload-rollout','kind':kind,'namespace':a[1],'name':name}
if len(a)==6 and a[0]=='--namespace' and a[2:4]==['wait','--for=jsonpath={.status.phase}=Bound'] and a[4].startswith('PersistentVolumeClaim/') and a[4]!='PersistentVolumeClaim/redis-data':
 request={'action':'pvc-bound','namespace':a[1],'name':a[4].split('/',1)[1]}
if len(a)>=7 and a[0] in ('-n','--namespace') and a[2]=='exec' and '--' in a:
 import base64
 end=a.index('--');head=a[3:end];target=None;cname='';i=0
 while i<len(head):
  item=head[i]
  if item in ('--container','-c'):
   if cname or i+1>=len(head):sys.exit(74)
   cname=head[i+1];i+=2
  elif item in ('-i','--stdin','-t','--tty'):i+=1
  elif item.startswith('-') or target is not None:sys.exit(74)
  else:target=item;i+=1
 if target is not None:
  request={'action':'native-exec','namespace':a[1],'name':target,'container':cname,'args':a[end+1:],'input':base64.b64encode(sys.stdin.buffer.read(4194305)).decode()}
if request is not None:
 try:
  result=bridge(request)
  if result.get('output'):
   import base64
   sys.stdout.buffer.write(base64.b64decode(result['output'],validate=True))
  sys.exit(result['code'])
 except Exception:sys.exit(76)
if len(a)==6 and a[0]=='--namespace' and a[2]=='wait' and a[3]=='--for=condition=complete' and a[4].startswith('Job/') and a[5].startswith('--timeout='):
 try:
  match=re.fullmatch(r'--timeout=([1-9][0-9]*)s',a[5])
  if not match:sys.exit(74)
  timeout=int(match.group(1))
  host,port=os.environ['RTK_TEST_JOB_BRIDGE'].split(':')
  with socket.create_connection((host,int(port)),timeout=min(10,timeout)) as sock:
   sock.settimeout(timeout)
   sock.sendall((json.dumps({'capability':os.environ['RTK_TEST_JOB_CAPABILITY'],'namespace':a[1],'name':a[4][4:]})+'\n').encode())
   data=b''
   while b'\n' not in data and len(data)<4096:
    chunk=sock.recv(4096)
    if not chunk:break
    data+=chunk
  result=json.loads(data)
  if result.get('error') or result.get('code') != 0:sys.exit(1)
  sys.exit(0)
 except Exception:sys.exit(73)
# Only these exact foundation operations may reach the earlier owner-checked
# process controller. Unknown waits and rollouts remain fail-closed.
if 'wait' in a or ('rollout' in a and 'status' in a):
 ns=os.environ['RTK_TEST_JOB_PLATFORM_NAMESPACE']
 pvc=len(a)==6 and a[:5]==['--namespace',ns,'wait','--for=jsonpath={.status.phase}=Bound','PersistentVolumeClaim/redis-data'] and a[5].startswith('--timeout=')
 rollout=len(a)==6 and a[0]=='--namespace' and a[2:4]==['rollout','status'] and ((a[1]==ns and a[4] in ('Deployment/redis','StatefulSet/postgresql')) or (a[1]==ns.removesuffix('-platform')+'-secrets' and a[4]=='StatefulSet/openbao')) and a[5].startswith('--timeout=')
 deleting=len(a)==6 and a[0]=='--namespace' and a[2:4]==['wait','--for=delete'] and a[4].split('/',1)[0] in ('Job','Deployment') and a[5].startswith('--timeout=')
 if not pvc and not rollout and not deleting:sys.exit(75)
os.execv(os.environ['RTK_TEST_JOB_FALLBACK'],[os.environ['RTK_TEST_JOB_FALLBACK']]+args)
`
	if err := os.WriteFile(shim, []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_TEST_JOB_FALLBACK", fallback)
	t.Setenv("RTK_TEST_JOB_KUBECONFIG", store.KubeconfigPath())
	t.Setenv("RTK_TEST_JOB_BRIDGE", listener.Addr().String())
	t.Setenv("RTK_TEST_JOB_CAPABILITY", c.capability)
	t.Setenv("RTK_TEST_JOB_PLATFORM_NAMESPACE", stack+"-platform")
	t.Setenv("RTK_CLOUD_KUBECTL", shim)
	_ = python // shebang selects the same isolated environment python3.
	return c, listener.Addr().(*net.TCPAddr).Port
}

func (c *isolatedMigrationController) serve() {
	for {
		conn, err := c.listener.Accept()
		if err != nil {
			return
		}
		go c.handle(conn)
	}
}
func (c *isolatedMigrationController) handle(conn net.Conn) {
	defer conn.Close()
	started := time.Now()
	c.traceMu.Lock()
	c.requests++
	c.traceMu.Unlock()
	_ = conn.SetDeadline(time.Now().Add(6 * time.Minute))
	var req struct {
		Capability string   `json:"capability"`
		Namespace  string   `json:"namespace"`
		Name       string   `json:"name"`
		Kind       string   `json:"kind"`
		Container  string   `json:"container"`
		Action     string   `json:"action"`
		Args       []string `json:"args"`
		Input      string   `json:"input"`
	}
	dec := json.NewDecoder(io.LimitReader(bufio.NewReader(conn), 8<<20))
	dec.DisallowUnknownFields()
	result := isolatedMigrationResult{Code: -1, Error: true}
	if dec.Decode(&req) == nil && req.Capability == c.capability {
		c.traceMu.Lock()
		c.authenticated++
		c.traceMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if req.Action == "native-inventory-verify" {
			// A timed-out kubectl closes its bridge socket. Stop this read too,
			// so it cannot retain generation waits or probes in later checks.
			// Mutations retain their independent original-owner execution.
			go func() { _, _ = io.Copy(io.Discard, conn); cancel() }()
		}
		switch req.Action {
		case "":
			result = c.wait(req.Namespace, req.Name)
		case "native-inventory-verify":
			var err error
			if c.deployments != nil {
				err = c.deployments.VerifyInventory(ctx, req.Kind, req.Namespace, req.Name)
			}
			if err == nil {
				result = isolatedMigrationResult{Code: 0}
			} else {
				c.traceMu.Lock()
				changed := c.diagnostic != err.Error()
				c.diagnostic = err.Error()
				c.traceMu.Unlock()
				// Emit changes while the test runs; a later successful request
				// must not erase the evidence for the earlier failed read.
				if changed && c.deployments != nil && c.deployments.t != nil {
					c.deployments.t.Logf("isolated native inventory diagnostic: %s", err)
				}
				c.noteNativeBoundaryFailure(req.Action, req.Kind, req.Namespace, req.Name, started, err)
			}
		case "workload-rollout":
			if err := c.observeWorkload(ctx, req.Kind, req.Namespace, req.Name); err == nil {
				result = isolatedMigrationResult{Code: 0}
			} else {
				c.noteNativeBoundaryFailure(req.Action, req.Kind, req.Namespace, req.Name, started, err)
			}
		case "custody-admit", "custody-ready", "custody-logs", "custody-delete-prepare", "custody-delete-after":
			if c.custodyJobs != nil {
				var err error
				var out []byte
				switch req.Action {
				case "custody-admit":
					err = c.custodyJobs.Admit(ctx, req.Namespace, req.Name)
				case "custody-ready":
					err = c.custodyJobs.Ready(ctx, req.Namespace, req.Name)
				case "custody-logs":
					out, err = c.custodyJobs.Logs(ctx, req.Namespace, req.Name, req.Container)
				default:
					var body []byte
					body, err = base64.StdEncoding.DecodeString(req.Input)
					if err == nil && len(body) <= 4<<20 {
						if req.Action == "custody-delete-prepare" {
							err = c.custodyJobs.PrepareDelete(ctx, req.Namespace, req.Name, body)
						} else {
							err = c.custodyJobs.AfterDelete(ctx, req.Namespace, req.Name, body)
						}
					} else if err == nil {
						err = errors.New("custody request exceeds bound")
					}
				}
				if err == nil {
					result = isolatedMigrationResult{Code: 0, Output: base64.StdEncoding.EncodeToString(out)}
				} else {
					c.traceMu.Lock()
					c.diagnostic = err.Error()
					c.traceMu.Unlock()
					if c.deployments != nil && c.deployments.t != nil {
						c.deployments.t.Logf("isolated custody %s rejected: %s", req.Action, err)
					}
				}
			}
		case "deployment-delete-prepare", "deployment-delete-after":
			if c.deployments != nil {
				input, err := base64.StdEncoding.DecodeString(req.Input)
				if err == nil && len(input) <= 4<<20 {
					if req.Action == "deployment-delete-prepare" {
						err = c.deployments.prepareDeploymentRetirement(ctx, req.Namespace, req.Name, input)
					} else {
						err = c.deployments.afterDeploymentRetirement(ctx, req.Namespace, req.Name, input)
					}
					if err == nil {
						result = isolatedMigrationResult{Code: 0}
					} else {
						c.traceMu.Lock()
						c.diagnostic = err.Error()
						c.traceMu.Unlock()
					}
				}
			}
		case "openbao-delete-prepare", "openbao-delete-after":
			if c.foundation != nil && c.foundation.onDelete != nil && req.Namespace == c.foundation.namespace {
				input, err := base64.StdEncoding.DecodeString(req.Input)
				if err == nil && len(input) <= 4<<20 {
					if req.Action == "openbao-delete-prepare" {
						err = c.foundation.onDelete.PrepareDelete(ctx, input)
					} else {
						err = c.foundation.onDelete.AfterDelete(ctx, input)
					}
					if err == nil {
						result = isolatedMigrationResult{Code: 0}
					} else {
						c.traceMu.Lock()
						c.diagnostic = err.Error()
						c.traceMu.Unlock()
					}
				}
			}
		case "native-exec":
			output, code, err := c.nativeExec(ctx, req.Namespace, req.Name, req.Container, req.Args, req.Input)
			if err == nil {
				result = isolatedMigrationResult{Code: code, Output: base64.StdEncoding.EncodeToString(output)}
			} else {
				c.traceMu.Lock()
				c.diagnostic = err.Error()
				c.traceMu.Unlock()
			}
		case "pvc-bound":
			if err := c.waitClaim(ctx, req.Namespace, req.Name); err == nil {
				result = isolatedMigrationResult{Code: 0}
			}

		}
	}
	_ = json.NewEncoder(conn).Encode(result)
}

func (c *isolatedMigrationController) wait(namespace, name string) (result isolatedMigrationResult) {
	boundary := "scope"
	defer func() {
		if result.Error && boundary != "" {
			c.traceMu.Lock()
			c.diagnostic = boundary
			c.traceMu.Unlock()
		}
	}()

	bad := isolatedMigrationResult{Code: -1, Error: true}
	image, allowed := c.selected[name]
	expectedNS := c.stack + "-video-cloud"
	if name == "account-manager-migrate" {
		expectedNS = c.stack + "-account-manager"
	}
	if !allowed {
		// Delegated native waits retain their concrete execution error. The
		// outer foundation scope is not the cause of a native Job failure.
		boundary = ""
		if c.custodyJobs != nil && strings.HasPrefix(name, "pki-custody-inspect-") {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if err := c.custodyJobs.Wait(ctx, namespace, name); err == nil {
				return isolatedMigrationResult{Code: 0}
			} else {
				c.traceMu.Lock()
				c.diagnostic = err.Error()
				c.traceMu.Unlock()
				return bad
			}
		}
		return c.waitNativeJob(namespace, name)
	}
	if namespace != expectedNS {
		return bad
	}
	c.traceMu.Lock()
	c.eligible++
	c.traceMu.Unlock()
	component := regexp.MustCompile(`^[A-Za-z0-9.-]+$`)
	if !component.MatchString(name) || !component.MatchString(namespace) {
		return bad
	}
	boundary = "job-object"
	path := filepath.Join(c.objects, "Job_"+namespace+"_"+name+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return bad
	}
	var job deploymentplan.Object
	if json.Unmarshal(data, &job) != nil {
		return bad
	}
	meta := deploymentplan.Map(job["metadata"])
	uid := deploymentplan.String(meta["uid"])
	if job["kind"] != "Job" || meta["name"] != name || meta["namespace"] != namespace || !component.MatchString(uid) {
		return bad
	}
	boundary = "job-template"
	pod := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(job["spec"])["template"])["spec"])
	cs := certIssuerObjectList(pod["containers"])
	if len(cs) != 1 || deploymentplan.Map(cs[0])["image"] != image {
		return bad
	}
	boundary = "original-intent"
	key := namespace + "/" + name + "/" + uid
	body := deploymentplan.Clone(job)
	delete(body, "status")
	snapshot := deploymentplan.Digest(body)
	c.mu.Lock()
	if prior := c.runs[key]; prior != nil {
		c.mu.Unlock()
		if prior.snapshot != snapshot {
			return bad
		}
		<-prior.done
		return prior.result
	}
	intent := filepath.Join(c.root, "intent-"+uid)
	f, err := os.OpenFile(intent, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		c.mu.Unlock()
		return bad
	}
	_ = f.Close()
	pending := &isolatedMigrationPending{done: make(chan struct{}), snapshot: snapshot, result: bad}
	c.runs[key] = pending
	c.mu.Unlock()
	defer close(pending.done)
	boundary = "referenced-secret"
	secrets := map[string]map[string]string{}
	for _, x := range certIssuerObjectList(deploymentplan.Map(cs[0])["envFrom"]) {
		name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(x)["secretRef"])["name"])
		if name == "" {
			return bad
		}
		if err := c.loadSecret(namespace, name, secrets); err != nil {
			return bad
		}
	}
	for _, x := range certIssuerObjectList(deploymentplan.Map(cs[0])["env"]) {
		item := deploymentplan.Map(x)
		ref := deploymentplan.Map(deploymentplan.Map(item["valueFrom"])["secretKeyRef"])
		if len(ref) > 0 {
			if err := c.loadSecret(namespace, deploymentplan.String(ref["name"]), secrets); err != nil {
				return bad
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	c.traceMu.Lock()
	c.executed++
	c.traceMu.Unlock()
	boundary = "native-execution"
	var observed isolatedMigrationRuntime
	code, err := runIsolatedMigrationJob(ctx, c.docker, c.root, c.network, c.owner, job, map[string]bool{image: true}, secrets, filepath.Join(c.root, "job-"+uid+".log"), func(runtime isolatedMigrationRuntime) error {
		observed = runtime
		return nil
	})
	if err != nil {
		c.traceMu.Lock()
		c.diagnostic = err.Error()
		boundary = err.Error()
		c.traceMu.Unlock()
		return bad
	}
	boundary = "native-observation"
	if observed.ExitCode != code {
		return bad
	}
	if err = c.recordActualJobStatus(path, job, observed); err != nil {
		return bad
	}
	if code == 0 {
		c.traceMu.Lock()
		c.succeeded++
		c.traceMu.Unlock()
	}
	pending.result = isolatedMigrationResult{Code: code}
	return pending.result
}

// Only aggregate fixed counters; never expose requests, command output or secrets.
func (c *isolatedMigrationController) safeProgress() (int, int, int, int, int) {
	c.traceMu.Lock()
	defer c.traceMu.Unlock()
	return c.requests, c.authenticated, c.eligible, c.executed, c.succeeded
}

func (c *isolatedMigrationController) loadSecret(namespace, name string, dest map[string]map[string]string) error {
	if _, ok := dest[name]; ok {
		return nil
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`).MatchString(name) {
		return errors.New("invalid synthetic secret")
	}
	data, err := os.ReadFile(filepath.Join(c.objects, "Secret_"+namespace+"_"+name+".json"))
	if err != nil {
		return err
	}
	var object deploymentplan.Object
	if json.Unmarshal(data, &object) != nil || object["kind"] != "Secret" {
		return errors.New("invalid synthetic secret")
	}
	meta := deploymentplan.Map(object["metadata"])
	if meta["namespace"] != namespace || meta["name"] != name {
		return errors.New("foreign synthetic secret")
	}
	values := map[string]string{}
	for key, value := range deploymentplan.Map(object["data"]) {
		raw, err := base64.StdEncoding.DecodeString(deploymentplan.String(value))
		if err != nil {
			return err
		}
		values[key] = string(raw)
	}
	for key, value := range deploymentplan.Map(object["stringData"]) {
		if _, duplicate := values[key]; duplicate {
			return errors.New("ambiguous synthetic Secret")
		}
		text, ok := value.(string)
		if !ok {
			return errors.New("invalid synthetic Secret")
		}
		values[key] = text
	}
	dest[name] = values
	return nil
}

func (c *isolatedMigrationController) recordActualJobStatus(path string, original deploymentplan.Object, runtime isolatedMigrationRuntime) error {
	id := strings.TrimPrefix(runtime.ContainerID, "docker://")
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) || !deploymentImageDigestPattern.MatchString(runtime.ImageID) {
		return errors.New("actual completed migration container evidence unavailable")
	}
	code := runtime.ExitCode
	lock, err := os.OpenFile(filepath.Join(c.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var current deploymentplan.Object
	if json.Unmarshal(raw, &current) != nil || deploymentplan.Digest(current) != deploymentplan.Digest(original) {
		return errors.New("original Job changed during real execution")
	}
	meta := deploymentplan.Map(current["metadata"])
	template := deploymentplan.Map(deploymentplan.Map(current["spec"])["template"])
	spec := deploymentplan.Map(template["spec"])
	containers := certIssuerObjectList(spec["containers"])
	if len(containers) != 1 {
		return errors.New("original migration container inventory changed")
	}
	phase := "Succeeded"
	if code != 0 {
		phase = "Failed"
	}
	// Kubernetes ownership is explicitly synthetic. Runtime IDs, image ID and
	// exit code come only from the inspected, owner-checked real container.
	name := deploymentplan.String(meta["name"]) + "-runtime"
	podUID := "isolated-" + id[:32]
	if runtime.PodUID != "" {
		if !environmentBootstrapOwnerUUID.MatchString(runtime.PodUID) {
			return errors.New("actual native Job Pod UID unavailable")
		}
		podUID = runtime.PodUID
	}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": name, "namespace": meta["namespace"], "uid": podUID, "labels": deploymentplan.Object{"rtk.realtek.com/stack": c.stack}, "ownerReferences": []any{deploymentplan.Object{"apiVersion": current["apiVersion"], "kind": "Job", "name": meta["name"], "uid": meta["uid"], "controller": true}}}, "spec": deploymentplan.Clone(spec), "status": deploymentplan.Object{"phase": phase, "containerStatuses": []any{deploymentplan.Object{"name": deploymentplan.Map(containers[0])["name"], "containerID": runtime.ContainerID, "imageID": runtime.ImageID, "ready": false, "state": deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": code}}}}}}
	if len(runtime.InitContainers) > 0 {
		var statuses []any
		declared := certIssuerObjectList(spec["initContainers"])
		if len(declared) != len(runtime.InitContainers) {
			return errors.New("actual init container inventory differs")
		}
		for _, raw := range declared {
			name := deploymentplan.String(deploymentplan.Map(raw)["name"])
			actual, ok := runtime.InitContainers[name]
			id := strings.TrimPrefix(actual.ContainerID, "docker://")
			if !ok || actual.ExitCode != 0 || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) || !deploymentImageDigestPattern.MatchString(actual.ImageID) {
				return errors.New("actual init container outcome unavailable")
			}
			statuses = append(statuses, deploymentplan.Object{"name": name, "containerID": actual.ContainerID, "imageID": actual.ImageID, "ready": false, "state": deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": 0}}})
		}
		deploymentplan.Map(pod["status"])["initContainerStatuses"] = statuses
	} else if len(certIssuerObjectList(spec["initContainers"])) > 0 {
		return errors.New("native init observation missing")
	}
	podBytes, err := json.Marshal(pod)
	if err != nil {
		return err
	}
	podFile, err := os.OpenFile(filepath.Join(c.objects, "Pod_"+deploymentplan.String(meta["namespace"])+"_"+name+".json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := podFile.Write(podBytes)
	closeErr := podFile.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("actual migration observation could not be retained")
	}
	condition := "Complete"
	if code != 0 {
		condition = "Failed"
	}
	current["status"] = deploymentplan.Object{"conditions": []any{deploymentplan.Object{"type": condition, "status": "True"}}}
	body, err := json.Marshal(current)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(c.objects, ".job-status-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(body)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func TestIsolatedMigrationRuntimeObservationMeetsNativeAcceptance(t *testing.T) {
	for _, code := range []int{0, 17} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			image := "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("a", 64)
			job := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"name": "pki-migrate", "namespace": "video-cloud-dev-video-cloud"}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"restartPolicy": "Never", "containers": []any{deploymentplan.Object{"name": "migrate", "image": image}}}}}}
			plan, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: "dev", Stack: "video-cloud-dev", Operation: "scoped", ConfigurationSHA256: "config", ReleaseSHA256: "release", BindingsSHA256: "bindings"}, []deploymentplan.Definition{{Object: job, Phase: "migration"}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			job = deploymentplan.Clone(plan.Resources[0].Desired)
			deploymentplan.Map(job["metadata"])["uid"] = "original-job-owner"
			root := t.TempDir()
			path := filepath.Join(root, "Job_video-cloud-dev-video-cloud_pki-migrate.json")
			raw, _ := json.Marshal(job)
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			c := isolatedMigrationController{objects: root, stack: "video-cloud-dev"}
			if err := c.recordActualJobStatus(path, job, isolatedMigrationRuntime{ExitCode: code}); err == nil {
				t.Fatal("missing actual runtime evidence accepted")
			}
			runtime := isolatedMigrationRuntime{ContainerID: "docker://" + strings.Repeat("b", 64), ImageID: "sha256:" + strings.Repeat("c", 64), ExitCode: code}
			if err := c.recordActualJobStatus(path, job, runtime); err != nil {
				t.Fatal(err)
			}
			var objects []deploymentplan.Object
			paths, _ := filepath.Glob(filepath.Join(root, "*.json"))
			for _, p := range paths {
				var object deploymentplan.Object
				if err := readExecutionJSON(p, &object); err != nil {
					t.Fatal(err)
				}
				objects = append(objects, object)
			}
			err = verifyEnvironmentTargetWorkloads(t.Context(), plan, objects, func(context.Context, string) (map[string]bool, error) {
				return map[string]bool{runtime.ImageID: true}, nil
			})
			if (err == nil) != (code == 0) {
				t.Fatal("native acceptance did not follow the recorded exit status", err)
			}
		})
	}
}

// Verify the exact sandbox policy can reach only the test controller's port;
// no Docker or arbitrary Unix socket becomes available to the shell process.
func verifyIsolatedMigrationControllerSandbox(t *testing.T, controller *isolatedMigrationController, port int) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Fatal("isolated shell sandbox requires macOS")
	}
	other, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	unixPath := filepath.Join(controller.root, "sandbox-probe.sock")
	local, err := net.Listen("unix", unixPath)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	profile := "(version 1)(allow default)(deny network-outbound)" + fmt.Sprintf("(allow network-outbound (remote ip %s))", strconv.Quote(fmt.Sprintf("localhost:%d", port)))
	probe := `import json,socket,sys
out={'allowed':False,'other_denied':False,'unix_denied':False}
with socket.create_connection(('127.0.0.1',int(sys.argv[1])),timeout=2) as s:
 s.sendall(b'{"capability":"invalid","namespace":"invalid","name":"invalid"}\n')
 out['allowed']=json.loads(s.recv(4096)).get('error') is True
try:
 with socket.create_connection(('127.0.0.1',int(sys.argv[2])),timeout=2):pass
except PermissionError:out['other_denied']=True
try:
 with socket.socket(socket.AF_UNIX,socket.SOCK_STREAM) as s:s.connect(sys.argv[3])
except PermissionError:out['unix_denied']=True
print(json.dumps(out))`
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", "-p", profile, python, "-c", probe, strconv.Itoa(port), strconv.Itoa(other.Addr().(*net.TCPAddr).Port), unixPath).Output()
	var result struct {
		Allowed     bool `json:"allowed"`
		OtherDenied bool `json:"other_denied"`
		UnixDenied  bool `json:"unix_denied"`
	}
	if err != nil || json.Unmarshal(raw, &result) != nil || !result.Allowed || !result.OtherDenied || !result.UnixDenied {
		t.Fatal("isolated controller sandbox port boundary was not enforced", err)
	}
}
