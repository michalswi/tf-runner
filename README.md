<div align="center">

<img src="./img/tf-r.png" alt="logo" width="80">

# Terraform Runner

[![stars](https://img.shields.io/github/stars/michalswi/tf-runner?style=for-the-badge&color=353535)](https://github.com/michalswi/tf-runner)
[![forks](https://img.shields.io/github/forks/michalswi/tf-runner?style=for-the-badge&color=353535)](https://github.com/michalswi/tf-runner/fork)
[![releases](https://img.shields.io/github/v/release/michalswi/tf-runner?style=for-the-badge&color=353535)](https://github.com/michalswi/tf-runner/releases)

**Init. Plan. Apply — only when you say so.**

One Go binary, one browser UI. Point it at your Terraform, watch the output live,
and approve every apply by hand. No frontend build, no database.

</div>

## \# todo

app is not yet fully functional but it works

## \# quick start

You need Go 1.26+ and Terraform on your `PATH`.

```sh
export TFWRAP_TOKEN="$(openssl rand -hex 32)"   # shared access token, 32+ chars
echo "$TFWRAP_TOKEN"                            # you'll paste this into the UI
go run .
```

Open http://localhost:8080, paste the token under **Connect → Access token**,
and hit **Connect**. Keep the token (and your terminal output) private.

The server listens on `127.0.0.1:8080`. Change it with `TFWRAP_ADDR`, and bind
`0.0.0.0` only behind a trusted HTTPS reverse proxy or firewall.

Use `tf-runner --help` to see the version and available flags, or
`tf-runner --version` to print just the version. Neither starts the server.

### Read-only mode (`-no-apply`)

```sh
go run . -no-apply        # or: tf-runner -no-apply
```

With this flag the server refuses Apply and Clear requests (HTTP 403) and the UI
disables both buttons. Init and Plan still work. There is no UI,
API, or environment-variable override: the only way to allow Apply again is to
restart the app without the flag.

### What **TFWRAP_TOKEN** is for

It's the one password to the app's API, which can run Terraform with your
credentials. The server requires a token of 32+ characters and keeps only its
hash. Every `/api/` request requires `Authorization: Bearer <token>`.

On **Connect**, the UI exchanges the access token at `POST /api/session` for
a temporary bearer credential with the same permissions. Only that credential
is saved in the tab's `sessionStorage`, so refreshing keeps you connected.
Restarting the server invalidates it even if `TFWRAP_TOKEN` stays the same.
Treat the session credential as sensitive.

**It protects against:**

- Other people or machines on your network who can reach the port but shouldn't
  be able to start, approve, cancel, or read runs.
- Other local processes and users hitting `localhost:8080`.
- Malicious web pages firing requests at the app from your browser. The token is
  sent in a header, not a cookie, so a browser won't attach it on its own.

**It does not protect against:**

- **Eavesdropping.** The token travels in plain text over HTTP, so use HTTPS for
  anything beyond localhost.
- **Untrusted operators.** There are no accounts. Anyone with the token can do
  everything, including approving applies and reading all run output.
- **Malicious Terraform code.** The token controls who can use the app, not what
  the code can do (see [Limits and trust model](#limits-and-trust-model)).
- **A leaked token.** Restart the server with a new one to rotate it.

It is also kept out of Terraform's environment, and you can't set it as a project
env var.

## \# how it works

1. **Add a project** — a shared name plus the absolute path to a directory on the
   *server*. The app saves the path, not the directory contents.
   **Execution** shows the selected project's name, followed by the current local
   Git branch (or detached HEAD) for manual and profile directories inside a Git
   checkout, including subdirectories.
   This requires Git 2.22+ on the server. It refreshes on window focus and
   every 10 seconds while visible, without contacting GitHub.
2. **Add env vars** — one key and one literal value per row, e.g. `TF_VAR_region`
   and `eu-west-1`. No quotes, no `export`. Or switch the project's **Settings
   source** to a JSON profile that supplies the directory and env vars from the
   server (see [environment and credentials](#environment-and-credentials)).
3. **Init** — `-upgrade` is on by default; untick it to skip upgrades.
4. **Plan** *(optional)* — a preview. `-parallelism=100` by default; change it or
   untick it to use Terraform's default.
5. **Apply** — starts its own run and makes its own fresh plan (it may differ from
   your preview). When Terraform asks, review the plan and click **Approve** or
   **Reject**, which sends `yes` or `no`. It never uses `-auto-approve`.
6. **Cancel** — stops a running process, even one waiting for approval. It can't
   undo changes already made, so check your state before retrying.

Init, Plan, and Apply are separate commands; none triggers another. Each new run
uses the current directory, env vars, and options — not those of a past run you
have selected.

## \# handy bits

- **Live output** shows Terraform colors, refreshes every 750 ms, and pauses
  while you select text. Use **Copy output** for plain text, or **Expand**
  for a resizable dialog. Use the dropdown in the dialog to switch between
  runs, including targeted plans. **Esc** closes the dialog without stopping
  a run or changing your selection.
- **History** lists each project's runs, labelled `Init #1`, `Plan #1`,
  `Apply #1`, `Plan #2`… Failed and cancelled runs count too. Only runs started
  from the app are tracked, and counters reset on restart.
- **Show all shared runs** reveals runs from other browsers or projects. Tabs are
  for organising, not access control.
- **Collapsible panels:** Connect, Projects (`▲`/`▼`) and Terraform (`<<`/`>>`)
  can be collapsed to give the output more room. The state is remembered in the
  browser. A dot next to **Connect** is green while the server is reachable and
  red otherwise.
- **Shared projects:** connect from any browser to load the same tabs. Reload
  to see edits from another browser. See [project storage](#project-storage).
- **Saved in your browser:** the selected project, manual environment rows,
  theme, model name and panel preferences. Local storage is **unencrypted**.
  Anyone with access to your browser profile can read manual credentials.
  Profile *values* are never sent to the browser.
- **Summarize output** (always available on Plan and Apply runs) opens a popup
  with a numbered (**Nr**) table of every resource, its action, and the changed
  attributes, which you can filter by action and sort by resource or action. A
  line above the table checks its counts against Terraform's own
  `Plan: X to add, Y to change, Z to destroy.` line; read-only data sources are
  listed but not counted. The table is parsed from the output by the server, so
  no AI is involved.
- **Targeted plan:** in a Plan summary for the current project, tick one
  resource beside its row number. Untick it to clear the selection, or tick
  another row to switch targets. Click **Targeted plan** to start a
  new `terraform plan -target=ADDRESS` with current settings in the same
  directory. Terraform may include dependencies and omit unrelated changes.
  Redacted addresses cannot be selected. The target is not saved or reused:
  **Plan** and **Apply** still run without `-target`. Use a full Plan before
  Apply to review all proposed changes.
- **AI explanations (optional, off by default):** set `TFWRAP_OLLAMA_URL`
  (e.g. `http://localhost:11434`) to add an **Explain** button to each row of
  that table. It sends only that one change's redacted plan text to your Ollama
  server, and only when you click, and shows a short description of the change
  under the row. The model is not asked to judge risk, since small models do that
  unreliably. The **LLM model** field in the Terraform panel chooses
  the model per browser (it is grayed out while `TFWRAP_OLLAMA_URL` is unset).
  Its default is the server's model: `TFWRAP_OLLAMA_MODEL`, otherwise
  `qwen3.5:0.8b`. Clear the field to go back to it. Small models can be wrong, so check the
n  real output before approving.
- **No destroy button**, but a normal plan can still delete things — read it
  before approving.

## \# environment and credentials

- Pass inputs as env vars (including `TF_VAR_*`) or in your Terraform config.
  Approval is the only interactive prompt; if Terraform stops at another one,
  cancel and fix the config.
- **Two ways to set the directory and env vars, chosen per project tab:**
  key/value rows (saved in your browser), or a **JSON profile** from
  `~/.tf-runner/env.json` on the server:
  ```json
  { "prod": { "directory": "/srv/infra/prod", "env": { "TF_VAR_region": "eu-west-1" } },
    "test": { "directory": "/srv/infra/test", "env": {}, "clear": true } }
  ```
  The file is re-read for every run, and the UI only receives profile names,
  directories, Clear availability, and variable names, never values. Run `chmod 600` on it. The
  same reserved-variable rules and output redaction apply.
- **Clear** is disabled for manual settings and profiles with `clear` missing
  or false. After editing the file, click **Reload**. With `"clear": true`,
  confirming **Clear** runs the executable `./clear.sh` in the profile directory
  with the profile environment. Review the script first: it runs with server
  privileges and may permanently delete files, including local Terraform state.
- **Not inherited:** the server's cloud credentials and the access token.
  **Inherited:** `PATH`, `HOME`, temp dir, locale, certificate settings, and
  `SSH_AUTH_SOCK`. Project values override inherited ones. Providers may still
  read credential files under `HOME`.
- **Reserved:** `TF_INPUT`, `TF_IN_AUTOMATION`, `TFWRAP_TOKEN`, and `TF_CLI_ARGS*`
  can't be set.
- **Waiting for approval** holds the app's single operation slot and possibly the
  state lock. The one-hour timeout still applies.
- **Private SSH modules:** start the app where an SSH agent socket is available
  with an identity authorised for the repo (check with `ssh-add -l`), and make
  sure the SSH host key can be verified. Every operator and all Terraform code
  can use that agent, so only grant it to trusted people and projects.

## Project storage

On first connection the server creates `~/.tf-runner/projects.json` for the
account running tf-runner, with one blank project. Empty or whitespace-only
files are initialized the same way. **No automatic migration:**
the old browser project list is ignored and left untouched. Recreate your
projects once; all token holders can then view, edit and remove them.

The file stores tabs in display order. Each has a stable ID, name, settings
source and either a manual directory or a profile reference. For example:

```json
{
  "projects": [
    {
      "id": "997da936398b41748963bf207db602fe",
      "name": "Production",
      "source": "profile",
      "profile": "prod"
    },
    {
      "id": "ba032c6948fc4c749f2b97295f22dedb",
      "name": "Test",
      "source": "manual",
      "directory": "/srv/infra/test"
    }
  ]
}
```

Changes save automatically. The server writes a private file (`0600`) and
rejects stale edits instead of overwriting another browser's changes. If this
happens, copy any unsaved edits, reload and reapply them. A malformed file
must be fixed before connecting; it won't be reset automatically.

Manual environment keys and values stay in each browser, keyed by project ID,
and are sent only when starting a manual run. Check the shared directory before
running with local credentials. For shared settings use a profile in
`~/.tf-runner/env.json`. Neither credentials nor run history belong in
`projects.json`.

## \# docker [not functional yet]

```sh
docker build -t tf-wrapper .
docker run --rm --init \
  -p 127.0.0.1:8080:8080 \
  -e TFWRAP_TOKEN \
  --mount type=volume,src=tf-runner-settings,dst=/home/runner/.tf-runner \
  --mount type=bind,src=/absolute/path/to/project,dst=/workspace/project \
  tf-wrapper
```

In the UI, use `/workspace/project` as the directory. Mount each extra project at
its own container path. The named volume keeps project metadata across container
restarts and replacements. The settings directory must be writable by UID 10001.

- The image bundles Terraform and runs as UID/GID 10001, so the mounted code must
  be writable by that user (for `.terraform`, the lockfile, and local state).
  Use a remote state backend for real team work.
- SSH agent in Docker needs the host socket mounted, `SSH_AUTH_SOCK` set to its
  container path, and permissions that allow UID 10001. Support varies by host.
- Check the pinned versions in the Dockerfile against your Terraform and provider
  needs.
- For remote access, put an authenticated network boundary and an HTTPS reverse
  proxy in front. Never expose plain HTTP to the internet.

## \# limits and trust model

- **Shared token, no accounts.** Every token holder can view, approve, and cancel
  every run. Use it only with operators who trust each other.
- **Not a sandbox.** Any absolute directory the server can reach is selectable
  (symlinks included). Terraform code, providers, provisioners, and env values can
  run code with the server's privileges, so restrict who can use the app and edit
  project code.
- **One operation at a time** across the app. Backend locks stay on; other tools
  and instances aren't coordinated.
- **Run data.** Run history and supplied credentials stay in process
  memory, and each run's credentials are released when it finishes. Output and
  metadata are visible to all token holders. Project metadata persists in
  `~/.tf-runner/projects.json`; optional profile credentials are in
  `~/.tf-runner/env.json` on disk in plain text.
- **Best-effort redaction.** Supplied env values are masked by exact string match
  in API output. Partial, encoded, or transformed values, and secrets from other
  sources, can still leak. Don't feed logs to an external AI model without
  deliberate redaction.
- **Retention:** the last 20 runs, about 1 MiB of output each, lost on restart.
  Operations time out after one hour.
- **Future work:** PostgreSQL-backed users, per-user isolation, durable audit
  history, and secret management.

## \# validate

```sh
go test -race ./...
go vet ./...
go build ./...
```

Tests use fake Terraform processes, so no cloud is touched. To also test approve
and reject against a real Terraform 1.4+:

```sh
TFWRAP_TEST_TERRAFORM=1 go test -run TestTerraformInteractiveApproval -v
```

It only uses the built-in `terraform_data` resource with local state in temp
directories. Process-group handling targets macOS and Linux (including Docker).
