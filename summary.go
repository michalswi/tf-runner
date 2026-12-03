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
)

const (
	defaultOllamaModel = "hf.co/LiquidAI/LFM2.5-230M-GGUF:F16"
	maxSummaryInput    = 8000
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
	Model   string      `json:"model"`
	Totals  string      `json:"totals,omitempty"`
	Summary string      `json:"summary,omitempty"`
	Warning string      `json:"warning,omitempty"`
	Changes []changeRow `json:"changes"`
}

const summaryPrompt = `You are given the resource changes of a Terraform plan, one per line as "action address".
Write one or two plain sentences describing the overall impact and anything risky, such as destroyed or replaced resources.
Mention only resources that appear in the list. Do not use lists, tables or markdown.`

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

func (s *server) describe(ctx context.Context, rows []changeRow, totals string) (string, error) {
	var list strings.Builder
	for _, row := range rows {
		line := row.Action + " " + row.Resource + "\n"
		if list.Len()+len(line) > maxSummaryInput {
			list.WriteString("(more changes omitted)\n")
			break
		}
		list.WriteString(line)
	}
	if totals != "" {
		list.WriteString(totals + "\n")
	}
	request, err := json.Marshal(map[string]any{
		"model":   s.ollamaModel,
		"stream":  false,
		"options": map[string]any{"temperature": 0, "num_ctx": 8192},
		"messages": []map[string]string{
			{"role": "system", "content": summaryPrompt},
			{"role": "user", "content": list.String()},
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

func (s *server) summarize(ctx context.Context, output string) *planSummary {
	rows := parsePlan(output)
	result := &planSummary{Model: s.ollamaModel, Totals: planTotals.FindString(output), Changes: rows}
	if result.Changes == nil {
		result.Changes = []changeRow{}
	}
	if len(rows) == 0 {
		result.Summary = "No resource changes were found in this output."
		return result
	}
	summary, err := s.describe(ctx, rows, result.Totals)
	if err != nil {
		result.Warning = err.Error()
	}
	result.Summary = summary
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

func (s *server) summary(w http.ResponseWriter, req *http.Request) {
	if s.ollamaURL == "" {
		apiError(w, 404, "plan summaries are not enabled; set TFWRAP_OLLAMA_URL")
		return
	}
	s.mu.Lock()
	var output string
	found, supported := false, false
	for _, item := range s.runs {
		if item.ID == req.PathValue("id") {
			found = true
			supported = item.Operation == "plan" || item.Operation == "apply"
			output = snapshot(item).Output
		}
	}
	s.mu.Unlock()
	switch {
	case !found:
		apiError(w, 404, "run not found")
		return
	case !supported:
		apiError(w, 400, "only plan and apply output can be summarized")
		return
	}
	// The model can take longer than the server's default write timeout.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(summaryTimeout + 10*time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		apiError(w, 500, err.Error())
		return
	}
	sendJSON(w, 200, s.summarize(req.Context(), output))
}
