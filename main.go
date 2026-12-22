package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/*
var web embed.FS

const maxOutput = 1024 * 1024

type runEvent struct {
	Sequence  int    `json:"sequence"`
	Operation string `json:"operation"`
	Status    string `json:"status"`
	Started   string `json:"started"`
	Finished  string `json:"finished,omitempty"`
}

type run struct {
	ID          string     `json:"id"`
	Number      int        `json:"number"`
	ProjectID   string     `json:"projectId,omitempty"`
	Operation   string     `json:"operation"`
	Targeted    bool       `json:"targeted,omitempty"`
	Directory   string     `json:"directory"`
	Status      string     `json:"status"`
	Output      string     `json:"output"`
	ANSIOutput  string     `json:"ansiOutput,omitempty"`
	Created     string     `json:"created"`
	Error       string     `json:"error,omitempty"`
	Events      []runEvent `json:"events"`
	parallelism int
	env         []string
	secrets     []string
	cancel      context.CancelFunc
	approval    *applyApproval
	rejected    bool
}

type applyApproval struct {
	stdin     io.WriteCloser
	prompt    string
	submitted bool
}

type runSeries struct {
	projectID string
	operation string
}

type server struct {
	mu           sync.Mutex
	token        [32]byte
	session      string
	terraform    string
	profilesPath string
	projectsPath string
	projectsMu   sync.Mutex
	noApply      bool
	ollamaURL    string
	ollamaModel  string
	runs         []*run
	active       *run
	nextID       int
	nextEvent    int
	runNumbers   map[runSeries]int
	stopping     bool
	wg           sync.WaitGroup
}

func newServer(token, terraform string) (*server, error) {
	if len(token) < 32 {
		return nil, errors.New("TFWRAP_TOKEN must contain at least 32 characters")
	}
	return &server{token: sha256.Sum256([]byte(token)), session: rand.Text(), terraform: terraform, runNumbers: make(map[runSeries]int)}, nil
}

func projectBranch(w http.ResponseWriter, req *http.Request) {
	var input struct {
		Directory string `json:"directory"`
	}
	if !decode(w, req, &input) {
		return
	}
	dir, err := directory(input.Directory)
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "branch", "--show-current")
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && strings.HasPrefix(string(exit.Stderr), "fatal: not a git repository") {
		sendJSON(w, 200, map[string]string{})
		return
	}
	if err != nil {
		apiError(w, 500, "Could not read Git branch: "+err.Error())
		return
	}
	sendJSON(w, 200, map[string]string{"branch": strings.TrimSuffix(string(out), "\n")})
}

func directory(path string) (string, error) {
	if path == "" {
		return "", errors.New("directory is required")
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("directory must be an absolute path on the server")
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve directory: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("inspect directory: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("path must be an existing directory")
	}
	return path, nil
}

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("write response: %v", err)
	}
}

func apiError(w http.ResponseWriter, status int, message string) {
	sendJSON(w, status, map[string]string{"error": message})
}

func decode(w http.ResponseWriter, req *http.Request, value any) bool {
	req.Body = http.MaxBytesReader(w, req.Body, 64*1024)
	decoder := json.NewDecoder(req.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		apiError(w, http.StatusBadRequest, "invalid request: "+err.Error())
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		apiError(w, http.StatusBadRequest, "expected a single JSON object")
		return false
	}
	return true
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, req *http.Request) {
		sendJSON(w, 200, map[string]string{"session": s.session})
	})
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, req *http.Request) {
		config := map[string]string{}
		if s.ollamaURL != "" {
			config["explainModel"] = s.ollamaModel
		}
		if s.noApply {
			config["applyDisabled"] = "true"
		}
		sendJSON(w, 200, config)
	})
	mux.HandleFunc("GET /api/profiles", s.listProfiles)
	mux.HandleFunc("GET /api/projects", s.handleProjects)
	mux.HandleFunc("POST /api/projects", s.handleProjects)
	mux.HandleFunc("POST /api/branch", projectBranch)
	mux.HandleFunc("GET /api/runs", func(w http.ResponseWriter, req *http.Request) {
		s.mu.Lock()
		items := make([]*run, len(s.runs))
		for i, r := range s.runs {
			items[i] = snapshot(r)
		}
		s.mu.Unlock()
		sendJSON(w, 200, items)
	})
	mux.HandleFunc("POST /api/runs", s.startRun)
	mux.HandleFunc("POST /api/runs/{id}/summary", s.summary)
	mux.HandleFunc("POST /api/runs/{id}/explain", s.explainChange)
	mux.HandleFunc("POST /api/runs/{id}/{action}", s.action)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		if path == "/" {
			path = "/index.html"
		}
		if path != "/index.html" && path != "/app.js" && path != "/style.css" && path != "/favicon.svg" && path != "/theme.js" {
			http.NotFound(w, req)
			return
		}
		content, err := web.ReadFile("web" + path)
		if err != nil {
			apiError(w, 500, "UI asset unavailable")
			return
		}
		switch path {
		case "/app.js", "/theme.js":
			w.Header().Set("Content-Type", "text/javascript")
		case "/style.css":
			w.Header().Set("Content-Type", "text/css")
		case "/favicon.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		if _, err := w.Write(content); err != nil {
			log.Printf("write UI: %v", err)
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if strings.HasPrefix(req.URL.Path, "/api/") {
			token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			hash := sha256.Sum256([]byte(token))
			valid := subtle.ConstantTimeCompare(hash[:], s.token[:]) | subtle.ConstantTimeCompare([]byte(token), []byte(s.session))
			if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") || valid != 1 {
				apiError(w, 401, "invalid access token")
				return
			}
		}
		mux.ServeHTTP(w, req)
	})
}

func environment(values map[string]string) ([]string, []string, error) {
	env := make([]string, 0, len(values)+4)
	// Do not pass the server's access token or ambient cloud credentials to Terraform.
	for _, key := range []string{"PATH", "HOME", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR", "LANG", "SSH_AUTH_SOCK"} {
		if _, overridden := values[key]; overridden {
			continue
		}
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	secrets := []string{}
	for key, value := range values {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
			return nil, nil, errors.New("invalid environment variable name or value")
		}
		if key == "TFWRAP_TOKEN" || key == "TF_INPUT" || key == "TF_IN_AUTOMATION" || strings.HasPrefix(key, "TF_CLI_ARGS") {
			return nil, nil, fmt.Errorf("%s is reserved", key)
		}
		env = append(env, key+"="+value)
		if value != "" {
			secrets = append(secrets, value)
		}
	}
	env = append(env, "TF_INPUT=0", "TF_IN_AUTOMATION=1")
	return env, secrets, nil
}

type planTarget struct {
	RunID    string `json:"runId"`
	Resource string `json:"resource"`
}

// Check the exact displayed address, including any module and instance keys.
func (s *server) validTarget(target planTarget, projectID, dir string) bool {
	if target.Resource == "" || strings.Contains(target.Resource, "[redacted]") || strings.ContainsAny(target.Resource, "\x00\r\n") {
		return false
	}
	for _, r := range s.runs {
		if r.ID == target.RunID && r.Operation == "plan" && r.ProjectID == projectID && r.Directory == dir {
			for _, change := range parsePlan(r.Output) {
				if change.Resource == target.Resource {
					return true
				}
			}
			return false
		}
	}
	return false
}

func (s *server) startRun(w http.ResponseWriter, req *http.Request) {
	var input struct {
		Directory   string            `json:"directory"`
		ProjectID   string            `json:"projectId"`
		Operation   string            `json:"operation"`
		Upgrade     *bool             `json:"upgrade"`
		Parallelism *int              `json:"parallelism"`
		Target      *planTarget       `json:"target"`
		Env         map[string]string `json:"env"`
		Profile     string            `json:"profile"`
		Confirm     bool              `json:"confirm"`
	}
	if !decode(w, req, &input) {
		return
	}
	clearAllowed := false
	if input.Profile != "" {
		if input.Directory != "" || len(input.Env) > 0 {
			apiError(w, 400, "a profile cannot be combined with a directory or environment variables")
			return
		}
		profiles, err := s.loadProfiles()
		if err != nil {
			apiError(w, 400, err.Error())
			return
		}
		selected, ok := profiles[input.Profile]
		if !ok {
			apiError(w, 400, fmt.Sprintf("profile %q not found in %s", input.Profile, s.profilesPath))
			return
		}
		input.Directory, input.Env = selected.Directory, selected.Env
		clearAllowed = selected.Clear
	}
	if len(input.ProjectID) > 128 || strings.ContainsAny(input.ProjectID, "\x00\r\n") {
		apiError(w, 400, "invalid project ID")
		return
	}
	if input.Operation == "" {
		input.Operation = "plan"
	}
	if input.Operation != "init" && input.Operation != "plan" && input.Operation != "apply" && input.Operation != "clear" {
		apiError(w, 400, "operation must be init, plan, apply, or clear")
		return
	}
	if (input.Operation == "apply" || input.Operation == "clear") && s.noApply {
		apiError(w, 403, input.Operation+" is disabled: the server was started with -no-apply")
		return
	}
	if input.Operation == "clear" {
		if !clearAllowed {
			apiError(w, 403, "clear requires a profile with clear enabled")
			return
		}
		if !input.Confirm {
			apiError(w, 400, "explicit confirmation is required")
			return
		}
	}
	if input.Target != nil && input.Operation != "plan" {
		apiError(w, 400, "target is only valid for plan")
		return
	}
	if input.Operation != "init" && input.Upgrade != nil {
		apiError(w, 400, "upgrade is only valid for init")
		return
	}
	if input.Operation != "plan" && input.Operation != "apply" && input.Parallelism != nil {
		apiError(w, 400, "parallelism is only valid for plan or apply")
		return
	}
	if input.Parallelism != nil && *input.Parallelism < 0 {
		apiError(w, 400, "parallelism must be a positive integer, or 0 to use Terraform's default")
		return
	}
	dir, err := directory(input.Directory)
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	env, secrets, err := environment(input.Env)
	if err != nil {
		apiError(w, 400, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil || s.stopping {
		apiError(w, 409, "another operation is running or the server is stopping")
		return
	}
	if input.Target != nil && !s.validTarget(*input.Target, input.ProjectID, dir) {
		apiError(w, 400, "target must be an unredacted resource from a plan for this project and directory; run a new plan")
		return
	}
	status := "initializing"
	if input.Operation == "plan" {
		status = "planning"
	} else if input.Operation == "apply" {
		status = "applying"
	} else if input.Operation == "clear" {
		status = "clearing"
	}
	if len(s.runs) >= 20 {
		old := s.runs[0]
		s.cleanup(old)
		s.runs = s.runs[1:]
	}
	s.nextID++
	series := runSeries{projectID: input.ProjectID, operation: input.Operation}
	s.runNumbers[series]++
	r := &run{ID: fmt.Sprint(s.nextID), Number: s.runNumbers[series], ProjectID: input.ProjectID, Operation: input.Operation, Directory: dir, Status: status, Created: time.Now().UTC().Format(time.RFC3339), env: env, secrets: secrets}
	r.parallelism = 100
	if input.Parallelism != nil {
		r.parallelism = *input.Parallelism
	}
	s.runs = append(s.runs, r)
	upgrade := input.Upgrade == nil || *input.Upgrade
	s.launch(r, input.Operation, upgrade, input.Target)
	sendJSON(w, 202, snapshot(r))
}

func (s *server) action(w http.ResponseWriter, req *http.Request) {
	var input struct {
		Confirm bool `json:"confirm"`
	}
	if !decode(w, req, &input) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var r *run
	for _, item := range s.runs {
		if item.ID == req.PathValue("id") {
			r = item
		}
	}
	if r == nil {
		apiError(w, 404, "run not found")
		return
	}
	switch req.PathValue("action") {
	case "approve", "reject":
		if r.Status != "awaiting_approval" || s.active != r || s.stopping || r.approval == nil || r.approval.submitted {
			apiError(w, 409, "Terraform is not awaiting approval")
			return
		}
		if req.PathValue("action") == "approve" && !input.Confirm {
			apiError(w, 400, "explicit confirmation is required")
			return
		}
		answer := "yes\n"
		if req.PathValue("action") == "reject" {
			answer = "no\n"
			r.rejected = true
		}
		r.approval.submitted = true
		r.Status = "applying"
		if r.rejected {
			r.Status = "cancelling"
		}
		r.Events[len(r.Events)-1].Status = r.Status
		if _, err := io.WriteString(r.approval.stdin, answer); err != nil {
			r.cancel()
			apiError(w, 500, "could not send approval response to Terraform: "+err.Error())
			return
		}
	case "cancel":
		if s.active == r {
			r.Status = "cancelling"
			r.Events[len(r.Events)-1].Status = "cancelling"
			r.cancel()
		} else {
			apiError(w, 409, "run is not active")
			return
		}
	default:
		apiError(w, 404, "unknown action")
		return
	}
	sendJSON(w, 202, snapshot(r))
}

func snapshot(r *run) *run {
	result := *r
	result.Events = append([]runEvent(nil), r.Events...)
	if len(r.Events) == 0 || r.Events[len(r.Events)-1].Finished == "" {
		result.prepareOutput()
	}
	return &result
}

var ansiStyle = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func (r *run) prepareOutput() {
	colored := r.Output
	r.Output = ansiStyle.ReplaceAllString(colored, "")
	for _, secret := range r.secrets {
		r.Output = strings.ReplaceAll(r.Output, secret, "[redacted]")
		colored = strings.ReplaceAll(colored, secret, "[redacted]")
		r.Error = strings.ReplaceAll(r.Error, secret, "[redacted]")
	}
	// A style change can split a secret. Only expose equivalent redacted text.
	if colored != r.Output && ansiStyle.ReplaceAllString(colored, "") == r.Output {
		r.ANSIOutput = colored
	}
}

func (s *server) cleanup(r *run) {
	r.env = nil
	r.secrets = nil
}

type outputWriter struct {
	s *server
	r *run
}

func (o outputWriter) Write(data []byte) (int, error) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	o.r.Output += string(data)
	if len(o.r.Output) > maxOutput {
		o.r.Output = "[earlier output truncated]\n" + o.r.Output[len(o.r.Output)-maxOutput:]
	}
	if approval := o.r.approval; approval != nil && !approval.submitted && o.r.Status == "applying" {
		approval.prompt += string(data)
		if len(approval.prompt) > 4096 {
			approval.prompt = approval.prompt[len(approval.prompt)-4096:]
		}
		// Terraform can split its approval prompt across output writes.
		prompt := ansiStyle.ReplaceAllString(approval.prompt, "")
		if strings.Contains(prompt, "Only 'yes' will be accepted to approve.") &&
			strings.HasSuffix(strings.TrimSpace(prompt), "Enter a value:") {
			o.r.Status = "awaiting_approval"
			o.r.Events[len(o.r.Events)-1].Status = "awaiting_approval"
		}
	}
	return len(data), nil
}

func (s *server) command(ctx context.Context, r *run, args ...string) error {
	writer := outputWriter{s, r}
	binary := s.terraform
	if r.Operation == "clear" {
		binary = "./clear.sh"
		fmt.Fprintln(writer, "\n$ ./clear.sh")
	} else {
		fmt.Fprintf(writer, "\n$ terraform %s\n", strings.Join(args, " "))
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = r.Directory
	cmd.Env = r.env
	if r.Operation == "apply" {
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return fmt.Errorf("open Terraform approval input: %w", err)
		}
		s.mu.Lock()
		r.approval = &applyApproval{stdin: stdin}
		s.mu.Unlock()
	}
	cmd.Stdout = writer
	cmd.Stderr = writer
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 3 * time.Second
	err := cmd.Run()
	// Also stop provider descendants left behind after the main process exits.
	if cmd.Process != nil {
		if killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			log.Printf("stop Terraform descendants: %v", killErr)
		}
	}
	return err
}

func (s *server) launch(r *run, operation string, upgrade bool, target *planTarget) {
	r.Targeted = target != nil
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	r.cancel = cancel
	s.active = r
	s.nextEvent++
	r.Events = append(r.Events, runEvent{
		Sequence:  s.nextEvent,
		Operation: operation,
		Status:    r.Status,
		Started:   time.Now().UTC().Format(time.RFC3339Nano),
	})
	eventIndex := len(r.Events) - 1
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		var err error
		switch operation {
		case "clear":
			err = s.command(ctx, r)
		case "plan", "apply":
			args := []string{operation, "-input=false"}
			if operation == "apply" {
				args[1] = "-input=true"
			} else if target != nil {
				args = append(args, "-target="+target.Resource)
			}
			if r.parallelism > 0 {
				args = append(args, fmt.Sprintf("-parallelism=%d", r.parallelism))
			}
			err = s.command(ctx, r, args...)
		case "init":
			args := []string{"init", "-input=false"}
			if upgrade {
				args = append(args, "-upgrade")
			}
			err = s.command(ctx, r, args...)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.active = nil
		r.approval = nil
		switch {
		case r.rejected:
			r.Status = "cancelled"
		case ctx.Err() != nil:
			r.Status = "cancelled"
			r.Error = ctx.Err().Error()
		case err != nil:
			r.Status = "failed"
			r.Error = err.Error()
		default:
			r.Status = "succeeded"
		}
		event := &r.Events[eventIndex]
		event.Status = r.Status
		event.Finished = time.Now().UTC().Format(time.RFC3339Nano)
		r.prepareOutput()
		s.cleanup(r)
	}()
}

func (s *server) close() {
	s.mu.Lock()
	s.stopping = true
	if s.active != nil {
		s.active.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		s.cleanup(r)
	}
}

func main() {
	noApply := flag.Bool("no-apply", false, "refuse apply and clear requests until restarted without this flag")
	showVersion := flag.Bool("version", false, "print the tf-runner version and exit")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "tf-runner %s\nUsage: tf-runner [options]\n", Version)
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println(Version)
		return
	}
	binary, err := exec.LookPath("terraform")
	if err != nil {
		log.Fatal("terraform must be installed and available on PATH")
	}
	s, err := newServer(os.Getenv("TFWRAP_TOKEN"), binary)
	if err != nil {
		log.Fatal(err)
	}
	if s.ollamaURL, err = ollamaEndpoint(os.Getenv("TFWRAP_OLLAMA_URL")); err != nil {
		log.Fatal(err)
	}
	if s.ollamaModel = os.Getenv("TFWRAP_OLLAMA_MODEL"); s.ollamaModel == "" {
		s.ollamaModel = defaultOllamaModel
	}
	s.noApply = *noApply
	if s.noApply {
		log.Print("apply and clear are disabled (-no-apply); Init and Plan only")
	}
	s.profilesPath = defaultProfilesPath()
	if s.profilesPath == "" {
		log.Fatal("cannot locate home directory for project storage")
	}
	s.projectsPath = filepath.Join(filepath.Dir(s.profilesPath), "projects.json")
	defer s.close()
	addr := os.Getenv("TFWRAP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	httpServer := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("HTTP shutdown: %v", err)
		}
	}()
	log.Printf("Terraform runner listening on %s", listener.Addr())
	if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("HTTP server: %v", err)
	}
}
