package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sia.local/sia"
)

const panelPort = 17680
const authField = "sia_session"
const authenticatedPayloadLimit = 64 << 10

type options struct {
	platform, assets, state, geo string
	port                         int
	background                   bool
	startupArgs                  []string
}

type panelInstance struct {
	address, key string
	supervisor   *supervisor
}

func parseOptions() (string, options, error) {
	action := "launch"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	var opt options
	flags := flag.NewFlagSet("sia "+action, flag.ContinueOnError)
	flags.StringVar(&opt.platform, "platform", platformName(), "target platform")
	flags.StringVar(&opt.assets, "assets", "", "directory with both engines and geo data")
	flags.StringVar(&opt.geo, "geo", "", "directory with geo data")
	flags.StringVar(&opt.state, "state", "", "private settings directory")
	flags.IntVar(&opt.port, "port", panelPort, "local panel port")
	if action == "launch" {
		flags.BoolVar(&opt.background, "background", false, "start the Windows tray in the background")
	}
	if err := flags.Parse(args); err != nil {
		return "", opt, err
	}
	if opt.state == "" {
		path, err := os.UserConfigDir()
		if err != nil {
			return "", opt, err
		}
		opt.state = filepath.Join(path, "SIA")
	}
	assets, err := mediaBinaryPath(opt.platform, opt.assets)
	if err != nil {
		return "", opt, err
	}
	opt.assets = assets
	if opt.geo == "" {
		opt.geo = filepath.Join(assets, "geo")
	}
	opt.state, err = filepath.Abs(opt.state)
	if err == nil && action == "launch" && opt.platform == "windows" {
		opt.geo, err = filepath.Abs(opt.geo)
		flags.Visit(func(flag *flag.Flag) {
			switch flag.Name {
			case "state", "assets", "geo", "port":
				opt.startupArgs = append(opt.startupArgs, "-"+flag.Name, flag.Value.String())
			}
		})
	}
	return action, opt, err
}

func localClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{}}
}

func matches(candidate, key string) bool {
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(key)) == 1
}

func authorize(r *http.Request, key string) bool {
	if bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); matches(bearer, key) {
		return true
	}
	cookie, err := r.Cookie(authField)
	return err == nil && matches(cookie.Value, key)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func failure(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, fields{"error": message})
}

func (s *supervisor) handler(panel string, key string, shutdown func()) http.Handler {
	web, _ := fs.Sub(sia.Files, "web")
	static := http.FileServer(http.FS(web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != panel {
			failure(w, http.StatusForbidden, "请通过 SIA 打开设置")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		if r.Method == "GET" && r.URL.Path == "/" {
			if supplied := r.URL.Query().Get("key"); supplied != "" && matches(supplied, key) {
				http.SetCookie(w, &http.Cookie{Name: authField, Value: key, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
		}
		if !authorize(r, key) {
			if r.URL.Path == "/" {
				http.Error(w, "请从 SIA 应用打开管理界面。", http.StatusUnauthorized)
			} else {
				failure(w, http.StatusUnauthorized, "请重新从 SIA 打开管理界面")
			}
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			static.ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" {
			origin := r.Header.Get("Origin")
			if r.Header.Get("X-SIA-Request") != "1" || (origin != "" && origin != "http://"+panel) {
				failure(w, http.StatusForbidden, "请求来源无效")
				return
			}
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/status":
			s.mu.Lock()
			defer s.mu.Unlock()
			writeJSON(w, http.StatusOK, s.status())
		case r.Method == "GET" && r.URL.Path == "/api/vpn-state" && s.files.platform == "android":
			s.mu.Lock()
			defer s.mu.Unlock()
			writeJSON(w, http.StatusOK, fields{"running": s.runningLocked() && s.coreReady})
		case r.Method == "GET" && r.URL.Path == "/api/telemetry" && supportsFullDashboard(s.files.platform):
			writeJSON(w, http.StatusOK, s.telemetry(r.Context()))
		case r.Method == "GET" && r.URL.Path == "/api/core-updates" && coreUpdatesSupported(s.files.platform):
			s.mu.Lock()
			defer s.mu.Unlock()
			writeJSON(w, http.StatusOK, s.viewCoreUpdatesLocked())
		case r.Method == "GET" && r.URL.Path == "/api/batch" && supportsNodeControls(s.files.platform):
			id, after := r.URL.Query().Get("id"), r.URL.Query().Get("after")
			if err := validateBatchID(id); err != nil {
				failure(w, http.StatusBadRequest, err.Error())
				return
			}
			reply, err := s.waitBatch(r.Context(), id, after)
			if err != nil {
				failure(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, reply)
		case r.Method == "GET" && r.URL.Path == "/api/delay":
			id := r.URL.Query().Get("id")
			if _, ok := siteConnectivityTargetByID(id); ok {
				reply, err := s.siteConnectivity(r.Context(), id)
				if err != nil {
					failure(w, http.StatusBadGateway, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, reply)
				return
			}
			ms, err := s.delay(r.Context(), id)
			if err != nil {
				failure(w, http.StatusBadGateway, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, fields{"delay": ms})
		case r.Method == "POST" && r.URL.Path == "/api/change":
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, authenticatedPayloadLimit))
			var c changes
			if err != nil || decodeRequest(raw, &c) != nil {
				failure(w, http.StatusBadRequest, "请求内容无效")
				return
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if err := s.mutate(r.Context(), c); err != nil {
				s.noteOperationFailure(c.Action, err)
				failure(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, s.status())
		case r.Method == "POST" && r.URL.Path == "/api/shutdown" && s.files.platform != "openwrt":
			writeJSON(w, http.StatusOK, fields{"ok": true})
			shutdown()
		default:
			failure(w, http.StatusNotFound, "功能不存在")
		}
	})
}

func serve(opt options) error {
	return servePanel(context.Background(), opt, nil, nil)
}

func servePanel(parent context.Context, opt options, listener net.Listener, ready chan<- panelInstance) error {
	if listener == nil {
		var err error
		listener, err = net.Listen("tcp4", listenAddress(opt.port))
		if err != nil {
			return fmt.Errorf("管理端口 %d 已被占用", opt.port)
		}
	}
	defer listener.Close()
	if err := os.MkdirAll(opt.state, 0700); err != nil {
		return err
	}
	localRules, err := loadLocalRules(opt.state)
	if err != nil {
		return err
	}
	builtInRules, err := loadBuiltInRules(opt.platform, localRules)
	if err != nil {
		return err
	}
	panel := listener.Addr().String()
	key, err := secretFile(filepath.Join(opt.state, "session.key"))
	if err != nil {
		return err
	}
	coreKey, err := randomSecret()
	if err != nil {
		return err
	}
	s := &supervisor{
		files: engineFiles{
			platform: opt.platform, state: opt.state, assets: opt.assets, geoDir: opt.geo, secret: coreKey, localRules: localRules,
			builtInRules: builtInRules,
		},
		client: localClient(8 * time.Second),
	}
	if opt.platform == "openwrt" {
		s.diagnostics.enableSystem(os.Stdout)
	}
	s.profile, err = loadProfile(s.profilePath())
	if err != nil {
		return err
	}
	if err := clearPlatform(opt.platform, opt.state); err != nil {
		s.note(err.Error())
	}
	s.diagnostics.noteSwitch("SIA 已就绪")

	ctx, cancel := signal.NotifyContext(parent, shutdownSignals()...)
	defer cancel()
	if coreUpdatesSupported(opt.platform) {
		if opt.platform != "android" {
			s.files.loadCoreInstalls()
		} else {
			pruneAndroidUpdateCache(opt.state, "")
		}
		s.loadRuleLibrary()
		s.coreUpdates.context = ctx
	}
	if supportsNodeControls(opt.platform) {
		s.startFailoverMonitor(ctx)
	}
	server := &http.Server{
		Handler: s.handler(panel, key, cancel), ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 80 * time.Second, IdleTimeout: 20 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	errs := make(chan error, 1)
	go func() {
		errs <- server.Serve(listener)
	}()
	if ready != nil {
		ready <- panelInstance{address: panel, key: key, supervisor: s}
	}
	select {
	case err = <-errs:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	case <-ctx.Done():
		limit, stop := context.WithTimeout(context.Background(), 4*time.Second)
		defer stop()
		_ = server.Shutdown(limit)
		_ = server.Close()
	}
	cancel()
	s.mu.Lock()
	if stopErr := s.stop(); err == nil {
		err = stopErr
	}
	s.mu.Unlock()
	s.coreUpdates.work.Wait()
	return err
}

func localRequest(opt options, path, method string, body io.Reader) ([]byte, error) {
	return requestPanel(opt, path, method, body, 75*time.Second)
}

func requestPanel(opt options, path, method string, body io.Reader, timeout time.Duration) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(opt.state, "session.key"))
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(string(raw))
	if !secretPattern.MatchString(token) {
		return nil, errors.New("本地访问凭据无效")
	}
	req, err := http.NewRequest(method, "http://"+listenAddress(opt.port)+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-SIA-Request", "1")
	}
	resp, err := localClient(timeout).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
}

func launch(opt options) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "serve", "-platform", opt.platform, "-state", opt.state, "-assets", opt.assets, "-geo", opt.geo, "-port", fmt.Sprint(opt.port))
	setupProcess(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	var raw []byte
	for range 40 {
		content, e := localRequest(opt, "/api/status", "GET", nil)
		if e == nil {
			var reply status
			if json.Unmarshal(content, &reply) == nil && reply.Version == version {
				raw, err = os.ReadFile(filepath.Join(opt.state, "session.key"))
				if err == nil {
					break
				}
			}
		}
		time.Sleep(125 * time.Millisecond)
	}
	if len(raw) == 0 {
		return errors.New("无法打开 SIA。请检查端口 17680 是否已被占用")
	}
	addr := "http://" + listenAddress(opt.port) + "/?key=" + strings.TrimSpace(string(raw))
	var open *exec.Cmd
	if runtime.GOOS == "windows" {
		open = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", addr)
	} else {
		open = exec.Command("xdg-open", addr)
	}
	setupProcess(open)
	if _, err := open.Output(); err != nil {
		fmt.Println(addr)
		return errors.New("无法打开浏览器")
	}
	return nil
}

func run() error {
	action, opt, err := parseOptions()
	if err != nil {
		return err
	}
	switch action {
	case "serve":
		return serve(opt)
	case "launch":
		if handled, err := launchTray(opt); handled {
			return err
		}
		return launch(opt)
	case "shutdown":
		if handled, err := shutdownTray(opt); handled {
			return err
		}
		_, err := localRequest(opt, "/api/shutdown", "POST", nil)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			var netError net.Error
			if !errors.As(err, &netError) {
				return err
			}
		}
		return nil
	case "cleanup":
		err := clearPlatform(opt.platform, opt.state)
		writeCleanupDiagnostic(opt.platform, err)
		return err
	case "rpc":
		return routeRPC(opt)
	case "version":
		fmt.Println(version)
		return nil
	default:
		return errors.New("命令无效")
	}
}

func routeRPC(opt options) error {
	var request struct {
		Method string          `json:"method"`
		ID     string          `json:"id"`
		Body   json.RawMessage `json:"body"`
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, authenticatedPayloadLimit))
	if err != nil || json.Unmarshal(raw, &request) != nil {
		return json.NewEncoder(os.Stdout).Encode(fields{"error": "请求内容无效"})

	}
	var result []byte
	switch request.Method {
	case "status":
		result, err = localRequest(opt, "/api/status", "GET", nil)
	case "telemetry":
		result, err = localRequest(opt, "/api/telemetry", "GET", nil)
	case "core_updates":
		result, err = localRequest(opt, "/api/core-updates", "GET", nil)
	case "batch":
		var args struct {
			ID    string `json:"id"`
			After string `json:"after"`
		}
		if json.Unmarshal(request.Body, &args) != nil || validateBatchID(args.ID) != nil {
			return json.NewEncoder(os.Stdout).Encode(fields{"error": "批量测速任务不存在"})
		}
		query := url.Values{"id": {args.ID}, "after": {args.After}}
		result, err = localRequest(opt, "/api/batch?"+query.Encode(), "GET", nil)
	case "change":
		var args struct {
			Body json.RawMessage `json:"body"`
		}
		if json.Unmarshal(request.Body, &args) != nil || len(args.Body) == 0 {
			return json.NewEncoder(os.Stdout).Encode(fields{"error": "请求内容无效"})

		}
		result, err = localRequest(opt, "/api/change", "POST", strings.NewReader(string(args.Body)))
	case "delay":
		if request.ID == "" {
			var args struct{ ID string }
			_ = json.Unmarshal(request.Body, &args)
			request.ID = args.ID
		}
		if !validDelayID(request.ID) {
			fmt.Println("{\"error\":\"节点不存在\"}")
			return nil
		}
		result, err = localRequest(opt, "/api/delay?id="+request.ID, "GET", nil)
	default:
		return json.NewEncoder(os.Stdout).Encode(fields{"error": "请求内容无效"})

	}
	if err != nil || !json.Valid(result) {
		fmt.Println("{\"error\":\"SIA 服务未启动。请启动服务后重试\"}")
		return nil
	}
	_, err = os.Stdout.Write(append(result, '\n'))
	return err
}

func main() {
	if err := run(); err != nil {
		reportError(err)
		log.Print(err)
		os.Exit(1)
	}
}
