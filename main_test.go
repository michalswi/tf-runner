package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const testToken = "test-only-token-with-at-least-32-characters"

func fixture(t *testing.T, script string) *server {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "terraform")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(testToken, binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s
}

func request(t *testing.T, s *server, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, req)
	return w
}

func start(t *testing.T, s *server, env map[string]string) run {
	t.Helper()
	return startOperation(t, s, t.TempDir(), "plan", env)
}

func startOperation(t *testing.T, s *server, dir, operation string, env map[string]string) run {
	t.Helper()
	w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": dir, "operation": operation, "env": env})
	if w.Code != 202 {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	var r run
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func waitStatus(t *testing.T, s *server, id, status string) run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		w := request(t, s, "GET", "/api/runs", testToken, nil)
		var items []run
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
		for _, r := range items {
			if r.ID == id && r.Status == status {
				return r
			}
			if r.ID == id && r.Status == "failed" && status != "failed" {
				t.Fatalf("unexpected failure: %+v", r)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("run %s did not reach %s", id, status)
	return run{}
}

func TestSessionEndsOnRestart(t *testing.T) {
	s := fixture(t, "exit 0\n")
	if w := request(t, s, "POST", "/api/session", "incorrect", nil); w.Code != 401 {
		t.Fatalf("invalid token: %d", w.Code)
	}
	w := request(t, s, "POST", "/api/session", testToken, nil)
	var result struct{ Session string }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || result.Session == "" || result.Session == testToken {
		t.Fatal("expected a separate session credential")
	}
	if w := request(t, s, "GET", "/api/config", result.Session, nil); w.Code != 200 {
		t.Fatalf("restore session: %d", w.Code)
	}
	restarted := fixture(t, "exit 0\n")
	if w := request(t, restarted, "GET", "/api/runs", result.Session, nil); w.Code != 401 {
		t.Fatalf("old session after restart: %d", w.Code)
	}
	if w := request(t, restarted, "POST", "/api/session", testToken, nil); w.Code != 200 {
		t.Fatalf("reconnect after restart: %d", w.Code)
	}
}

func TestProjectBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git not installed")
	}
	s := fixture(t, "")
	root := t.TempDir()
	dir := filepath.Join(root, "terraform")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		w := request(t, s, "POST", "/api/branch", testToken, map[string]string{"directory": dir})
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
			t.Fatalf("branch: got %d %s, want %s", w.Code, w.Body.String(), want)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "GIT_CONFIG_NOSYSTEM=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	check(`{}`)
	git("init")
	git("symbolic-ref", "HEAD", "refs/heads/feature/infra")
	check(`{"branch":"feature/infra"}`)
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-m", "initial")
	git("checkout", "--detach")
	check(`{"branch":""}`)
}

func TestAuthenticationAndProjectDirectories(t *testing.T) {
	s := fixture(t, "exit 0\n")
	for _, token := range []string{"", "incorrect"} {
		if w := request(t, s, "GET", "/api/runs", token, nil); w.Code != 401 {
			t.Fatalf("unauthenticated request: %d", w.Code)
		}
	}
	if w := request(t, s, "GET", "/", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Terraform Runner") {
		t.Fatal("embedded UI unavailable")
	}
	first := t.TempDir()
	second := t.TempDir()
	link := filepath.Join(t.TempDir(), "project-link")
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../", ".", "", file, filepath.Join(first, "missing")} {
		w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": path})
		if w.Code != 400 {
			t.Fatalf("accepted invalid directory %q: %d", path, w.Code)
		}
	}
	for _, path := range []string{first, second, link} {
		w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": path})
		if w.Code != 202 {
			t.Fatalf("rejected project directory %q: %d %s", path, w.Code, w.Body.String())
		}
		var r run
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		if r.Directory != resolved {
			t.Fatalf("directory = %q, want %q", r.Directory, resolved)
		}
		waitStatus(t, s, r.ID, "succeeded")
	}
}

func TestProjectIDInRunHistory(t *testing.T) {
	s := fixture(t, "exit 0\n")
	projectDir := t.TempDir()
	for _, id := range []string{"project-one", "project-two", ""} {
		w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": projectDir, "projectId": id})
		if w.Code != http.StatusAccepted {
			t.Fatalf("start project %q: %d %s", id, w.Code, w.Body.String())
		}
		var r run
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.ProjectID != id {
			t.Fatalf("project ID = %q, want %q", r.ProjectID, id)
		}
		r = waitStatus(t, s, r.ID, "succeeded")
		if r.ProjectID != id {
			t.Fatalf("history project ID = %q, want %q", r.ProjectID, id)
		}
	}
	for _, id := range []string{strings.Repeat("x", 129), "invalid\nid"} {
		w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": projectDir, "projectId": id})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid project ID accepted: %d", w.Code)
		}
	}
}

func TestOperationHistory(t *testing.T) {
	s := fixture(t, "exit 0\n")
	dir := t.TempDir()
	startOperation := func(operation, projectID string) run {
		t.Helper()
		w := request(t, s, "POST", "/api/runs", testToken, map[string]any{
			"directory": dir, "operation": operation, "projectId": projectID,
		})
		if w.Code != http.StatusAccepted {
			t.Fatalf("start %s: %d %s", operation, w.Code, w.Body.String())
		}
		var r run
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}

	first := startOperation("init", "project-one")
	first = waitStatus(t, s, first.ID, "succeeded")
	second := startOperation("init", "project-one")
	second = waitStatus(t, s, second.ID, "succeeded")
	other := startOperation("init", "project-two")
	other = waitStatus(t, s, other.ID, "succeeded")
	plan := startOperation("plan", "project-one")
	plan = waitStatus(t, s, plan.ID, "succeeded")
	if len(plan.Events) != 1 || plan.Events[0].Operation != "plan" || plan.Events[0].Status != "succeeded" {
		t.Fatalf("unexpected plan event: %+v", plan.Events)
	}
	if w := request(t, s, "POST", "/api/runs/"+plan.ID+"/approve", testToken, map[string]bool{"confirm": true}); w.Code != http.StatusConflict {
		t.Fatal("approval accepted before Terraform's prompt")
	}
	applying := startOperation("apply", "project-one")
	if applying.ID == plan.ID || len(applying.Events) != 1 || applying.Events[0].Status != "applying" {
		t.Fatalf("apply event not recorded when started: %+v", applying.Events)
	}
	if first.Number != 1 || second.Number != 2 || other.Number != 1 || plan.Number != 1 || applying.Number != 1 {
		t.Fatalf("unexpected per-project operation numbers: init=%d,%d other-init=%d plan=%d apply=%d",
			first.Number, second.Number, other.Number, plan.Number, applying.Number)
	}
	ids := make(map[string]bool)
	for _, r := range []run{first, second, other, plan, applying} {
		if ids[r.ID] {
			t.Fatalf("run ID %s reused across operation series", r.ID)
		}
		ids[r.ID] = true
	}
	applying = waitStatus(t, s, applying.ID, "succeeded")
	if len(applying.Events) != 1 || applying.Events[0].Operation != "apply" || applying.Events[0].Status != "succeeded" {
		t.Fatalf("unexpected completed events: %+v", applying.Events)
	}
	if strings.Contains(applying.Output, "$ terraform plan") || strings.Contains(applying.Output, "$ terraform init") {
		t.Fatal("apply automatically launched another command")
	}
	unchangedPlan := waitStatus(t, s, plan.ID, "succeeded")
	if unchangedPlan.Output != plan.Output || len(unchangedPlan.Events) != 1 {
		t.Fatal("apply changed the previous plan's output or history")
	}
	events := []runEvent{first.Events[0], second.Events[0], other.Events[0], plan.Events[0], applying.Events[0]}
	for i, event := range events {
		if event.Sequence != i+1 {
			t.Fatalf("event sequence: %+v", events)
		}
		started, err := time.Parse(time.RFC3339Nano, event.Started)
		if err != nil {
			t.Fatalf("invalid start time: %v", err)
		}
		finished, err := time.Parse(time.RFC3339Nano, event.Finished)
		if err != nil || finished.Before(started) {
			t.Fatalf("invalid finish time: %+v", event)
		}
	}
	if first.ProjectID != "project-one" || second.ProjectID != "project-one" || other.ProjectID != "project-two" || plan.ProjectID != "project-one" || applying.ProjectID != "project-one" {
		t.Fatal("project IDs not preserved in operation history")
	}
}

func TestRunNumbersSurviveHistoryEviction(t *testing.T) {
	s := fixture(t, "exit 0\n")
	dir := t.TempDir()
	for i := 1; i <= 22; i++ {
		r := startOperation(t, s, dir, "plan", nil)
		r = waitStatus(t, s, r.ID, "succeeded")
		if r.Number != i {
			t.Fatalf("plan number = %d, want %d", r.Number, i)
		}
	}
	w := request(t, s, "GET", "/api/runs", testToken, nil)
	var items []run
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 20 || items[0].Number != 3 || items[19].Number != 22 {
		t.Fatalf("retained runs were renumbered or not evicted: %+v", items)
	}
	apply := startOperation(t, s, dir, "apply", nil)
	waitStatus(t, s, apply.ID, "succeeded")
	if apply.Number != 1 || apply.ID == items[0].ID {
		t.Fatalf("apply numbering reused the plan series or ID: %+v", apply)
	}
	next := startOperation(t, s, dir, "plan", nil)
	waitStatus(t, s, next.ID, "succeeded")
	if next.Number != 23 {
		t.Fatalf("plan counter changed after another operation: %d", next.Number)
	}
}

func TestPlanApprovalAndEnvironment(t *testing.T) {
	s := fixture(t, `
test -z "${TFWRAP_TOKEN+x}"
test -z "${TFWRAP_AMBIENT_SECRET+x}"
test "$TF_INPUT" = 0
test "$TF_IN_AUTOMATION" = 1
test "$TF_VAR_message" = 'literal $(not-a-command)'
test "$SSH_AUTH_SOCK" = /test/agent.sock
case "$1" in
  init) exit 9 ;;
  plan) test "$#" = 3; test "$2" = -input=false; test "$3" = -parallelism=100; echo "$PRIVATE_CREDENTIAL"; echo preview ;;
  apply)
    test "$#" = 3; test "$2" = -input=true; test "$3" = -parallelism=100
    test "$PRIVATE_CREDENTIAL" = apply-secret-value
    echo "$PRIVATE_CREDENTIAL"
    echo fresh-plan
    printf "Only 'yes' will be accepted to approve.\n\n  Enter a value: "
    read -r answer
    test "$answer" = yes
    echo applied-fresh
    ;;
  *) exit 9 ;;
esac
`)
	t.Setenv("TFWRAP_TOKEN", testToken)
	t.Setenv("TFWRAP_AMBIENT_SECRET", "do-not-inherit")
	t.Setenv("SSH_AUTH_SOCK", "/test/agent.sock")
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)
	r := start(t, s, map[string]string{"PRIVATE_CREDENTIAL": "super-secret-value", "TF_VAR_message": "literal $(not-a-command)"})
	r = waitStatus(t, s, r.ID, "succeeded")
	if files, err := os.ReadDir(tempDir); err != nil || len(files) != 0 {
		t.Fatalf("plan created temporary files: %v, %v", files, err)
	}
	if !strings.Contains(r.Output, "preview") || strings.Contains(r.Output, "super-secret-value") || !strings.Contains(r.Output, "[redacted]") {
		t.Fatalf("unexpected plan output: %s", r.Output)
	}
	if strings.Contains(r.Output, "$ terraform apply") {
		t.Fatal("apply ran before approval")
	}
	if strings.Contains(r.Output, "$ terraform init") {
		t.Fatal("plan unexpectedly ran init")
	}
	plan := r
	r = startOperation(t, s, r.Directory, "apply", map[string]string{"PRIVATE_CREDENTIAL": "apply-secret-value", "TF_VAR_message": "literal $(not-a-command)"})
	r = waitStatus(t, s, r.ID, "awaiting_approval")
	if r.ID == plan.ID || !strings.Contains(r.Output, "fresh-plan") || strings.Contains(r.Output, "applied-fresh") ||
		strings.Contains(r.Output, "preview") || strings.Contains(r.Output, "apply-secret-value") ||
		!strings.Contains(r.Output, "[redacted]") {
		t.Fatalf("apply did not pause after its fresh plan: %s", r.Output)
	}
	if w := request(t, s, "POST", "/api/runs/"+r.ID+"/approve", testToken, map[string]bool{"confirm": false}); w.Code != 400 {
		t.Fatal("approval did not require explicit confirmation")
	}
	if w := request(t, s, "POST", "/api/runs/"+r.ID+"/approve", testToken, map[string]bool{"confirm": true}); w.Code != 202 {
		t.Fatalf("approval rejected: %s", w.Body.String())
	}
	r = waitStatus(t, s, r.ID, "succeeded")
	if files, err := os.ReadDir(tempDir); err != nil || len(files) != 0 {
		t.Fatalf("apply created temporary files: %v, %v", files, err)
	}
	if !strings.Contains(r.Output, "applied-fresh") {
		t.Fatal("fresh plan was not applied")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.runs {
		if len(item.env) != 0 || len(item.secrets) != 0 {
			t.Fatal("completed run retained environment or secrets")
		}
	}
}

func TestSinglePlanTarget(t *testing.T) {
	const address = `module.app["test space"].terraform_data.item[0]`
	s := fixture(t, `if [ "$#" = 3 ]; then
  echo '  # module.app["test space"].terraform_data.item[0] will be created'
  echo '  # terraform_data.other will be created'
  echo '  # terraform_data.hidden["[redacted]"] will be created'
else
  test "$#" = 4
  test "$1" = plan
  test "$3" = '-target=module.app["test space"].terraform_data.item[0]'
  test "$4" = -parallelism=25
  echo targeted
fi
`)
	dir := t.TempDir()
	plan := startOperation(t, s, dir, "plan", nil)
	waitStatus(t, s, plan.ID, "succeeded")
	target := planTarget{RunID: plan.ID, Resource: address}
	body := map[string]any{"directory": dir, "operation": "plan", "target": &target, "parallelism": 25}
	reject := func() {
		t.Helper()
		if w := request(t, s, "POST", "/api/runs", testToken, body); w.Code != 400 {
			t.Fatalf("unexpected target acceptance: %d %s", w.Code, w.Body.String())
		}
	}
	for _, operation := range []string{"apply", "init", "clear"} {
		rejectBody := map[string]any{"directory": dir, "operation": operation, "target": target}
		if w := request(t, s, "POST", "/api/runs", testToken, rejectBody); w.Code < 400 || w.Code >= 500 {
			t.Fatalf("target accepted for %s: %d", operation, w.Code)
		}
	}
	for _, invalid := range []string{"", "terraform_data.unknown", `terraform_data.hidden["[redacted]"]`} {
		target.Resource = invalid
		reject()
	}
	target.Resource = address
	body["directory"] = t.TempDir()
	reject()
	body["directory"] = dir
	body["projectId"] = "other"
	reject()
	delete(body, "projectId")
	w := request(t, s, "POST", "/api/runs", testToken, body)
	var r run
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &r) != nil || !r.Targeted {
		t.Fatalf("targeted plan: %d %s", w.Code, w.Body.String())
	}
	waitStatus(t, s, r.ID, "succeeded")
	full := startOperation(t, s, dir, "plan", nil)
	if got := waitStatus(t, s, full.ID, "succeeded"); got.Targeted || strings.Contains(got.Output, "-target=") {
		t.Fatal("target leaked into the next plan")
	}
}

func TestPlanApplyParallelism(t *testing.T) {
	for _, tc := range []struct {
		name   string
		value  any
		suffix string
	}{
		{"default", nil, " -parallelism=100"},
		{"custom", 25, " -parallelism=25"},
		{"minimum", 1, " -parallelism=1"},
		{"disabled", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t, `printf 'arguments: %s\n' "$*"`+"\n")
			body := map[string]any{"directory": t.TempDir(), "operation": "plan"}
			if tc.value != nil {
				body["parallelism"] = tc.value
			}
			w := request(t, s, "POST", "/api/runs", testToken, body)
			if w.Code != http.StatusAccepted {
				t.Fatalf("plan: %d %s", w.Code, w.Body.String())
			}
			var r run
			if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			r = waitStatus(t, s, r.ID, "succeeded")
			if !strings.Contains(r.Output, "arguments: plan -input=false"+tc.suffix+"\n") {
				t.Fatalf("unexpected plan arguments: %s", r.Output)
			}
			body["operation"] = "apply"
			w = request(t, s, "POST", "/api/runs", testToken, body)
			if w.Code != http.StatusAccepted {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
			if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			r = waitStatus(t, s, r.ID, "succeeded")
			if !strings.Contains(r.Output, "arguments: apply -input=true"+tc.suffix+"\n") {
				t.Fatalf("unexpected apply arguments: %s", r.Output)
			}
		})
	}
}

func TestApplyPromptAndDecisions(t *testing.T) {
	for _, action := range []string{"approve", "reject", "cancel"} {
		t.Run(action, func(t *testing.T) {
			s := fixture(t, `
if [ "$1" = apply ]; then
  echo fresh-plan
  printf "Only 'yes' will be accepted to approve.\n\n  Enter a value: "
  read -r answer
  if [ "$answer" = yes ]; then echo infrastructure-changed; else echo Apply-cancelled; exit 1; fi
fi
`)
			r := startOperation(t, s, t.TempDir(), "apply", nil)
			r = waitStatus(t, s, r.ID, "awaiting_approval")
			if strings.Contains(r.Output, "infrastructure-changed") || len(r.Events) != 1 || r.Events[0].Status != "awaiting_approval" {
				t.Fatalf("apply did not wait for approval: %+v", r)
			}
			if w := request(t, s, "POST", "/api/runs", testToken, map[string]string{"directory": t.TempDir()}); w.Code != http.StatusConflict {
				t.Fatal("another operation started while awaiting approval")
			}
			path := "/api/runs/" + r.ID + "/" + action
			if w := request(t, s, "POST", path, "", map[string]bool{"confirm": true}); w.Code != http.StatusUnauthorized {
				t.Fatal("unauthenticated decision accepted")
			}
			if w := request(t, s, "POST", path, testToken, map[string]bool{"confirm": true}); w.Code != http.StatusAccepted {
				t.Fatalf("decision: %d %s", w.Code, w.Body.String())
			}
			status := "cancelled"
			if action == "approve" {
				status = "succeeded"
			}
			r = waitStatus(t, s, r.ID, status)
			if strings.Contains(r.Output, "infrastructure-changed") != (action == "approve") || r.Events[0].Status != status {
				t.Fatalf("unexpected decision result: %+v", r)
			}
			if w := request(t, s, "POST", path, testToken, map[string]bool{"confirm": true}); w.Code != http.StatusConflict {
				t.Fatal("duplicate decision accepted")
			}
		})
	}
}

func TestColoredOutput(t *testing.T) {
	r := &run{Output: "\x1b[1;32m+ example\x1b[0m secret", secrets: []string{"secret"}}
	got := snapshot(r)
	if got.Output != "+ example [redacted]" || got.ANSIOutput != "\x1b[1;32m+ example\x1b[0m [redacted]" {
		t.Fatalf("unexpected output: %q, %q", got.Output, got.ANSIOutput)
	}
	r.Output = "sec\x1b[32mret\x1b[0m"
	got = snapshot(r)
	if got.Output != "[redacted]" || got.ANSIOutput != "" {
		t.Fatal("style change bypassed redaction")
	}
}

func TestApplyPromptChunks(t *testing.T) {
	s := fixture(t, "exit 0\n")
	r := &run{Status: "applying", approval: &applyApproval{}, Events: []runEvent{{Status: "applying"}}}
	writer := outputWriter{s, r}
	for _, chunk := range []string{"Enter a value: ", "\nOnly 'yes' will be ", "accepted to approve.\n\n  \x1b[", "1mEnter a val"} {
		if _, err := writer.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
		if r.Status != "applying" {
			t.Fatal("incomplete or unrelated prompt enabled approval")
		}
	}
	if _, err := writer.Write([]byte("ue:\x1b[0m ")); err != nil {
		t.Fatal(err)
	}
	if r.Status != "awaiting_approval" {
		t.Fatal("split Terraform approval prompt not recognized")
	}
}

func TestTerraformInteractiveApproval(t *testing.T) {
	if os.Getenv("TFWRAP_TEST_TERRAFORM") != "1" {
		t.Skip("set TFWRAP_TEST_TERRAFORM=1 to test local-only terraform_data with the installed Terraform")
	}
	binary, err := exec.LookPath("terraform")
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"approve", "reject"} {
		t.Run(action, func(t *testing.T) {
			s, err := newServer(testToken, binary)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.close)
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte("resource \"terraform_data\" \"example\" {\n  input = \"local-approval-test\"\n}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var r run
			for _, operation := range []string{"init", "plan", "apply"} {
				w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": dir, "operation": operation})
				if w.Code != http.StatusAccepted {
					t.Fatalf("%s: %d %s", operation, w.Code, w.Body.String())
				}
				if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
					t.Fatal(err)
				}
				status := "awaiting_approval"
				if operation != "apply" {
					status = "succeeded"
				}
				got := waitStatus(t, s, r.ID, status)
				if !strings.Contains(got.ANSIOutput, "\x1b[") || strings.Contains(got.Output, "\x1b[") {
					t.Fatalf("%s: expected colored and plain output", operation)
				}
			}
			r = waitStatus(t, s, r.ID, "awaiting_approval")
			if !strings.Contains(r.Output, "Plan: 1 to add") || strings.Contains(r.Output, "Creation complete") {
				t.Fatalf("real Terraform did not pause after planning: %s", r.Output)
			}
			if w := request(t, s, "POST", "/api/runs/"+r.ID+"/"+action, testToken, map[string]bool{"confirm": true}); w.Code != http.StatusAccepted {
				t.Fatalf("decision: %s", w.Body.String())
			}
			status := "cancelled"
			if action == "approve" {
				status = "succeeded"
			}
			r = waitStatus(t, s, r.ID, status)
			if strings.Contains(r.Output, "Apply complete! Resources: 1 added") != (action == "approve") {
				t.Fatalf("unexpected real Terraform result: %s", r.Output)
			}
		})
	}
}

func TestInvalidParallelism(t *testing.T) {
	s := fixture(t, "exit 0\n")
	for _, value := range []any{-1, 1.5, "25", true} {
		w := request(t, s, "POST", "/api/runs", testToken, map[string]any{
			"directory": t.TempDir(), "parallelism": value,
		})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid parallelism %v accepted: %d %s", value, w.Code, w.Body.String())
		}
	}
}

func TestSSHAgentEnvironmentOverride(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/test/ambient.sock")
	env, _, err := environment(map[string]string{"SSH_AUTH_SOCK": "/test/project.sock"})
	if err != nil {
		t.Fatal(err)
	}
	var sockets []string
	for _, value := range env {
		if strings.HasPrefix(value, "SSH_AUTH_SOCK=") {
			sockets = append(sockets, value)
		}
	}
	if len(sockets) != 1 || sockets[0] != "SSH_AUTH_SOCK=/test/project.sock" {
		t.Fatalf("unexpected SSH agent environment: %v", sockets)
	}
	if err := os.Unsetenv("SSH_AUTH_SOCK"); err != nil {
		t.Fatal(err)
	}
	env, _, err = environment(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range env {
		if strings.HasPrefix(value, "SSH_AUTH_SOCK=") {
			t.Fatalf("unset SSH agent was inherited: %s", value)
		}
	}
}

func TestInitUpgradeAndIsolation(t *testing.T) {
	s := fixture(t, `
case "$1" in
  init) printf 'init arguments: %s\n' "$*"; echo "$PRIVATE_CREDENTIAL" ;;
  *) exit 9 ;;
esac
`)
	dir := t.TempDir()
	for _, tc := range []struct {
		name        string
		upgrade     any
		wantUpgrade bool
	}{
		{"default", nil, true},
		{"enabled", true, true},
		{"disabled", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"directory": dir, "operation": "init", "projectId": "project", "env": map[string]string{"PRIVATE_CREDENTIAL": "init-secret"}}
			if tc.upgrade != nil {
				body["upgrade"] = tc.upgrade
			}
			w := request(t, s, "POST", "/api/runs", testToken, body)
			if w.Code != http.StatusAccepted {
				t.Fatalf("init: %d %s", w.Code, w.Body.String())
			}
			var r run
			if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			r = waitStatus(t, s, r.ID, "succeeded")
			if r.Operation != "init" || r.ProjectID != "project" || strings.Contains(r.Output, "-upgrade") != tc.wantUpgrade {
				t.Fatalf("unexpected init result: %+v", r)
			}
			if strings.Contains(r.Output, "init-secret") || !strings.Contains(r.Output, "[redacted]") || strings.Contains(r.Output, "$ terraform plan") {
				t.Fatalf("unexpected init output: %s", r.Output)
			}
			s.mu.Lock()
			item := s.runs[len(s.runs)-1]
			if len(item.env) != 0 || len(item.secrets) != 0 {
				s.mu.Unlock()
				t.Fatal("finished init retained credentials")
			}
			s.mu.Unlock()
		})
	}
	for _, body := range []map[string]any{
		{"directory": dir, "operation": "destroy"},
		{"directory": dir, "operation": "plan", "upgrade": true},
		{"directory": dir, "operation": "apply", "upgrade": true},
		{"directory": dir, "operation": "init", "parallelism": 25},
	} {
		if w := request(t, s, "POST", "/api/runs", testToken, body); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid operation accepted: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestInitCanBeCancelled(t *testing.T) {
	s := fixture(t, "echo initialized-started\nsleep 30\n")
	dir := t.TempDir()
	w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": dir, "operation": "init"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("init: %d %s", w.Code, w.Body.String())
	}
	var r run
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": dir, "operation": "plan"}); w.Code != http.StatusConflict {
		t.Fatal("plan started while init was running")
	}
	if w := request(t, s, "POST", "/api/runs/"+r.ID+"/cancel", testToken, map[string]bool{}); w.Code != http.StatusAccepted {
		t.Fatal("init cancellation rejected")
	}
	r = waitStatus(t, s, r.ID, "cancelled")
	if len(r.Events) != 1 || r.Events[0].Operation != "init" || r.Events[0].Status != "cancelled" || r.Events[0].Finished == "" {
		t.Fatalf("cancelled init history: %+v", r.Events)
	}
}

func TestInitFailure(t *testing.T) {
	s := fixture(t, "echo init-failed >&2\nexit 7\n")
	w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": t.TempDir(), "operation": "init"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("init: %d %s", w.Code, w.Body.String())
	}
	var r run
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	r = waitStatus(t, s, r.ID, "failed")
	if r.Error == "" || !strings.Contains(r.Output, "init-failed") {
		t.Fatalf("init failure not reported: %+v", r)
	}
	if len(r.Events) != 1 || r.Events[0].Status != "failed" {
		t.Fatalf("failed init history: %+v", r.Events)
	}
	retry := startOperation(t, s, r.Directory, "init", nil)
	retry = waitStatus(t, s, retry.ID, "failed")
	if r.Number != 1 || retry.Number != 2 {
		t.Fatalf("failed attempts did not count: first=%d retry=%d", r.Number, retry.Number)
	}
}

func TestLiveOutputConcurrencyAndCancellation(t *testing.T) {
	s := fixture(t, "echo \"$PRIVATE_CREDENTIAL\"\necho started\nsleep 30\n")
	r := start(t, s, map[string]string{"PRIVATE_CREDENTIAL": "live-secret"})
	deadline := time.Now().Add(3 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		w := request(t, s, "GET", "/api/runs", testToken, nil)
		if strings.Contains(w.Body.String(), "live-secret") {
			t.Fatal("secret exposed during execution")
		}
		if strings.Contains(w.Body.String(), "started") {
			found = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found {
		t.Fatal("output was not available while process was running")
	}
	if w := request(t, s, "POST", "/api/runs", testToken, map[string]string{"directory": t.TempDir()}); w.Code != 409 {
		t.Fatal("concurrent execution allowed")
	}
	if w := request(t, s, "POST", "/api/runs", testToken, map[string]string{"directory": t.TempDir(), "operation": "apply"}); w.Code != 409 {
		t.Fatal("apply started while plan was running")
	}
	if w := request(t, s, "POST", "/api/runs/"+r.ID+"/cancel", testToken, map[string]bool{}); w.Code != 202 {
		t.Fatal("cancel rejected")
	}
	waitStatus(t, s, r.ID, "cancelled")
}

func TestPlanFailureDoesNotBlockNewOperations(t *testing.T) {
	for i, script := range []string{
		"echo broken >&2\nexit 7\n",
		"if [ \"$1\" = plan ]; then echo bad-plan >&2; exit 8; fi\n",
	} {
		t.Run(script, func(t *testing.T) {
			s := fixture(t, script)
			r := start(t, s, nil)
			r = waitStatus(t, s, r.ID, "failed")
			if r.Error == "" {
				t.Fatal("failure not surfaced")
			}
			r = startOperation(t, s, r.Directory, "apply", nil)
			status := "succeeded"
			if i == 0 {
				status = "failed"
			}
			waitStatus(t, s, r.ID, status)
		})
	}
}

func TestReservedEnvironmentAndCompletedPlanCleanup(t *testing.T) {
	s := fixture(t, "exit 0\n")
	projectDir := t.TempDir()
	for _, key := range []string{"TFWRAP_TOKEN", "TF_INPUT", "TF_IN_AUTOMATION", "TF_CLI_ARGS", "TF_CLI_ARGS_apply", "BAD=KEY"} {
		w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": projectDir, "env": map[string]string{key: "value"}})
		if w.Code != 400 {
			t.Fatalf("reserved/invalid environment accepted: %s", key)
		}
	}
	r := start(t, s, map[string]string{"PRIVATE_CREDENTIAL": "plan-only-secret"})
	waitStatus(t, s, r.ID, "succeeded")
	w := request(t, s, "POST", "/api/runs/"+r.ID+"/cancel", testToken, map[string]bool{})
	if w.Code != http.StatusConflict {
		t.Fatal("completed plan was cancelled")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.runs[0].env) != 0 || len(s.runs[0].secrets) != 0 {
		t.Fatal("completed plan retained environment or secrets")
	}
}

func TestApplyFailureAndOutputLimit(t *testing.T) {
	s := fixture(t, `
if [ "$1" = apply ]; then echo apply-failed >&2; exit 6; fi
`)
	r := startOperation(t, s, t.TempDir(), "apply", nil)
	r = waitStatus(t, s, r.ID, "failed")
	if !strings.Contains(r.Output, "apply-failed") || r.Error == "" {
		t.Fatal("apply failure was not visible")
	}
	if len(r.Events) != 1 || r.Events[0].Operation != "apply" || r.Events[0].Status != "failed" {
		t.Fatalf("failed apply history: %+v", r.Events)
	}
	item := &run{}
	writer := outputWriter{s, item}
	data := bytes.Repeat([]byte("x"), 2*maxOutput)
	if n, err := writer.Write(data); n != len(data) || err != nil {
		t.Fatalf("output write: %d %v", n, err)
	}
	const marker = "[earlier output truncated]\n"
	if len(item.Output) != maxOutput+len(marker) || !strings.HasPrefix(item.Output, marker) {
		t.Fatal("output size limit or truncation notice not enforced")
	}
}

const summaryPlanScript = `
echo '  # aws_s3_bucket.a will be created'
echo '  + resource "aws_s3_bucket" "a" {'
echo '      + secret = "hunter2"'
echo '    }'
echo '  # aws_instance.b will be updated in-place'
echo '  ~ resource "aws_instance" "b" {'
echo '      ~ ami = "old" -> "new"'
echo '      + tags = {}'
echo '    }'
echo '  # module.m.aws_db_instance.c["x y"] must be replaced'
echo '-/+ resource "aws_db_instance" "c" {'
echo '      ~ engine = "1" -> "2" # forces replacement'
echo '    }'
echo '  # aws_sqs_queue.d will be destroyed'
echo '  - resource "aws_sqs_queue" "d" {'
echo '      - name = "d" -> null'
echo '    }'
echo 'Plan: 1 to add, 2 to change, 1 to destroy.'
`

func TestPlanSummaryWorksWithoutOllama(t *testing.T) {
	s := fixture(t, summaryPlanScript)
	r := startOperation(t, s, t.TempDir(), "plan", nil)
	waitStatus(t, s, r.ID, "succeeded")
	path := "/api/runs/" + r.ID + "/summary"
	w := request(t, s, "POST", path, testToken, map[string]any{})
	if w.Code != 200 {
		t.Fatalf("summary: %d %s", w.Code, w.Body.String())
	}
	var got planSummary
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []changeRow{
		{"aws_s3_bucket.a", "create", ""},
		{"aws_instance.b", "update", "ami, tags"},
		{`module.m.aws_db_instance.c["x y"]`, "replace", "engine (forces replacement)"},
		{"aws_sqs_queue.d", "destroy", ""},
	}
	if got.Totals != "Plan: 1 to add, 2 to change, 1 to destroy." || !slices.Equal(got.Changes, want) {
		t.Fatalf("summary: %+v", got)
	}
	if w := request(t, s, "GET", "/api/config", testToken, nil); strings.Contains(w.Body.String(), "explainModel") {
		t.Fatalf("config advertises explanations without Ollama: %s", w.Body.String())
	}
	if w := request(t, s, "POST", "/api/runs/missing/summary", testToken, map[string]any{}); w.Code != 404 {
		t.Fatalf("missing run: %d", w.Code)
	}
	init := startOperation(t, s, t.TempDir(), "init", nil)
	waitStatus(t, s, init.ID, "succeeded")
	if w := request(t, s, "POST", "/api/runs/"+init.ID+"/summary", testToken, map[string]any{}); w.Code != 400 {
		t.Fatalf("init summary: %d", w.Code)
	}
	if w := request(t, s, "POST", path, "", nil); w.Code != 401 {
		t.Fatalf("unauthenticated summary: %d", w.Code)
	}
	if w := request(t, s, "POST", "/api/runs/"+r.ID+"/explain", testToken, map[string]any{"resource": "aws_instance.b"}); w.Code != 404 {
		t.Fatalf("explain without Ollama: %d", w.Code)
	}
}

func TestExplainChange(t *testing.T) {
	var prompt, usedModel string
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || req.URL.Path != "/api/chat" {
			http.Error(w, "bad request", 400)
			return
		}
		prompt, usedModel = body.Messages[0].Content, body.Model
		_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"content": " Replaces the database. "}})
	}))
	defer ollama.Close()
	s := fixture(t, summaryPlanScript)
	s.ollamaURL, s.ollamaModel = ollama.URL, "test-model"
	if w := request(t, s, "GET", "/api/config", testToken, nil); !strings.Contains(w.Body.String(), "test-model") {
		t.Fatalf("config: %s", w.Body.String())
	}
	r := startOperation(t, s, t.TempDir(), "plan", nil)
	waitStatus(t, s, r.ID, "succeeded")
	path := "/api/runs/" + r.ID + "/explain"
	w := request(t, s, "POST", path, testToken, map[string]any{"resource": `module.m.aws_db_instance.c["x y"]`})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Replaces the database.") {
		t.Fatalf("explain: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(prompt, "forces replacement") || strings.Contains(prompt, "aws_sqs_queue") || strings.Contains(prompt, "aws_instance.b") || strings.Contains(prompt, "Plan:") {
		t.Fatalf("prompt should contain only the selected change: %q", prompt)
	}
	if usedModel != "test-model" {
		t.Fatalf("default model: %q", usedModel)
	}
	w = request(t, s, "POST", path, testToken, map[string]any{"resource": "aws_instance.b", "model": " other:1b "})
	if w.Code != 200 || usedModel != "other:1b" || !strings.Contains(w.Body.String(), `"model":"other:1b"`) {
		t.Fatalf("selected model: %d %q %s", w.Code, usedModel, w.Body.String())
	}
	for _, bad := range []string{strings.Repeat("m", 201), "bad\nname"} {
		if w := request(t, s, "POST", path, testToken, map[string]any{"resource": "aws_instance.b", "model": bad}); w.Code != 400 {
			t.Fatalf("accepted model %q: %d", bad, w.Code)
		}
	}
	// The last change must not include the totals line.
	if w := request(t, s, "POST", path, testToken, map[string]any{"resource": "aws_sqs_queue.d"}); w.Code != 200 || strings.Contains(prompt, "Plan:") {
		t.Fatalf("last change: %d %q", w.Code, prompt)
	}
	if w := request(t, s, "POST", path, testToken, map[string]any{"resource": "nope"}); w.Code != 404 {
		t.Fatalf("unknown resource: %d", w.Code)
	}
}

func TestExplainChangeReportsUnreachableOllama(t *testing.T) {
	s := fixture(t, summaryPlanScript)
	s.ollamaURL, s.ollamaModel = "http://127.0.0.1:1", "unused"
	r := startOperation(t, s, t.TempDir(), "plan", nil)
	waitStatus(t, s, r.ID, "succeeded")
	w := request(t, s, "POST", "/api/runs/"+r.ID+"/explain", testToken, map[string]any{"resource": "aws_instance.b"})
	if w.Code != 502 || !strings.Contains(w.Body.String(), "could not reach Ollama") {
		t.Fatalf("explain: %d %s", w.Code, w.Body.String())
	}
}

func TestParsePlanIgnoresNestedAndNonAttributeLines(t *testing.T) {
	rows := parsePlan(`  # aws_iam_policy.p will be updated in-place
  ~ resource "aws_iam_policy" "p" {
      ~ policy = jsonencode(
          ~ {
              + Statement = []
            }
        )
      ~ tags = {
          + "env" = "x"
          + owner = "me"
        }
    }

Plan: 0 to add, 1 to change, 0 to destroy.

Changes to Outputs:
  ~ out = "a" -> "b"
`)
	want := []changeRow{{"aws_iam_policy.p", "update", "policy, tags"}}
	if !slices.Equal(rows, want) {
		t.Fatalf("rows: %+v", rows)
	}
}

func TestClearProfile(t *testing.T) {
	s := fixture(t, "exit 1\n")
	dir := t.TempDir()
	s.profilesPath = filepath.Join(t.TempDir(), "env.json")
	writeProfile := func(setting string) {
		t.Helper()
		data := `{"test":{"directory":` + jsonString(dir) + `,"env":{"TEST_VALUE":"private-value"}` + setting + `}}`
		if err := os.WriteFile(s.profilesPath, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	body := map[string]any{"profile": "test", "operation": "clear", "confirm": true}
	check := func(input map[string]any, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := request(t, s, "POST", "/api/runs", testToken, input)
		if w.Code != want {
			t.Fatalf("expected %d, got %d: %s", want, w.Code, w.Body.String())
		}
		return w
	}
	check(map[string]any{"directory": dir, "operation": "clear", "confirm": true}, 403)
	writeProfile("")
	check(body, 403)
	writeProfile(`,"clear":true`)
	if w := request(t, s, "GET", "/api/profiles", testToken, nil); !strings.Contains(w.Body.String(), `"clear":true`) {
		t.Fatalf("clear unavailable: %s", w.Body.String())
	}
	writeProfile(`,"clear":false`)
	check(body, 403)
	writeProfile(`,"clear":true`)
	check(map[string]any{"profile": "test", "operation": "clear"}, 400)
	s.noApply = true
	check(body, 403)
	s.noApply = false
	script := `#!/bin/sh
set -eu
test -f ./clear.sh
echo "cleared $TEST_VALUE"
`
	if err := os.WriteFile(filepath.Join(dir, "clear.sh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var r run
	if err := json.Unmarshal(check(body, 202).Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	r = waitStatus(t, s, r.ID, "succeeded")
	if r.Operation != "clear" || !strings.Contains(r.Output, "cleared [redacted]") || strings.Contains(r.Output, "private-value") {
		t.Fatalf("unexpected clear run: %+v", r)
	}
}

func TestSharedProjects(t *testing.T) {
	s := fixture(t, "exit 1\n")
	s.projectsPath = filepath.Join(t.TempDir(), ".tf-runner", "projects.json")
	for _, method := range []string{"GET", "POST"} {
		if w := request(t, s, method, "/api/projects", "", nil); w.Code != 401 {
			t.Fatalf("unauthenticated %s: %d", method, w.Code)
		}
	}
	type response struct {
		Projects []project `json:"projects"`
		Revision string    `json:"revision"`
	}
	load := func(server *server) response {
		t.Helper()
		w := request(t, server, "GET", "/api/projects", testToken, nil)
		var data response
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Revision == "" {
			t.Fatalf("load projects: %d %s", w.Code, w.Body.String())
		}
		return data
	}
	data := load(s)
	if len(data.Projects) != 1 || data.Projects[0].Source != "manual" {
		t.Fatalf("fresh projects: %+v", data)
	}
	data.Projects[0].Name = "First"
	data.Projects[0].Directory = "/srv/test"
	data.Projects = append(data.Projects, project{ID: strings.Repeat("a", 32), Name: "Second", Source: "profile", Profile: "prod"})
	if w := request(t, s, "POST", "/api/projects", testToken, data); w.Code != 200 {
		t.Fatalf("save projects: %d %s", w.Code, w.Body.String())
	}
	if w := request(t, s, "POST", "/api/projects", testToken, data); w.Code != 409 {
		t.Fatalf("stale revision: %d", w.Code)
	}
	restarted := fixture(t, "exit 1\n")
	restarted.projectsPath = s.projectsPath
	got := load(restarted)
	if !slices.Equal(got.Projects, data.Projects) || got.Revision == data.Revision {
		t.Fatalf("projects after restart: %+v", got)
	}
	info, err := os.Stat(s.projectsPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("project file permissions: %v %v", info, err)
	}
	got.Projects = got.Projects[1:]
	if w := request(t, restarted, "POST", "/api/projects", testToken, got); w.Code != 200 || !slices.Equal(load(s).Projects, got.Projects) {
		t.Fatalf("remove project: %d %s", w.Code, w.Body.String())
	}
}

func TestConnectWithEmptyProjectsFile(t *testing.T) {
	s := fixture(t, "exit 1\n")
	s.projectsPath = filepath.Join(t.TempDir(), "projects.json")
	for _, contents := range []string{"", " \n\t"} {
		if err := os.WriteFile(s.projectsPath, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		w := request(t, s, "GET", "/api/projects", testToken, nil)
		var got projectFile
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Projects) != 1 {
			t.Fatalf("load empty projects: %d %s", w.Code, w.Body.String())
		}
		again := request(t, s, "GET", "/api/projects", testToken, nil)
		if again.Body.String() != w.Body.String() {
			t.Fatal("initialized project did not persist")
		}
	}
}

func TestInvalidProjectsDoNotOverwriteFile(t *testing.T) {
	s := fixture(t, "exit 1\n")
	s.projectsPath = filepath.Join(t.TempDir(), "projects.json")
	data, err := readProjects(s.projectsPath)
	if err != nil {
		t.Fatal(err)
	}
	p := data.Projects[0]
	for _, projects := range []any{
		[]project{}, []project{p, p},
		[]project{{ID: p.ID, Source: "profile", Directory: "/unexpected"}},
		[]map[string]any{{"id": p.ID, "source": "manual", "env": map[string]string{"KEY": "private"}}},
	} {
		body := map[string]any{"revision": data.revision(), "projects": projects}
		if w := request(t, s, "POST", "/api/projects", testToken, body); w.Code != 400 {
			t.Fatalf("invalid projects: %d %s", w.Code, w.Body.String())
		}
	}
	if got, err := readProjects(s.projectsPath); err != nil || !slices.Equal(got.Projects, data.Projects) {
		t.Fatalf("file changed: %+v %v", got, err)
	}
	if err := os.WriteFile(s.projectsPath, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "GET", "/api/projects", testToken, nil); w.Code != 500 {
		t.Fatalf("broken file not reported: %d", w.Code)
	}
	if raw, err := os.ReadFile(s.projectsPath); err != nil || string(raw) != "{" {
		t.Fatalf("broken file overwritten: %s %v", raw, err)
	}
}

func TestEnvironmentProfiles(t *testing.T) {
	s := fixture(t, "echo \"value=$MYVAR\"\n")
	dir := t.TempDir()
	s.profilesPath = filepath.Join(t.TempDir(), "env.json")
	if w := request(t, s, "GET", "/api/profiles", testToken, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"profiles":[]`) {
		t.Fatalf("missing file: %d %s", w.Code, w.Body.String())
	}
	file := `{"prod":{"directory":` + jsonString(dir) + `,"env":{"MYVAR":"sekret-value-123","A":"other-value-xyz"}},"empty":{"directory":""}}`
	if err := os.WriteFile(s.profilesPath, []byte(file), 0600); err != nil {
		t.Fatal(err)
	}
	w := request(t, s, "GET", "/api/profiles", testToken, nil)
	if strings.Contains(w.Body.String(), "sekret") || !strings.Contains(w.Body.String(), `"envKeys":["A","MYVAR"]`) {
		t.Fatalf("profile list: %s", w.Body.String())
	}
	w = request(t, s, "POST", "/api/runs", testToken, map[string]any{"profile": "prod", "operation": "plan"})
	if w.Code != 202 {
		t.Fatalf("profile run: %d %s", w.Code, w.Body.String())
	}
	var r run
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	r = waitStatus(t, s, r.ID, "succeeded")
	resolved, _ := filepath.EvalSymlinks(dir)
	if r.Directory != resolved || strings.Contains(r.Output, "sekret") || !strings.Contains(r.Output, "value=[redacted]") {
		t.Fatalf("profile run: %+v", r)
	}
	for name, body := range map[string]map[string]any{
		"unknown":  {"profile": "nope"},
		"no dir":   {"profile": "empty"},
		"combined": {"profile": "prod", "directory": dir},
		"env":      {"profile": "prod", "env": map[string]string{"X": "y"}},
	} {
		if w := request(t, s, "POST", "/api/runs", testToken, body); w.Code != 400 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if err := os.WriteFile(s.profilesPath, []byte(`{"prod":{"dir":"x"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, "GET", "/api/profiles", testToken, nil); !strings.Contains(w.Body.String(), `"error"`) {
		t.Fatalf("invalid file not reported: %s", w.Body.String())
	}
}

func jsonString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func TestNoApplyFlagBlocksApply(t *testing.T) {
	s := fixture(t, "echo ran-$1\n")
	s.noApply = true
	dir := t.TempDir()
	if w := request(t, s, "GET", "/api/config", testToken, nil); !strings.Contains(w.Body.String(), `"applyDisabled":"true"`) {
		t.Fatalf("config: %s", w.Body.String())
	}
	w := request(t, s, "POST", "/api/runs", testToken, map[string]any{"directory": dir, "operation": "apply"})
	if w.Code != 403 || !strings.Contains(w.Body.String(), "-no-apply") {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	s.mu.Lock()
	started := len(s.runs)
	s.mu.Unlock()
	if started != 0 {
		t.Fatal("a blocked apply must not start a run")
	}
	for _, operation := range []string{"init", "plan"} {
		r := startOperation(t, s, dir, operation, nil)
		waitStatus(t, s, r.ID, "succeeded")
	}
	s.noApply = false
	if w := request(t, s, "GET", "/api/config", testToken, nil); strings.Contains(w.Body.String(), "applyDisabled") {
		t.Fatalf("config without flag: %s", w.Body.String())
	}
}
