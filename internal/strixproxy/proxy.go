// Package strixproxy is the dedicated, least-privilege Docker API proxy for the
// Strix runner. It is deliberately separate from internal/dockerproxy (which is
// hard-wired to ARTEX artex-sbx-* sandboxes and the artex-sandbox network).
package strixproxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const TokenHeader = "X-Strix-Docker-Token"

const (
	defaultListen = ":2375"
	defaultSocket = "/var/run/docker.sock"
	maxBody       = 256 << 10
	maxMemory     = int64(8 << 30) // 8 GiB hard ceiling for one Strix sandbox
	maxPids       = int64(2048)
	maxNanoCPUs   = int64(4_000_000_000) // 4 CPUs
)

var (
	reAPIVersion  = regexp.MustCompile(`^/v[0-9]+\.[0-9]+(/.*)$`)
	reSandboxName = regexp.MustCompile(`^strix-sbx-[a-zA-Z0-9_.-]+$`)
	reRunID       = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
)

type Config struct {
	ListenAddr     string
	SocketPath     string
	Token          string
	HostJobRoot    string
	SandboxNetwork string
	KaliImage      string
}

type Proxy struct {
	cfg     Config
	jobRoot string
	client  *http.Client
	socket  string
	reverse *httputil.ReverseProxy
	execs   sync.Map // exec_id -> container_id
}

func New(cfg Config) (*Proxy, error) {
	cfg.Token = strings.TrimSpace(cfg.Token)
	if cfg.Token == "" {
		return nil, errors.New("strixproxy: STRIX_DOCKER_PROXY_TOKEN is required")
	}
	cfg.HostJobRoot = strings.TrimSpace(cfg.HostJobRoot)
	if cfg.HostJobRoot == "" || !filepath.IsAbs(cfg.HostJobRoot) || filepath.Clean(cfg.HostJobRoot) == "/" {
		return nil, fmt.Errorf("strixproxy: STRIX_HOST_JOB_ROOT must be an absolute non-root path (got %q)", cfg.HostJobRoot)
	}
	cfg.KaliImage = strings.TrimSpace(cfg.KaliImage)
	if cfg.KaliImage == "" {
		return nil, errors.New("strixproxy: STRIX_KALI_IMAGE is required")
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = defaultListen
	}
	if cfg.SocketPath == "" {
		cfg.SocketPath = defaultSocket
	}
	if cfg.SandboxNetwork == "" {
		cfg.SandboxNetwork = "strix-sandbox"
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", cfg.SocketPath)
		},
		MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second, DisableCompression: true,
	}
	target, _ := url.Parse("http://docker")
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.Transport = tr
	rp.FlushInterval = -1
	p := &Proxy{cfg: cfg, jobRoot: filepath.Clean(cfg.HostJobRoot), socket: cfg.SocketPath, client: &http.Client{Transport: tr}, reverse: rp}
	return p, nil
}

func Run() int {
	p, err := New(Config{
		ListenAddr:     os.Getenv("STRIX_DOCKER_PROXY_LISTEN"),
		SocketPath:     os.Getenv("STRIX_DOCKER_PROXY_SOCKET"),
		Token:          os.Getenv("STRIX_DOCKER_PROXY_TOKEN"),
		HostJobRoot:    os.Getenv("STRIX_HOST_JOB_ROOT"),
		SandboxNetwork: os.Getenv("STRIX_SANDBOX_NETWORK"),
		KaliImage:      os.Getenv("STRIX_KALI_IMAGE"),
	})
	if err != nil {
		log.Printf("[strix-proxy] startup error: %v", err)
		return 1
	}
	srv := &http.Server{Addr: p.cfg.ListenAddr, Handler: p, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		log.Printf("[strix-proxy] listening on %s (socket=%s, network=%s, job_root=%s)", p.cfg.ListenAddr, p.cfg.SocketPath, p.cfg.SandboxNetwork, p.jobRoot)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	select {
	case err := <-errCh:
		log.Printf("[strix-proxy] serve error: %v", err)
		return 1
	case <-ctx.Done():
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
		return 0
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.authorized(r) {
		writeErr(w, http.StatusUnauthorized, "unauthorized: missing or invalid strix docker proxy token")
		return
	}
	apiPath := r.URL.Path
	if m := reAPIVersion.FindStringSubmatch(apiPath); m != nil {
		apiPath = m[1]
	}
	if strings.Contains(r.URL.Path, "..") || (strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") && !strings.HasPrefix(apiPath, "/images/")) {
		writeErr(w, http.StatusForbidden, "forbidden path")
		return
	}
	switch {
	case r.Method == http.MethodGet && (apiPath == "/_ping" || apiPath == "/healthz"):
		p.forward(w, r, r.URL.Path, nil)
	case r.Method == http.MethodGet && apiPath == "/version":
		p.forward(w, r, r.URL.Path, nil)
	case r.Method == http.MethodGet && strings.HasPrefix(apiPath, "/images/") && strings.HasSuffix(apiPath, "/json") && apiPath != "/images/json":
		name := strings.TrimSuffix(strings.TrimPrefix(apiPath, "/images/"), "/json")
		if un, err := url.PathUnescape(name); err == nil {
			name = un
		}
		if name != p.cfg.KaliImage {
			writeErr(w, http.StatusForbidden, "forbidden: only the pinned Strix image may be inspected")
			return
		}
		p.forward(w, r, r.URL.EscapedPath(), nil)
	case r.Method == http.MethodGet && strings.HasPrefix(apiPath, "/networks/"):
		name := strings.TrimPrefix(apiPath, "/networks/")
		if name != p.cfg.SandboxNetwork {
			writeErr(w, http.StatusForbidden, "forbidden: only the configured Strix network may be inspected")
			return
		}
		p.forward(w, r, r.URL.Path, nil)
	case r.Method == http.MethodGet && apiPath == "/containers/json":
		if !filtersRequireManaged(r.URL.Query().Get("filters")) {
			writeErr(w, http.StatusForbidden, "forbidden: container listing requires strix.runner.managed=true label filter")
			return
		}
		p.forward(w, r, r.URL.Path, nil)
	case r.Method == http.MethodPost && apiPath == "/containers/create":
		p.handleCreate(w, r)
	case strings.HasPrefix(apiPath, "/containers/"):
		p.handleContainer(w, r, strings.TrimPrefix(apiPath, "/containers/"))
	case strings.HasPrefix(apiPath, "/exec/"):
		p.handleExec(w, r, strings.TrimPrefix(apiPath, "/exec/"))
	default:
		writeErr(w, http.StatusForbidden, "forbidden docker endpoint")
	}
}

func (p *Proxy) authorized(r *http.Request) bool {
	got := strings.TrimSpace(r.Header.Get(TokenHeader))
	if got == "" {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			got = strings.TrimSpace(auth[7:])
		}
	}
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(p.cfg.Token)) == 1
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	if !strings.Contains(path, "?") && r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	status, hdr, data, err := p.upstream(r.Context(), r.Method, path, body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream docker error: "+err.Error())
		return
	}
	copyResponse(w, status, hdr, data)
}

func (p *Proxy) upstream(ctx context.Context, method, path string, body []byte) (int, http.Header, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return resp.StatusCode, resp.Header.Clone(), data, err
}

func filtersRequireManaged(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	var mapList map[string][]string
	if err := json.Unmarshal([]byte(raw), &mapList); err == nil {
		for _, v := range mapList["label"] {
			if v == "strix.runner.managed=true" {
				return true
			}
		}
	}
	var mapObj map[string]map[string]bool
	if err := json.Unmarshal([]byte(raw), &mapObj); err == nil && mapObj["label"]["strix.runner.managed=true"] {
		return true
	}
	return false
}

func (p *Proxy) handleCreate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = "strix-sbx-" + randomHex(8)
	}
	if !reSandboxName.MatchString(name) {
		writeErr(w, http.StatusForbidden, "forbidden: container name must start with strix-sbx-")
		return
	}
	var spec map[string]any
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&spec); err != nil {
		writeErr(w, http.StatusForbidden, "invalid container create payload: "+err.Error())
		return
	}
	if err := p.validateCreate(spec); err != nil {
		writeErr(w, http.StatusForbidden, "forbidden container spec: "+err.Error())
		return
	}
	if labels, ok := spec["Labels"].(map[string]any); ok {
		labels["strix.runner.managed"] = "true"
		labels["strix.runner.owner"] = "strix-runner"
	}
	body, err := json.Marshal(spec)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	p.forward(w, r, r.URL.Path+"?name="+url.QueryEscape(name), body)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func (p *Proxy) validateCreate(spec map[string]any) error {
	image, _ := spec["Image"].(string)
	if image != p.cfg.KaliImage {
		return fmt.Errorf("image %q is not the pinned Strix image", image)
	}
	if v, ok := spec["Entrypoint"]; ok && v != nil {
		return errors.New("Entrypoint override is forbidden")
	}
	if user, _ := spec["User"].(string); user != "" && isRootUser(user) {
		return fmt.Errorf("user %q is forbidden", user)
	}
	labels, ok := spec["Labels"].(map[string]any)
	if !ok {
		return errors.New("missing labels")
	}
	runID, _ := labels["strix-run-id"].(string)
	if runID == "" || !reRunID.MatchString(runID) {
		return errors.New("missing or invalid strix-run-id label")
	}
	hc, ok := spec["HostConfig"].(map[string]any)
	if !ok {
		return errors.New("missing HostConfig")
	}
	if v, _ := hc["Privileged"].(bool); v {
		return errors.New("privileged is forbidden")
	}
	for _, key := range []string{"PidMode", "IpcMode", "UTSMode", "UsernsMode", "CgroupParent"} {
		if v, _ := hc[key].(string); v != "" {
			return fmt.Errorf("%s is forbidden", key)
		}
	}
	if v, _ := hc["NetworkMode"].(string); v != p.cfg.SandboxNetwork {
		return fmt.Errorf("network mode %q must equal %q", v, p.cfg.SandboxNetwork)
	}
	if v, _ := hc["Runtime"].(string); v != "" && v != "runc" {
		return fmt.Errorf("runtime %q is forbidden", v)
	}
	if v, _ := hc["PublishAllPorts"].(bool); v {
		return errors.New("PublishAllPorts is forbidden")
	}
	if portBindings, _ := hc["PortBindings"].(map[string]any); len(portBindings) > 0 {
		return errors.New("PortBindings are forbidden")
	}
	if v, _ := spec["NetworkingConfig"]; v != nil {
		return errors.New("NetworkingConfig is forbidden")
	}
	if extra, _ := hc["ExtraHosts"].([]any); len(extra) > 0 {
		return errors.New("ExtraHosts/host-gateway are forbidden")
	}
	if devices, _ := hc["Devices"].([]any); len(devices) > 0 {
		return errors.New("Devices are forbidden")
	}
	if binds, _ := hc["Binds"].([]any); len(binds) > 0 {
		for _, b := range binds {
			s, _ := b.(string)
			if err := p.validateBind(s); err != nil {
				return err
			}
		}
	}
	if mounts, _ := hc["Mounts"].([]any); len(mounts) > 0 {
		for _, m := range mounts {
			mm, ok := m.(map[string]any)
			if !ok {
				return errors.New("invalid mount")
			}
			if typ, _ := mm["Type"].(string); typ != "bind" {
				return fmt.Errorf("mount type %q is forbidden", typ)
			}
			src, _ := mm["Source"].(string)
			target, _ := mm["Target"].(string)
			if err := p.validateHostPath(src); err != nil {
				return err
			}
			if !validContainerPath(target) {
				return fmt.Errorf("mount target %q is outside /workspace", target)
			}
			if ro, _ := mm["ReadOnly"].(bool); !ro {
				return errors.New("source mounts must be read-only")
			}
		}
	}
	if caps, _ := hc["CapAdd"].([]any); len(caps) > 0 {
		for _, c := range caps {
			cs, _ := c.(string)
			switch strings.ToUpper(cs) {
			case "NET_RAW", "NET_ADMIN":
			default:
				return fmt.Errorf("capability %q is forbidden", cs)
			}
		}
	}
	if sec, _ := hc["SecurityOpt"].([]any); len(sec) > 0 {
		for _, s := range sec {
			ss, _ := s.(string)
			if !strings.HasPrefix(ss, "no-new-privileges") {
				return fmt.Errorf("security_opt %q is forbidden", ss)
			}
		}
	}
	if rp, ok := hc["RestartPolicy"].(map[string]any); ok {
		if n, _ := rp["Name"].(string); n != "" && n != "no" {
			return fmt.Errorf("restart policy %q is forbidden", n)
		}
	}
	if dns, _ := hc["Dns"].([]any); len(dns) > 0 {
		for _, d := range dns {
			ds, _ := d.(string)
			if net.ParseIP(strings.TrimSpace(ds)) == nil {
				return fmt.Errorf("invalid DNS IP %q", ds)
			}
		}
	}
	mem, _ := hc["Memory"].(float64)
	if mem <= 0 || int64(mem) > maxMemory {
		return errors.New("a bounded HostConfig.Memory (1..8GiB) is required")
	}
	pids, _ := hc["PidsLimit"].(float64)
	if pids <= 0 || int64(pids) > maxPids {
		return errors.New("a bounded HostConfig.PidsLimit (1..2048) is required")
	}
	nano, _ := hc["NanoCpus"].(float64)
	if nano <= 0 || int64(nano) > maxNanoCPUs {
		return errors.New("a bounded HostConfig.NanoCpus (1..4 CPUs) is required")
	}
	if swap, _ := hc["MemorySwap"].(float64); swap < 0 {
		return errors.New("negative MemorySwap is forbidden")
	}
	return nil
}

func isRootUser(user string) bool {
	u := strings.TrimSpace(strings.ToLower(user))
	if u == "root" || u == "0" || u == "0:0" || u == "root:root" {
		return true
	}
	return strings.HasPrefix(u, "0:") || strings.HasPrefix(u, "root:")
}

func (p *Proxy) validateBind(bind string) error {
	parts := strings.Split(bind, ":")
	if len(parts) != 3 {
		return fmt.Errorf("bind %q must be host:container:mode", bind)
	}
	if err := p.validateHostPath(parts[0]); err != nil {
		return err
	}
	if !validContainerPath(parts[1]) {
		return fmt.Errorf("bind target %q is outside /workspace", parts[1])
	}
	if parts[2] != "ro" && parts[2] != "rw" {
		return fmt.Errorf("bind mode %q is forbidden", parts[2])
	}
	return nil
}

func (p *Proxy) validateHostPath(source string) error {
	if source == "" || !filepath.IsAbs(source) {
		return fmt.Errorf("host path %q must be absolute", source)
	}
	clean := filepath.Clean(source)
	rel, err := filepath.Rel(p.jobRoot, clean)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("host path %q escapes STRIX_HOST_JOB_ROOT", source)
	}
	return nil
}

func validContainerPath(target string) bool {
	return target == "/workspace" || strings.HasPrefix(target, "/workspace/")
}

func (p *Proxy) handleContainer(w http.ResponseWriter, r *http.Request, tail string) {
	parts := strings.Split(tail, "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusForbidden, "invalid container id")
		return
	}
	id := parts[0]
	if len(parts) == 1 && r.Method == http.MethodDelete {
		if !p.verify(w, r, id) {
			return
		}
		p.forward(w, r, r.URL.Path, nil)
		return
	}
	if len(parts) != 2 {
		writeErr(w, http.StatusForbidden, "forbidden container endpoint")
		return
	}
	action := parts[1]
	switch {
	case r.Method == http.MethodGet && action == "json":
		if !p.verify(w, r, id) {
			return
		}
		p.forward(w, r, r.URL.Path, nil)
	case r.Method == http.MethodGet && action == "logs":
		if !p.verify(w, r, id) {
			return
		}
		p.forward(w, r, r.URL.Path, nil)
	case r.Method == http.MethodPost && (action == "start" || action == "stop" || action == "kill" || action == "wait"):
		if !p.verify(w, r, id) {
			return
		}
		p.forward(w, r, r.URL.Path, nil)
	case r.Method == http.MethodPost && action == "exec":
		if !p.verify(w, r, id) {
			return
		}
		p.handleExecCreate(w, r, id)
	default:
		writeErr(w, http.StatusForbidden, "forbidden container endpoint")
	}
}

func (p *Proxy) verify(w http.ResponseWriter, r *http.Request, id string) bool {
	status, _, data, err := p.upstream(r.Context(), http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream docker error: "+err.Error())
		return false
	}
	if status != http.StatusOK {
		writeErr(w, status, "container not found or inaccessible")
		return false
	}
	var info struct {
		Name   string `json:"Name"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if json.Unmarshal(data, &info) != nil {
		writeErr(w, http.StatusForbidden, "forbidden: container is not runner-owned")
		return false
	}
	name := strings.TrimPrefix(info.Name, "/")
	if !reSandboxName.MatchString(name) ||
		info.Config.Labels["strix.runner.managed"] != "true" ||
		info.Config.Labels["strix.runner.owner"] != "strix-runner" {
		writeErr(w, http.StatusForbidden, "forbidden: container is not runner-owned")
		return false
	}
	return true
}

type execCreateSpec struct {
	AttachStdin  bool     `json:"AttachStdin"`
	AttachStdout bool     `json:"AttachStdout"`
	AttachStderr bool     `json:"AttachStderr"`
	Tty          bool     `json:"Tty"`
	Env          []string `json:"Env,omitempty"`
	Cmd          []string `json:"Cmd"`
	WorkingDir   string   `json:"WorkingDir,omitempty"`
	User         string   `json:"User"`
	Privileged   bool     `json:"Privileged"`
}

func (p *Proxy) handleExecCreate(w http.ResponseWriter, r *http.Request, id string) {
	var spec execCreateSpec
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&spec); err != nil {
		writeErr(w, http.StatusForbidden, "invalid exec payload: "+err.Error())
		return
	}
	if spec.Privileged {
		writeErr(w, http.StatusForbidden, "privileged exec is forbidden")
		return
	}
	if spec.User != "" && isRootUser(spec.User) {
		writeErr(w, http.StatusForbidden, "root exec user is forbidden")
		return
	}
	if len(spec.Cmd) == 0 {
		writeErr(w, http.StatusForbidden, "exec command is required")
		return
	}
	body, err := json.Marshal(spec)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	status, hdr, data, err := p.upstream(r.Context(), http.MethodPost, r.URL.Path, body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream docker error: "+err.Error())
		return
	}
	if status >= 200 && status < 300 {
		var created struct {
			Id string `json:"Id"`
		}
		if json.Unmarshal(data, &created) == nil && created.Id != "" {
			p.execs.Store(created.Id, id)
		}
	}
	copyResponse(w, status, hdr, data)
}

func (p *Proxy) handleExec(w http.ResponseWriter, r *http.Request, tail string) {
	parts := strings.Split(tail, "/")
	if len(parts) != 2 || parts[0] == "" {
		writeErr(w, http.StatusForbidden, "forbidden exec endpoint")
		return
	}
	execID, action := parts[0], parts[1]
	if _, ok := p.execs.Load(execID); !ok {
		writeErr(w, http.StatusForbidden, "forbidden: exec was not created by the runner")
		return
	}
	switch {
	case r.Method == http.MethodGet && action == "json":
		p.forward(w, r, r.URL.Path, nil)
	case r.Method == http.MethodPost && (action == "start" || action == "resize"):
		// Upgrade/hijack (exec start) is handled by httputil.ReverseProxy; the
		// dedicated proxy still enforces token auth and exec ownership above.
		p.reverse.ServeHTTP(w, r)
	default:
		writeErr(w, http.StatusForbidden, "forbidden exec endpoint")
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

func copyResponse(w http.ResponseWriter, status int, hdr http.Header, data []byte) {
	for _, k := range []string{"Content-Type", "Docker-Experimental", "Api-Version", "Ostype"} {
		if v := hdr.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
