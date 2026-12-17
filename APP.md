# Terraform Runner: LLM context

You are assisting with Terraform Runner, a small web application for running
Terraform from a browser. Use the context below to understand its purpose and
design. Consult the [README](README.md) for configuration, usage, deployment,
and validation instructions. If documentation and code disagree, follow the
code and point out the discrepancy.

## Purpose and workflow

The application lets a mutually trusted team select a server-side Terraform
project, provide inputs, and run init, plan, or apply independently.
Plan is an optional preview, not a prerequisite for Apply. Init is never run
automatically; Terraform checks initialization of the directory, including
initialization done outside the app. Init upgrades providers and modules by
default; the operator can turn the upgrade option off.
Each command starts its own run and output using the current project settings,
not the selected history entry's settings. Apply generates its own plan, which
may differ from an earlier preview. When Terraform requests
approval, inline Approve / Reject buttons send yes / no to the same waiting
process. No plan file or auto-approval is used. Users can also cancel a running
operation.

## Architecture

- A Go server embeds a browser UI and exposes a JSON API. Terraform runs as a
  separate process; the UI polls the API for run status and output. The UI
  renders optional redacted `ansiOutput` as styled text nodes. Keep `output`,
  approval detection, summaries, explanations, and clipboard text free of ANSI styles.
- Authenticated `GET /api/projects` and `POST /api/projects` load and save
  `~/.tf-runner/projects.json` (`projects.go`). All browsers share ordered
  project IDs, names, sources and manual directories or profile references.
  Writes check the revision and replace the file atomically. Start fresh with
  one blank project; never import the old browser project list. Selected tab
  and manual environment rows stay browser-local. Never include env rows or
  credentials in project saves. Tabs are not an access boundary.
- Project history lists timestamped Init, Plan, Apply, and Clear events started by the
  app. It does not track external Terraform commands and is lost on restart.
- Display numbers count each operation separately per project (Init #1, Plan #1,
  Apply #1). They survive history eviction but reset on server restart. Internal
  run IDs stay unique across projects and operations within the server process.
- Init runs progress from initializing to succeeded; Plan runs from planning
  to succeeded. Separate Apply runs progress from applying to awaiting_approval
  (when changes are proposed), then applying and succeeded. Rejection cancels
  the apply. Operations can also fail or be cancelled. Waiting for approval
  occupies the single operation slot.
- Projects can alternatively use a named profile (directory plus env vars) from
  `~/.tf-runner/env.json` (`profiles.go`), chosen per project tab. The server
  reads it for each run and only lists profile names, directories, Clear availability, and variable
  names to the browser, never values. Profile values go through the same
  reserved-variable checks and redaction as browser-supplied ones.
- Only Plan summaries for the current project allow targeting one resource.
  `POST /api/runs` accepts `target: {runId, resource}` for Plan only. Validate
  the exact unredacted address against that project's Plan and directory.
  Never carry a target into a subsequent run, especially Apply.
- Clear requires a JSON profile with `clear: true` and explicit confirmation.
  It runs `./clear.sh` in the profile directory using the same single operation
  slot, output handling and cancellation as Terraform.
- Summarize output (`summary.go`) is available for Plan and Apply runs via
  `POST /api/runs/{id}/summary`. The server parses the redacted output into a
  numbered table of resources, actions, and changed attributes, with no LLM. The
  UI shows it in a popup with action filtering, sorting, and a check of the
  table's counts against Terraform's `Plan:` line.
- Optional per-row explanations are enabled by `TFWRAP_OLLAMA_URL` (model from
  `TFWRAP_OLLAMA_MODEL` as the default). `POST /api/runs/{id}/explain` takes a resource address
  and an optional model name (chosen in the UI, falling back to the server default),
  extracts only that change's redacted plan text, and asks Ollama for a short
  explanation. The endpoint returns 404 when Ollama is not configured, and the
  UI only shows Explain buttons when `/api/config` reports an `explainModel`.
- Server run history and credentials are held in memory; per-project browser
  environment values, including credentials, persist in local storage without
  application encryption. Run environments are released on completion.
  The app does not save plan files.
- The application has no user accounts or per-user isolation. Its shared
  authentication model gives each token holder access to all runs. The browser
  stores only a per-server session credential in `sessionStorage` for reloads,
  not the access token. Restarting the server invalidates the session.

## Constraints for changes

- Preserve explicit approval at Terraform's own prompt, after its fresh plan
  is visible. Do not send yes before that prompt, add auto-approval, or introduce
  a destroy operation without an explicit request.
- Preserve API authentication, absolute existing project directory validation,
  restricted process environment, and best-effort output redaction. There is no
  common directory boundary: token holders can select any server-accessible
  directory. These controls do not make
  Terraform execution a sandbox: providers and configurations can execute code
  with the server's privileges.
- Terraform inherits the server's SSH agent socket when available, unless a
  project overrides it. App operators and Terraform code can use that agent.
- Treat Terraform state, credentials, and output as potentially sensitive. Redaction
  is not guaranteed; do not send output to an external service without an
  explicit data-sharing decision and suitable safeguards. The optional per-row
  AI explanation (`TFWRAP_OLLAMA_URL`, disabled by default) is the one exception:
  it sends one change's redacted plan text to the operator-configured Ollama
  server only when a user requests it.
- The `-no-apply` command-line flag makes the server reject every Apply and Clear request
  with 403 (`startRun`) and report `applyDisabled` in `/api/config` so the UI
  disables both. It must stay startup-only: do not add an API, UI, profile, or
  environment-variable way to turn it off.
- Keep the single-binary, embedded-UI design unless a change is requested.
  Update relevant documentation and tests when behavior changes.
- Never send profile or environment values to the browser or to the LLM; only
  names and redacted plan text may leave the server's control, and only through
  the explicit summary request.
