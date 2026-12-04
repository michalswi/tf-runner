package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	defaultOllamaModel = "qwen3.5:0.8b"
	maxSummaryInput    = 6000
	maxDetailNames     = 8
	summaryTimeout     = 2 * time.Minute
)

var (
	changeHeader = regexp.MustCompile(`^\s*# (.+?) (?:will be|must be|is tainted, so must be) (.+?):?\s*$`)
	planTotals   = regexp.MustCompile(`(?m)^Plan: .*$`)
)

type changeRow struct {
	Resource string `json:"resource"`
	Action   string `json:"action"`
	Details  string `json:"details"`
}

type planSummary struct {
	Totals  string      `json:"totals,omitempty"`
	Changes []changeRow `json:"changes"`
}

// Small models follow instructions placed in the user message far better than a system prompt,
// and they judge risk unreliably, so the model is only asked to describe the change.
const explainPrompt = "Explain in one or two plain sentences what this Terraform plan change does. Do not speculate.\n\n"

func planAction(text string) string {
	for prefix, action := range map[string]string{"created": "create", "destroyed": "destroy", "replaced": "replace", "updated": "update", "read": "read"} {
		if strings.HasPrefix(text, prefix) {
			return action
		}
	}
	return text
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// attributeName returns the attribute or block name of a plan diff line such
// as "~ instance_type = ..." and the line's indentation.
func attributeName(line string) (string, int, bool) {
	trimmed := strings.TrimLeft(line, " ")
	for _, prefix := range []string{"-/+ ", "+/- ", "~ ", "+ ", "- "} {
		if rest, ok := strings.CutPrefix(trimmed, prefix); ok {
			name, _, _ := strings.Cut(rest, " ")
			return name, len(line) - len(trimmed), identifier.MatchString(name) && name != "resource" && name != "data"
		}
	}
	return "", 0, false
}

// parsePlan extracts every resource change deterministically so that no
// resource can be dropped or misnamed by the model.
func parsePlan(output string) []changeRow {
	var rows []changeRow
	type attribute struct {
		name   string
		indent int
	}
	var attributes []attribute
	forcing := map[string]bool{}
	open := false
	flush := func() {
		if !open {
			return
		}
		open = false
		last := &rows[len(rows)-1]
		if last.Action != "update" && last.Action != "replace" {
			return
		}
		// Nested block attributes are indented deeper than the resource's own.
		shallowest := 0
		for i, attr := range attributes {
			if i == 0 || attr.indent < shallowest {
				shallowest = attr.indent
			}
		}
		var names []string
		for _, attr := range attributes {
			if attr.indent == shallowest && !slices.Contains(names, attr.name) {
				names = append(names, attr.name)
			}
		}
		parts := make([]string, 0, len(names))
		for i, name := range names {
			if i == maxDetailNames {
				parts = append(parts, fmt.Sprintf("+%d more", len(names)-maxDetailNames))
				break
			}
			if forcing[name] {
				name += " (forces replacement)"
			}
			parts = append(parts, name)
		}
		last.Details = strings.Join(parts, ", ")
	}
	for _, line := range strings.Split(output, "\n") {
		if match := changeHeader.FindStringSubmatch(line); match != nil {
			flush()
			rows = append(rows, changeRow{Resource: match[1], Action: planAction(match[2])})
			attributes, forcing, open = nil, map[string]bool{}, true
			continue
		}
		if strings.HasPrefix(line, "Plan: ") {
			flush()
			continue
		}
		if name, indent, ok := attributeName(line); ok && open {
			attributes = append(attributes, attribute{name, indent})
			if strings.Contains(line, "# forces replacement") {
				forcing[name] = true
			}
		}
	}
	flush()
	return rows
}

// resourceBlock returns the plan text of one resource change, from its header to the next one.
func resourceBlock(output, resource string) (string, bool) {
	var block strings.Builder
	inside := false
	for _, line := range strings.Split(output, "\n") {
		match := changeHeader.FindStringSubmatch(line)
		if match != nil && inside || strings.HasPrefix(line, "Plan: ") {
			break
		}
		if match != nil && match[1] == resource {
			inside = true
		}
		if inside {
			block.WriteString(line + "\n")
			if block.Len() > maxSummaryInput {
				block.WriteString("(truncated)\n")
				break
			}
		}
	}
	return block.String(), inside
}

func (s *server) explain(ctx context.Context, model, block string) (string, error) {
	request, err := json.Marshal(map[string]any{
		"model":   model,
		"stream":  false,
		"options": map[string]any{"temperature": 0, "num_ctx": 8192},
		"messages": []map[string]string{
			{"role": "user", "content": explainPrompt + block},
		},
	})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, summaryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.ollamaURL+"/api/chat", bytes.NewReader(request))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach Ollama: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read Ollama response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Ollama returned %d: %.200s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var reply struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return "", fmt.Errorf("decode Ollama response: %w", err)
	}
	content := strings.TrimSpace(reply.Message.Content)
	if content == "" {
		return "", errors.New("the model returned an empty response")
	}
	return content, nil
}

func summarize(output string) *planSummary {
	result := &planSummary{Totals: planTotals.FindString(output), Changes: parsePlan(output)}
	if result.Changes == nil {
		result.Changes = []changeRow{}
	}
	return result
}

func ollamaEndpoint(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("TFWRAP_OLLAMA_URL must be an http(s) URL such as http://localhost:11434")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// runOutput returns the redacted output of a plan or apply run, or writes an error response.
func (s *server) runOutput(w http.ResponseWriter, id string) (string, bool) {
	s.mu.Lock()
	var output string
	found, supported := false, false
	for _, item := range s.runs {
		if item.ID == id {
			found = true
			supported = item.Operation == "plan" || item.Operation == "apply"
			output = snapshot(item).Output
		}
	}
	s.mu.Unlock()
	switch {
	case !found:
		apiError(w, 404, "run not found")
	case !supported:
		apiError(w, 400, "only plan and apply output can be summarized")
	default:
		return output, true
	}
	return "", false
}

func (s *server) summary(w http.ResponseWriter, req *http.Request) {
	if output, ok := s.runOutput(w, req.PathValue("id")); ok {
		sendJSON(w, 200, summarize(output))
	}
}

func (s *server) explainChange(w http.ResponseWriter, req *http.Request) {
	if s.ollamaURL == "" {
		apiError(w, 404, "AI explanations are not enabled; set TFWRAP_OLLAMA_URL")
		return
	}
	var input struct {
		Resource string `json:"resource"`
		Model    string `json:"model"`
	}
	if !decode(w, req, &input) {
		return
	}
	model := strings.TrimSpace(input.Model)
	if model == "" {
		model = s.ollamaModel
	}
	if len(model) > 200 || strings.ContainsFunc(model, unicode.IsControl) {
		apiError(w, 400, "invalid model name")
		return
	}
	output, ok := s.runOutput(w, req.PathValue("id"))
	if !ok {
		return
	}
	block, found := resourceBlock(output, input.Resource)
	if !found {
		apiError(w, 404, "resource change not found in this run's output")
		return
	}
	// The model can take longer than the server's default write timeout.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(summaryTimeout + 10*time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		apiError(w, 500, err.Error())
		return
	}
	text, err := s.explain(req.Context(), model, block)
	if err != nil {
		apiError(w, 502, err.Error())
		return
	}
	sendJSON(w, 200, map[string]string{"model": model, "explanation": text})
}
