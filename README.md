# Terraform Runner

A single Go binary with an embedded browser UI for a trusted team. Point it at
Terraform code, supply environment variables, watch live output, then explicitly
approve an apply. No frontend build or database is required.

## Run locally

Install Go 1.26+ and Terraform on PATH. Then:

```sh
export TFWRAP_TOKEN="$(openssl rand -hex 32)"
printf '%s\n' "$TFWRAP_TOKEN"
go run .
```

- `TFWRAP_TOKEN` (required): shared access token (at least 32 characters). Copy
  the value printed above into the UI's **Connect → Access token** field, then
  click **Connect**. Keep the token and terminal output private.

Open http://localhost:8080 to connect. `TFWRAP_ADDR` defaults to
`127.0.0.1:8080`; set it to
`0.0.0.0:8080` only behind a trusted HTTPS reverse proxy/firewall.

1. Add a project tab and enter its name and the absolute path to its existing
   directory on the server. Browser-local paths are not uploaded.
2. Enter each environment variable's key and literal value in separate fields,
   for example `TF_VAR_region` and `eu-west-1`. Add or remove rows as needed.
   Do not add shell quotes or `export`.
3. Run **Init** when needed. The `-upgrade` option is enabled by default; clear
   the checkbox to initialize without upgrading providers and modules. Init,
   Plan, and Apply are independent commands; none automatically runs another.
   Terraform checks whether the directory needs initialization, including
   initialization done outside the app.
4. Run **Plan** for an optional preview. Plan and Apply use
   `-parallelism=100` by default.
   Change the Parallelism field to any positive whole number, or uncheck the
   parallelism option before planning to omit the flag and use
   Terraform's default. Each new operation uses the current project directory,
   environment values, and applicable options, regardless of the selected
   history entry. Output refreshes every 750 ms.
5. Run **Apply** with or without a previous Plan. It starts a separate run with
   its own output and generates its own plan without applying it automatically.
   When Terraform asks for approval, review the
   actual plan in the output and use the inline **Approve** or **Reject**
   buttons. They send `yes` or `no` to that same waiting Terraform process.
   The fresh plan may differ from the earlier preview. If there are no changes,
   Terraform finishes without requesting approval.
6. **Cancel** stops a running process, including one waiting for approval.
   Cancellation cannot undo infrastructure changes; check state before retrying.

Select output text to copy it, or use **Copy output**. Live output pauses while
text is selected and resumes when the selection is cleared. Clipboard access
requires browser support; output can contain sensitive information.
Use **Expand** beside the output controls to open the selected Init, Plan, or
Apply output in a resizable dialog. Drag its bottom-right corner to resize it;
press **Esc** or **Close** to return to the inline view. Output stays live, and
copy, cancellation, and apply approval controls remain available. Closing the
dialog does not stop the run.
Use **History** to see timestamped Init, Plan, and Apply events for the
selected project and select an event to view its run output. Init, Plan, and
Apply each have their own run ID, timestamps, status, and output. Selecting an
old run does not reuse its settings for new operations.
Visible labels use separate counters per project and operation: **Init #1**,
**Plan #1**, **Apply #1**, then **Plan #2**, etc. Failed and cancelled runs also
count. Numbers do not change when older runs are evicted; counters reset on
server restart. Internal run IDs remain globally unique within that server
process for selecting runs and sending actions.
History covers only operations started through the app;
external Terraform commands are not tracked.

There is no destroy button or destroy flag. A normal plan can nevertheless
include deletions; review it carefully before applying.
The app does not save a Terraform plan file. Terraform and its providers may
still write state, caches, or other files.

Project names, directories, and environment values are saved per project in
the current browser's local storage and persist across sessions. Values,
including credentials, are stored without application encryption and may be
readable by anyone with access to the browser profile. Clearing browser site
data removes them. Values previously held only in page memory must be re-entered
after upgrading and reloading the app. If another browser tab changes projects,
copy any unsaved edits and reload before continuing.
Select a project to rename it in the Projects section (up to 100 characters).
If a previously saved directory is relative, update it to an absolute path.
Runs are shown per project, with **Show all shared runs** available for runs
from other browsers or projects (including removed projects). Removing a project
does not cancel its runs. Tabs are organizational, not an access boundary.

Except for apply approval, supply all required inputs through environment
variables (including `TF_VAR_*`) or existing Terraform configuration. Server
ambient cloud environment credentials and the access token are not inherited.
PATH, HOME, temporary-directory, locale, certificate settings, and
`SSH_AUTH_SOCK` (when set) are inherited; a project environment value overrides
an inherited value. Credentials stored in files under HOME may still be
discovered by providers.
`TF_INPUT`, `TF_IN_AUTOMATION`, `TFWRAP_TOKEN`, and `TF_CLI_ARGS*` cannot be supplied
by users. Interactive backend/provider prompts and arbitrary CLI flags are not
supported. Apply enables Terraform input solely to answer its standard approval
prompt; it never uses `-auto-approve`. If Terraform waits at another prompt,
cancel the run and supply the missing configuration before retrying. While
waiting for approval, it keeps the app's operation slot and may hold the
Terraform state lock. The one-hour operation timeout still applies.

For private SSH module sources, start the app from an environment with an
accessible SSH agent socket and an agent identity authorized for the repository.
Use `ssh-add -l` in that environment to check which identities are loaded.
The app and its Terraform processes must also be able to verify the SSH host key.
All app operators and Terraform code can use the forwarded agent; only grant
access to trusted users and projects.

## Docker

```sh
docker build -t tf-wrapper .
docker run --rm --init \
  -p 127.0.0.1:8080:8080 \
  -e TFWRAP_TOKEN \
  --mount type=bind,src=/absolute/path/to/project,dst=/workspace/project \
  tf-wrapper
```

Enter `/workspace/project` as the project's directory in the UI. To use
additional projects, mount each host directory at a distinct container path
and enter that container path in its project tab.
SSH agent access in Docker additionally requires a host agent socket exposed
inside the container, `SSH_AUTH_SOCK` set to its container path, and socket
permissions allowing UID 10001 access. Socket mounting support varies by host.

The image includes Terraform and runs as UID/GID 10001. The mounted code must be
writable by that user for `.terraform`, the lockfile and any local state. Use a
remote state backend for real team workflows. Review the pinned image versions
in the Dockerfile for your Terraform/provider requirements before deployment.
For remote access put an authenticated network boundary and an HTTPS reverse
proxy in front of the app; do not expose plaintext HTTP directly to the internet.

## Limits and trust model

- Shared-token authentication, not individual accounts: every token holder can
  view, approve, or cancel every run. This is only for mutually trusted operators.
- One operation runs at a time across the app; Terraform backend locks remain
  enabled. Other tools or instances are not coordinated by this app.
- Any existing absolute directory accessible to the server can be selected,
  including through symlinks. This is **not a sandbox**: Terraform configuration,
  providers, provisioners and supplied environment variables can execute code
  or access resources with the server's privileges. Restrict who can access the
  app and edit project code.
- Run history and credentials passed to runs stay in server process memory.
  Project environment values, including credentials, also persist in browser
  local storage without application encryption. Each run's environment and
  redaction values are released when it finishes. There is no user DB.
  Run metadata/output is shared with all token holders.
- All supplied environment values (including non-secret `TF_VAR_*` values) are
  redacted by exact string matching in API output, including while running.
  Plan structure remains visible, but matching values are masked.
  This is best effort, **not a guarantee**:
  partial output, encoded/transformed values and secrets from other sources can
  still appear. Never feed logs to an external AI model without a separate
  explicit data-sharing decision and suitable redaction controls.
- The last 20 runs are retained, with roughly 1 MiB of output per run. Older
  history is evicted when starting new runs. History
  is held in server memory and is lost on restart.
- Operations have a one-hour timeout. No destroy operation is exposed.
- PostgreSQL-backed users, per-user isolation, durable audit/history, secret
  management and optional AI-assisted plan explanation are future work.

## Validate

```sh
go test -race ./...
go vet ./...
go build ./...
```

Tests use fake Terraform processes, not cloud infrastructure. To additionally
verify approval and rejection with an installed Terraform 1.4+, run
`TFWRAP_TEST_TERRAFORM=1 go test -run TestTerraformInteractiveApproval -v`.
This optional test uses only the built-in `terraform_data` resource and local
state in temporary directories, without external providers or cloud resources.
The executable process-group handling targets macOS/Linux (including Docker).
