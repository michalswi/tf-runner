"use strict";
const $ = (id) => document.getElementById(id);
const selectedKey = "tf-wrapper-selected-project";
const envPrefix = "tf-wrapper-env-";
const sessionKey = "tf-wrapper-session";
let token = "";
let projects = [];
let currentProject = "";
let runs = [];
let polling = false;
let starting = false;
let storageReady = false;
let projectRevision = "";
let savingProjects = false;
let projectsDirty = false;
let renderedOutputRun = "";
let renderedOutput = "";
let selectingOutput = false;
let outputPaused = false;
let historyRendered = "";
let runOptionsRendered = "";
const selections = new Map();
let profileData = { profiles: [], error: "" };
let explainModel = "";
let applyDisabled = false;
const modelKey = "tf-wrapper-llm-model";
const defaultModel = "qwen3.5:0.8b";
let summarizing = false;

function showError(error) {
  $("error").textContent = error.message;
}

async function loadProjects() {
  const data = await api("projects");
  const selected = localStorage.getItem(selectedKey);
  projects = data.projects.map(({ id, name, source, directory = "", profile = "" }) => {
    const saved = localStorage.getItem(envPrefix + id);
    const env = saved === null ? [{ key: "", value: "" }] : JSON.parse(saved);
    if (!Array.isArray(env) || !env.length || env.some((row) =>
      !row || typeof row.key !== "string" || typeof row.value !== "string")) {
      throw new Error("Invalid browser environment for project " + name);
    }
    return { id, name, source, directory, profile, env };
  });
  currentProject = projects.some((p) => p.id === selected) ? selected : projects[0].id;
  projectRevision = data.revision;
  storageReady = true;
  $("storage-error").textContent = "";
  showProject();
}

function storageError(message) {
  storageReady = false;
  $("storage-error").textContent = message;
  render();
}

function saveEnvironment() {
  try {
    localStorage.setItem(envPrefix + currentProject, JSON.stringify(environmentRows()));
  } catch (error) {
    storageError("Could not save environment in this browser: " + error.message);
  }
}

async function saveProjects() {
  if (!storageReady) return;
  projectsDirty = true;
  if (savingProjects) return;
  savingProjects = true;
  try {
    // Serialize edits so each write uses the revision returned by the preceding one.
    while (projectsDirty && storageReady) {
      projectsDirty = false;
      const metadata = projects.map(({ id, name, source, directory, profile }) => ({
        id, name, source, ...(source === "profile" ? { profile } : { directory }),
      }));
      const result = await api("projects", { revision: projectRevision, projects: metadata });
      projectRevision = result.revision;
    }
  } catch (error) {
    storageError("Projects not saved: " + error.message);
  } finally {
    savingProjects = false;
    render();
  }
}

function newProject() {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return { id: Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join(""), name: "New project", directory: "", env: [{ key: "", value: "" }], source: "manual", profile: "" };
}

function project() {
  return projects.find((item) => item.id === currentProject);
}

function environmentRows() {
  return project().env;
}

function renderEnvironment() {
  const entries = environmentRows();
  const rows = entries.map((entry, index) => {
    const row = document.createElement("div");
    row.className = "env-row";
    for (const field of ["key", "value"]) {
      const wrapper = document.createElement("div");
      const label = document.createElement("label");
      const input = document.createElement("input");
      input.id = "env-" + field + "-" + index;
      input.type = "text";
      input.autocomplete = "off";
      input.spellcheck = false;
      input.value = entry[field];
      input.placeholder = field === "key" ? "TF_VAR_region" : "eu-west-1";
      input.setAttribute("aria-label", (field === "key" ? "Key" : "Value") + " for environment variable " + (index + 1));
      label.htmlFor = input.id;
      label.textContent = field === "key" ? "Key" : "Value";
      input.addEventListener("input", () => {
        entry[field] = input.value;
        saveEnvironment();
        render();
      });
      wrapper.append(label, input);
      row.append(wrapper);
    }
    const remove = document.createElement("button");
    remove.type = "button";
    remove.className = "secondary";
    remove.textContent = "Remove";
    remove.setAttribute("aria-label", "Remove environment variable " + (index + 1));
    remove.disabled = entries.length === 1;
    remove.addEventListener("click", () => {
      entries.splice(index, 1);
      saveEnvironment();
      renderEnvironment();
      render();
      $("env-key-" + Math.min(index, entries.length - 1)).focus();
    });
    row.append(remove);
    return row;
  });
  $("env-rows").replaceChildren(...rows);
}

function renderProfiles() {
  const item = project();
  if (!item) return;
  const options = profileData.profiles.map((entry) => {
    const option = document.createElement("option");
    option.value = entry.name;
    option.textContent = entry.name;
    return option;
  });
  const known = profileData.profiles.some((entry) => entry.name === item.profile);
  const placeholder = document.createElement("option");
  placeholder.value = "";
  placeholder.textContent = token ? (profileData.profiles.length ? "Select a profile" : "No profiles found") : "Connect to load profiles";
  options.unshift(placeholder);
  if (item.profile && !known) {
    const missing = document.createElement("option");
    missing.value = item.profile;
    missing.textContent = item.profile + " (not found)";
    options.push(missing);
  }
  $("profile").replaceChildren(...options);
  $("profile").value = item.profile;
  const error = $("profile-error");
  error.hidden = !profileData.error;
  error.textContent = profileData.error ? "Could not load profiles: " + profileData.error : "";
}

function applySource() {
  const profileMode = project().source === "profile";
  for (const radio of document.querySelectorAll('input[name="source"]')) radio.checked = radio.value === project().source;
  $("manual-settings").hidden = profileMode;
  $("profile-settings").hidden = !profileMode;
  $("directory").required = !profileMode;
  renderProfiles();
}

async function loadProfiles() {
  try {
    profileData = await api("profiles");
  } catch (error) {
    profileData = { profiles: [], error: error.message };
  }
  renderProfiles();
  render();
}

function showProject() {
  const item = project();
  try {
    localStorage.setItem(selectedKey, item.id);
  } catch (error) {
    showError(new Error("Could not remember the selected project: " + error.message));
  }
  $("project-name").value = item.name;
  $("directory").value = item.directory;
  renderEnvironment();
  applySource();
  render();
}

function visibleRuns() {
  return $("all-runs").checked ? runs : runs.filter((run) => run.projectId === currentProject);
}

function selectionKey() {
  return $("all-runs").checked ? "all" : currentProject;
}

function outputHasSelection() {
  const selection = window.getSelection();
  const output = $("output");
  return selection && !selection.isCollapsed &&
    (output.contains(selection.anchorNode) || output.contains(selection.focusNode));
}

async function api(path, body, credential = token) {
  const response = await fetch("/api/" + path, {
    method: body === undefined ? "GET" : "POST",
    headers: { Authorization: "Bearer " + credential, "Content-Type": "application/json" },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  const data = await response.json();
  if (response.status === 401 && credential && credential === token) {
    disconnect();
    try {
      sessionStorage.removeItem(sessionKey);
    } catch (error) {
      throw new Error("Session expired. Could not clear browser session: " + error.message);
    }
    throw new Error("Session expired. Enter your access token to reconnect.");
  }
  if (!response.ok) throw new Error(data.error || "Request failed: " + response.status);
  return data;
}

function runLabel(run) {
  return run.operation[0].toUpperCase() + run.operation.slice(1) + " #" + run.number + (run.targeted ? " (targeted)" : "");
}

// Compares the table with Terraform's own "Plan: X to add, Y to change, Z to destroy." line.
function planCountCheck(data) {
  const planned = /Plan: (\d+) to add, (\d+) to change, (\d+) to destroy/.exec(data.totals || "");
  if (!planned) return null;
  const count = (...actions) => data.changes.filter((change) => actions.includes(change.action)).length;
  const table = [count("create", "replace"), count("update"), count("destroy", "replace")];
  const matches = table.every((value, i) => value === Number(planned[i + 1]));
  const reads = count("read");
  const check = document.createElement("p");
  check.className = matches ? "check-ok" : "warning";
  check.textContent = (matches ? "\u2713 Table matches the Terraform plan: " : "\u26A0 Table does not match the Terraform plan (" + planned[0].slice(6) + "); table counts: ") +
    table[0] + " to add, " + table[1] + " to change, " + table[2] + " to destroy" +
    (reads ? ". " + reads + " read-only data source row(s) are not counted by Terraform." : ".");
  return check;
}

function updateTargetButton() {
  $("plan-selected").disabled = $("plan-button").disabled || !$("summary").querySelector('input[name="target"]:checked');
}

function renderSummary(data, run) {
  const canTarget = run.operation === "plan" && run.projectId === currentProject && data.changes.length > 0;
  const button = $("plan-selected");
  button.hidden = !canTarget;
  button.onclick = () => {
    const selected = $("summary").querySelector('input[name="target"]:checked');
    if (!canTarget || !selected || run.projectId !== currentProject || $("plan-button").disabled) return;
    $("summary-dialog").close();
    if ($("plan").reportValidity()) startRun("plan", { runId: run.id, resource: selected.value });
  };
  const nodes = [];
  const caption = document.createElement("p");
  caption.textContent = data.totals || "";
  const note = document.createElement("p");
  note.textContent = "The table is parsed from the Terraform output." +
    (canTarget ? " Select one resource to plan it and its dependencies. Apply always runs a full plan." : "") +
    (explainModel ? " Use Explain on a row for an LLM-generated description of that change." : "");
  nodes.push(caption, note);
  const check = planCountCheck(data);
  if (check) nodes.push(check);
  if (data.changes.length) nodes.push(changesTable(data.changes, run.id, canTarget));
  $("summary").replaceChildren(...nodes);
  updateTargetButton();
}

const actionNames = ["create", "update", "replace", "destroy", "read"];

// Builds the changes table once; filtering and sorting only rebuild the body so focus stays on the controls.
function changesTable(changes, runId, canTarget) {
  const rows = changes.map((change, index) => ({ ...change, number: index + 1 }));
  let filter = "";
  let sort = { key: "", direction: 1 };
  const table = document.createElement("table");
  const head = table.createTHead().insertRow();
  const body = table.createTBody();
  const count = document.createElement("p");
  const sortButtons = new Map();
  const explanations = new Map();

  // Runs (or re-runs) the request with the model currently in the LLM model field.
  async function runExplain(change) {
    explanations.set(change.number, { loading: true, open: true });
    update();
    try {
      const data = await api("runs/" + runId + "/explain", { resource: change.resource, model: $("llm-model").value.trim() });
      explanations.set(change.number, { text: data.explanation, model: data.model, open: true });
    } catch (error) {
      explanations.set(change.number, { error: error.message, open: true });
    }
    update();
  }

  function explainCells(change) {
    const state = explanations.get(change.number);
    const group = document.createElement("div");
    group.className = "explain-actions";
    const button = (label, onClick, disabled = false) => {
      const item = document.createElement("button");
      item.type = "button";
      item.className = "secondary explain";
      item.textContent = label;
      item.disabled = disabled;
      item.setAttribute("aria-label", label + " for change " + change.number);
      item.addEventListener("click", onClick);
      return item;
    };
    if (!state) {
      group.append(button("Explain", () => runExplain(change)));
    } else if (state.loading) {
      group.append(button("Explaining...", () => {}, true));
    } else {
      group.append(button(state.open ? "Hide" : "Show", () => {
        state.open = !state.open;
        update();
      }), button("Explain again", () => runExplain(change)));
    }
    return group;
  }

  function sortHeader(title, key) {
    const cell = document.createElement("th");
    const button = document.createElement("button");
    button.type = "button";
    button.className = "sort";
    button.addEventListener("click", () => {
      sort = sort.key === key ? { key, direction: -sort.direction } : { key, direction: 1 };
      update();
    });
    sortButtons.set(key, { cell, button, title });
    cell.append(button);
    return cell;
  }

  function update() {
    for (const [key, { cell, button, title }] of sortButtons) {
      const active = sort.key === key;
      cell.setAttribute("aria-sort", active ? (sort.direction === 1 ? "ascending" : "descending") : "none");
      button.textContent = title + (active ? (sort.direction === 1 ? " \u25B2" : " \u25BC") : " \u21C5");
    }
    const shown = rows.filter((row) => !filter || row.action === filter);
    if (sort.key) shown.sort((a, b) => sort.direction * a[sort.key].localeCompare(b[sort.key]) || a.number - b.number);
    count.textContent = "Showing " + shown.length + " of " + rows.length + " changes.";
    const selected = body.querySelector('input[name="target"]:checked')?.dataset.row;
    body.replaceChildren(...shown.flatMap((change) => {
      const row = document.createElement("tr");
      const number = row.insertCell();
      number.textContent = change.number;
      if (canTarget) {
        const checkbox = document.createElement("input");
        checkbox.type = "checkbox";
        checkbox.name = "target";
        checkbox.value = change.resource;
        checkbox.dataset.row = String(change.number);
        checkbox.disabled = change.resource.includes("[redacted]");
        checkbox.checked = !checkbox.disabled && checkbox.dataset.row === selected;
        checkbox.setAttribute("aria-label", "Target " + change.resource);
        if (checkbox.disabled) checkbox.title = "Redacted addresses cannot be targeted";
        checkbox.addEventListener("change", () => {
          if (checkbox.checked) {
            for (const other of body.querySelectorAll('input[name="target"]:checked')) {
              if (other !== checkbox) other.checked = false;
            }
          }
          updateTargetButton();
        });
        number.prepend(checkbox);
      }
      row.insertCell().textContent = change.resource;
      const badge = document.createElement("span");
      badge.textContent = change.action;
      badge.className = "action action-" + (actionNames.includes(change.action) ? change.action : "read");
      row.insertCell().append(badge);
      row.insertCell().textContent = change.details;
      if (!explainModel) return [row];
      row.insertCell().append(explainCells(change));
      const state = explanations.get(change.number);
      if (!state || state.loading || !state.open) return [row];
      const detail = document.createElement("tr");
      detail.className = "explanation";
      const cell = detail.insertCell();
      cell.colSpan = 5;
      cell.className = state.error ? "warning" : "";
      cell.textContent = state.error ? "Could not explain this change: " + state.error : state.text + " (LLM-generated by " + state.model + "; verify against the output.)";
      return [row, detail];
    }));
    if (canTarget) updateTargetButton();
  }

  const select = document.createElement("select");
  const present = actionNames.filter((name) => rows.some((row) => row.action === name));
  for (const [value, label] of [["", "All actions"], ...present.map((name) => [name, name + " (" + rows.filter((row) => row.action === name).length + ")"])]) {
    const option = document.createElement("option");
    option.value = value;
    option.textContent = label;
    select.append(option);
  }
  select.addEventListener("change", () => {
    filter = select.value;
    update();
  });

  const number = document.createElement("th");
  number.textContent = "Nr";
  const action = sortHeader("Action", "action");
  const details = document.createElement("th");
  details.textContent = "Details";
  head.append(number, sortHeader("Resource", "resource"), action, details);
  if (explainModel) {
    const ai = document.createElement("th");
    ai.textContent = "LLM";
    head.append(ai);
  }
  update();
  const label = document.createElement("label");
  label.className = "filter";
  label.append("Filter by action ", select);
  const toolbar = document.createElement("div");
  toolbar.className = "table-toolbar";
  toolbar.append(label, count);
  const wrapper = document.createElement("div");
  wrapper.append(toolbar, table);
  return wrapper;
}

function renderHistory() {
  if ($("history-panel").hidden) return;
  const events = runs.filter((run) => run.projectId === currentProject)
    .flatMap((run) => (run.events || []).map((event) => ({ ...event, runId: run.id, number: run.number, targeted: run.targeted })))
    .sort((a, b) => b.sequence - a.sequence);
  const signature = JSON.stringify([currentProject, Boolean(token), events]);
  if (signature === historyRendered) return;
  historyRendered = signature;
  $("history-empty").textContent = !token ? "Connect to see history." : events.length ? "" : "No app operations recorded for this project.";
  const entries = events.map((event) => {
    const item = document.createElement("li");
    const button = document.createElement("button");
    const timestamp = document.createElement("time");
    button.type = "button";
    button.className = "secondary";
    timestamp.dateTime = event.started;
    timestamp.title = event.started;
    timestamp.textContent = new Date(event.started).toLocaleString();
    button.append(timestamp, " - " + runLabel(event) + " - " + event.status);
    button.addEventListener("click", () => {
      $("all-runs").checked = false;
      selections.set(currentProject, event.runId);
      render();
    });
    item.append(button);
    return item;
  });
  $("history-list").replaceChildren(...entries);
}

function renderOutput(output, text) {
  const fragment = document.createDocumentFragment();
  let color = "";
  let bold = false;
  let offset = 0;
  function append(value) {
    if (!value) return;
    if (!color && !bold) {
      fragment.append(value);
      return;
    }
    const span = document.createElement("span");
    if (color) span.classList.add(color);
    if (bold) span.classList.add("ansi-bold");
    span.textContent = value;
    fragment.append(span);
  }
  for (const match of text.matchAll(/\x1b\[([0-9;]*)m/g)) {
    append(text.slice(offset, match.index));
    offset = match.index + match[0].length;
    for (const code of match[1].split(";").map(Number)) {
      if (code === 0 || code === 22) bold = false;
      if (code === 0 || code === 39) color = "";
      if (code === 1) bold = true;
      if ((code >= 30 && code <= 37) || (code >= 90 && code <= 97)) {
        color = "ansi-" + (code % 10);
      }
    }
  }
  append(text.slice(offset));
  output.replaceChildren(fragment);
}

let branchDirectory = "";
let branchTimer;
let branchRequest = 0;

function updateBranch(force = false) {
  const item = project();
  const directory = item?.source === "profile"
    ? profileData.profiles.find((entry) => entry.name === item.profile)?.directory
    : item?.directory;
  if (!force && directory === branchDirectory) return;
  const badge = $("branch");
  if (directory !== branchDirectory) badge.hidden = true;
  branchDirectory = directory;
  const request = ++branchRequest;
  clearTimeout(branchTimer);
  if (!directory || !token) return;
  branchTimer = setTimeout(async () => {
    try {
      const { branch } = await api("branch", { directory });
      if (request !== branchRequest) return;
      badge.hidden = branch === undefined;
      badge.textContent = branch ? "Branch: " + branch : "Detached HEAD";
      badge.title = directory;
    } catch (error) {
      if (request !== branchRequest) return;
      badge.hidden = false;
      badge.textContent = "Branch unavailable";
      badge.title = error.message;
    }
  }, 300);
}

window.addEventListener("focus", () => updateBranch(true));
setInterval(() => {
  if (!document.hidden) updateBranch(true);
}, 10000);

function render() {
  updateBranch();
  const tabs = projects.map((item) => {
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = item.name || "Unnamed project";
    button.title = button.textContent;
    button.setAttribute("aria-pressed", String(item.id === currentProject));
    button.addEventListener("click", () => {
      currentProject = item.id;
      $("all-runs").checked = false;
      showProject();
    });
    return button;
  });
  $("projects").replaceChildren(...tabs);
  $("projects-body").inert = !storageReady;
  $("plan").inert = !storageReady;
  $("add-project").disabled = !storageReady;
  $("remove-project").disabled = !storageReady || savingProjects || projects.length === 1;
  const current = project();
  $("project-badge").hidden = !current;
  $("project-badge").textContent = current ? current.name || "Unnamed project" : "";
  $("project-name").disabled = !storageReady;

  const visible = visibleRuns();
  const key = selectionKey();
  let selected = selections.get(key) || "";
  if (!visible.some((run) => run.id === selected)) selected = visible.at(-1)?.id || "";
  selections.set(key, selected);
  const options = visible.slice().reverse().map((run) => {
    const projectName = projects.find((item) => item.id === run.projectId)?.name || run.projectId || "Unassigned project";
    const label = runLabel(run) + " - " + run.status + ($("all-runs").checked ? " - " + projectName + " - " + run.directory : "");
    return [run.id, label];
  });
  if (!options.length) options.push(["", "No runs yet"]);
  // Replacing options during a poll can interrupt the native dropdown before change fires.
  const signature = JSON.stringify(options);
  const optionsChanged = signature !== runOptionsRendered;
  if (optionsChanged) {
    $("runs").replaceChildren(...options.map(([id, label]) => new Option(label, id)));
    runOptionsRendered = signature;
  }
  if (optionsChanged || selected !== renderedOutputRun) $("runs").value = selected;
  const run = visible.find((item) => item.id === selected);
  const active = ["initializing", "planning", "applying", "clearing", "awaiting_approval"];
  const busy = starting || savingProjects || runs.some((item) => active.includes(item.status) || item.status === "cancelling");
  $("init").disabled = !token || !storageReady || busy;
  $("plan-button").disabled = !token || !storageReady || busy;
  if ($("summary-dialog").open) updateTargetButton();
  $("apply").disabled = !token || !storageReady || busy || applyDisabled;
  $("apply").title = applyDisabled ? "Apply is disabled: the server was started with -no-apply" : "";
  const canClear = project()?.source === "profile" && profileData.profiles.some((entry) =>
    entry.name === project().profile && entry.clear === true);
  $("clear").disabled = $("apply").disabled || !canClear;
  $("clear").title = applyDisabled ? "Clear is disabled by -no-apply" :
    canClear ? "Run ./clear.sh in the profile directory" : "Select a JSON profile with clear enabled";
  $("cancel").disabled = starting || !token || !run || !active.includes(run.status);
  $("status").textContent = run ? run.status : "Idle";
  $("run-directory").textContent = run ? run.directory + " | " + run.created : "No run selected.";
  const output = $("output");
  const outputRun = run?.id || "";
  const text = run ? (run.ansiOutput || run.output) + (run.error ? "\x1b[0m\nError: " + run.error : "") : "";
  if (outputRun !== renderedOutputRun) $("copy-status").textContent = "";
  if (renderedOutput !== text) {
    if (outputRun === renderedOutputRun && (selectingOutput || outputHasSelection())) {
      outputPaused = true;
    } else {
      const atBottom = output.scrollHeight - output.scrollTop - output.clientHeight < 40;
      renderOutput(output, text);
      renderedOutput = text;
      if (atBottom) output.scrollTop = output.scrollHeight;
      outputPaused = false;
      $("copy-status").textContent = "";
    }
  } else {
    outputPaused = false;
  }
  renderedOutputRun = outputRun;
  $("output-paused").textContent = outputPaused ? "Output updates paused while selecting text. Clear the selection to resume." : "";
  $("copy-output").disabled = !run || !output.textContent;
  $("expand-output").disabled = !run;
  $("output-dialog-title").textContent = run ? runLabel(run) + " output" : "Terraform output";
  const awaitingApproval = Boolean(token && run?.status === "awaiting_approval");
  $("approval").hidden = !awaitingApproval;
  $("approve").disabled = !awaitingApproval || starting || outputPaused;
  $("reject").disabled = !awaitingApproval || starting;
  $("summarize").disabled = !token || !run || summarizing || starting || !["plan", "apply"].includes(run.operation) ||
    ["initializing", "planning", "applying"].includes(run.status);
  renderHistory();
}

const collapseKey = "tf-wrapper-terraform-collapsed";

function setTerraformCollapsed(collapsed, save = true) {
  $("terraform-body").hidden = collapsed;
  $("terraform-panel").parentElement.classList.toggle("terraform-collapsed", collapsed);
  $("terraform-toggle").textContent = collapsed ? ">>" : "<<";
  const label = (collapsed ? "Expand" : "Collapse") + " Terraform settings";
  $("terraform-toggle").title = label;
  $("terraform-toggle").setAttribute("aria-label", label);
  $("terraform-toggle").setAttribute("aria-expanded", String(!collapsed));
  if (!save) return;
  try {
    localStorage.setItem(collapseKey, collapsed ? "1" : "0");
  } catch {
    // The preference is optional; ignore unavailable storage.
  }
}

$("terraform-toggle").addEventListener("click", () => setTerraformCollapsed(!$("terraform-body").hidden));
// Hidden fields cannot show validation messages, so reveal them when a submit is blocked.
$("plan").addEventListener("invalid", () => {
  if ($("terraform-body").hidden) setTerraformCollapsed(false, false);
}, true);
try {
  if (localStorage.getItem(collapseKey) === "1") setTerraformCollapsed(true, false);
} catch {
  // Start expanded when storage is unavailable.
}

// Collapses a full-width panel to its header row. Its fields stay in the DOM, so values and form submission are unaffected.
function collapsiblePanel(name, title) {
  const panel = $(name + "-panel");
  const toggle = $(name + "-toggle");
  const key = "tf-wrapper-" + name + "-collapsed";
  function set(collapsed, save = true) {
    panel.classList.toggle("collapsed", collapsed);
    toggle.textContent = collapsed ? "\u25BC" : "\u25B2";
    toggle.title = (collapsed ? "Expand " : "Collapse ") + title;
    toggle.setAttribute("aria-label", toggle.title);
    toggle.setAttribute("aria-expanded", String(!collapsed));
    if (!save) return;
    try {
      localStorage.setItem(key, collapsed ? "1" : "0");
    } catch {
      // The preference is optional; ignore unavailable storage.
    }
  }
  toggle.addEventListener("click", () => set(!panel.classList.contains("collapsed")));
  // The heading is a mouse shortcut; the button stays the keyboard- and screen-reader-accessible control.
  panel.querySelector(":scope > .row h2").addEventListener("click", () => toggle.click());
  // Hidden fields cannot show validation messages, so reveal them when a submit is blocked.
  panel.addEventListener("invalid", () => {
    if (panel.classList.contains("collapsed")) set(false, false);
  }, true);
  try {
    if (localStorage.getItem(key) === "1") set(true, false);
  } catch {
    // Start expanded when storage is unavailable.
  }
}
collapsiblePanel("connect", "Connect");
collapsiblePanel("projects", "Projects");

renderModelField();
$("history-toggle").addEventListener("click", () => {
  const panel = $("history-panel");
  panel.hidden = !panel.hidden;
  $("history-toggle").setAttribute("aria-expanded", String(!panel.hidden));
  renderHistory();
});

const runsHome = $("runs").parentElement;
$("expand-output").addEventListener("click", () => {
  $("close-output").before($("runs"));
  $("dialog-output").append($("output-view"));
  $("expand-output").hidden = true;
  $("expand-output").setAttribute("aria-expanded", "true");
  $("output-dialog").showModal();
});

$("close-output").addEventListener("click", () => $("output-dialog").close());
$("output-dialog").addEventListener("keydown", (event) => {
  if (event.key === "Escape") {
    event.preventDefault();
    $("output-dialog").close();
  }
  // Focus is usually on a button or the dialog, so the browser would not scroll the output itself.
  if (event.metaKey && !event.shiftKey && (event.key === "ArrowUp" || event.key === "ArrowDown")) {
    event.preventDefault();
    $("output").scrollTop = event.key === "ArrowUp" ? 0 : $("output").scrollHeight;
  }
});
$("output-dialog").addEventListener("close", () => {
  runsHome.append($("runs"));
  $("output-home").append($("output-view"));
  $("expand-output").hidden = false;
  $("expand-output").setAttribute("aria-expanded", "false");
  $("expand-output").focus();
});

$("output").addEventListener("pointerdown", () => { selectingOutput = true; });
function stopSelectingOutput() {
  selectingOutput = false;
  if (outputPaused) render();
}
for (const event of ["pointerup", "pointercancel"]) {
  document.addEventListener(event, stopSelectingOutput);
}
window.addEventListener("blur", stopSelectingOutput);
document.addEventListener("selectionchange", () => {
  if (outputPaused && !selectingOutput && !outputHasSelection()) render();
});

$("copy-output").addEventListener("click", async () => {
  $("copy-status").textContent = "";
  $("error").textContent = "";
  try {
    if (!navigator.clipboard?.writeText) throw new Error("Clipboard access is unavailable; select the output and copy it manually.");
    await navigator.clipboard.writeText($("output").textContent);
    $("copy-status").textContent = "Copied.";
  } catch (error) {
    showError(error);
  }
});

// The server's model (TFWRAP_OLLAMA_MODEL or the built-in default) is shown unless the user typed their own.
function renderModelField() {
  const field = $("llm-model");
  field.disabled = !explainModel;
  let custom = "";
  try {
    custom = localStorage.getItem(modelKey) || "";
  } catch {
    // The preference is optional; use the server's model when storage is unavailable.
  }
  if (document.activeElement !== field) field.value = custom || explainModel || defaultModel;
  $("llm-hint").textContent = explainModel ?
    "Used by Explain in the plan summary" :
    "Disabled: the server has no TFWRAP_OLLAMA_URL set.";
}

$("llm-model").addEventListener("input", () => {
  const value = $("llm-model").value.trim();
  try {
    if (value && value !== explainModel) localStorage.setItem(modelKey, value);
    else localStorage.removeItem(modelKey);
  } catch {
    // The preference is optional; ignore unavailable storage.
  }
});
$("llm-model").addEventListener("blur", renderModelField);

function setConnected(connected) {
  const dot = $("connection-dot");
  const label = connected ? "Connected" : "Not connected";
  dot.classList.toggle("connected", connected);
  dot.title = label;
  dot.setAttribute("aria-label", label);
}

async function refresh() {
  runs = await api("runs");
  render();
}

$("add-project").addEventListener("click", () => {
  try {
    const item = newProject();
    projects.push(item);
    saveProjects();
    currentProject = item.id;
    $("all-runs").checked = false;
    showProject();
  } catch (error) {
    showError(error);
  }
});

$("remove-project").addEventListener("click", async () => {
  const item = project();
  if (!window.confirm("Remove project " + item.name + " for everyone? Its runs will remain available under all shared runs.")) return;
  const index = projects.indexOf(item);
  projects.splice(index, 1);
  selections.delete(item.id);
  currentProject = projects[Math.max(0, index - 1)].id;
  $("all-runs").checked = false;
  const saved = saveProjects();
  showProject();
  await saved;
  if (storageReady) {
    try {
      localStorage.removeItem(envPrefix + item.id);
    } catch (error) {
      showError(new Error("Could not remove local environment: " + error.message));
    }
  }
});

for (const [id, field] of [["project-name", "name"], ["directory", "directory"]]) {
  $(id).addEventListener("input", () => {
    project()[field] = $(id).value;
    saveProjects();
    render();
  });
}
$("add-env").addEventListener("click", () => {
  const entries = environmentRows();
  entries.push({ key: "", value: "" });
  saveEnvironment();
  renderEnvironment();
  render();
  $("env-key-" + (entries.length - 1)).focus();
});
$("all-runs").addEventListener("change", render);
for (const radio of document.querySelectorAll('input[name="source"]')) {
  radio.addEventListener("change", () => {
    if (!radio.checked) return;
    project().source = radio.value;
    saveProjects();
    applySource();
    render();
  });
}
$("profile").addEventListener("change", () => {
  project().profile = $("profile").value;
  saveProjects();
  renderProfiles();
  render();
});
$("reload-profiles").addEventListener("click", loadProfiles);

function disconnect() {
  token = "";
  storageReady = false;
  projects = [];
  currentProject = "";
  $("project-name").value = "";
  $("directory").value = "";
  $("env-rows").replaceChildren();
  $("profile").replaceChildren();
  runs = [];
  selections.clear();
  profileData = { profiles: [], error: "" };
  explainModel = "";
  applyDisabled = false;
  renderModelField();
  $("connection").textContent = "Not connected.";
  setConnected(false);
  render();
}

async function connect(savedSession) {
  const button = $("connect").querySelector("button");
  if (button.disabled || savingProjects) return;
  button.disabled = true;
  storageReady = false;
  render();
  $("error").textContent = "";
  try {
    if (savedSession) {
      token = savedSession;
    } else {
      const result = await api("session", {}, $("token").value);
      token = result.session;
      $("token").value = "";
      try {
        sessionStorage.setItem(sessionKey, token);
      } catch (error) {
        showError(new Error("Cannot save the session for reloads: " + error.message));
      }
    }
    const config = await api("config");
    explainModel = config.explainModel || "";
    applyDisabled = config.applyDisabled === "true";
    renderModelField();
    await loadProjects();
    await refresh();
    await loadProfiles();
    if (!token) return;
    $("connection").textContent = "Connected. Shared runs are visible to all token holders." + (applyDisabled ? " Apply and Clear are disabled on this server (started with -no-apply)." : "");
    setConnected(true);
  } catch (error) {
    disconnect();
    $("connection").textContent = "Could not connect: " + error.message;
    if ($("connect-panel").classList.contains("collapsed")) $("connect-toggle").click();
  } finally {
    button.disabled = false;
  }
}

$("connect").addEventListener("submit", (event) => {
  event.preventDefault();
  connect();
});

$("parallelism-enabled").addEventListener("change", () => {
  $("parallelism").disabled = !$("parallelism-enabled").checked;
});

$("plan").addEventListener("submit", (event) => {
  event.preventDefault();
  startRun(event.submitter?.value || "plan");
});

async function startRun(operation, target) {
  if (!storageReady || savingProjects) return;
  $("error").textContent = "";
  starting = true;
  render();
  const projectID = currentProject;
  try {
    let body;
    if (project().source === "profile") {
      if (!project().profile) throw new Error("Select a profile first.");
      body = { projectId: projectID, operation, profile: project().profile };
    } else {
      const env = Object.create(null);
      for (const entry of environmentRows()) {
        const key = entry.key.trim();
        if (!key && entry.value === "") continue;
        if (!key) throw new Error("Enter a key for each environment variable value.");
        if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) throw new Error("Invalid environment variable name: " + key);
        if (Object.hasOwn(env, key)) throw new Error("Duplicate environment variable: " + key);
        env[key] = entry.value;
      }
      body = { directory: $("directory").value, projectId: projectID, operation, env };
    }
    if (operation === "clear") {
      if (!window.confirm(`Run ./clear.sh for profile "${body.profile}"? This may permanently delete files, including local Terraform state.`)) return;
      body.confirm = true;
    } else if (operation === "init") {
      body.upgrade = $("upgrade").checked;
    } else {
      const parallelism = $("parallelism-enabled").checked ? $("parallelism").valueAsNumber : 0;
      if ($("parallelism-enabled").checked && (!Number.isSafeInteger(parallelism) || parallelism < 1)) {
        throw new Error("Parallelism must be a positive whole number.");
      }
      body.parallelism = parallelism;
    }
    if (target) body.target = target;
    const run = await api("runs", body);
    selections.set(projectID, run.id);
    selections.set("all", run.id);
    await refresh();
  } catch (error) {
    showError(error);
  } finally {
    starting = false;
    render();
  }
}

$("runs").addEventListener("change", () => {
  selections.set(selectionKey(), $("runs").value);
  render();
});

for (const action of ["cancel", "approve", "reject"]) {
  $(action).addEventListener("click", async () => {
    const run = visibleRuns().find((item) => item.id === selections.get(selectionKey()));
    if (!run) return;
    starting = true;
    render();
    $("error").textContent = "";
    try {
      await api("runs/" + run.id + "/" + action, { confirm: action === "approve" });
      await refresh();
    } catch (error) {
      showError(error);
    } finally {
      starting = false;
      render();
    }
  });
}

$("close-summary").addEventListener("click", () => $("summary-dialog").close());
$("summarize").addEventListener("click", async () => {
  const run = visibleRuns().find((item) => item.id === selections.get(selectionKey()));
  if (!run) return;
  summarizing = true;
  $("summarize").textContent = "Summarizing...";
  $("error").textContent = "";
  render();
  try {
    const data = await api("runs/" + run.id + "/summary", {});
    renderSummary(data, run);
    $("summary-dialog-title").textContent = runLabel(run) + " summary";
    $("summary-dialog").showModal();
  } catch (error) {
    showError(error);
  } finally {
    summarizing = false;
    $("summarize").textContent = "Summarize output";
    render();
  }
});

render();
try {
  const savedSession = sessionStorage.getItem(sessionKey);
  if (savedSession) connect(savedSession);
} catch (error) {
  showError(new Error("Cannot restore the browser session: " + error.message));
}

window.addEventListener("storage", (event) => {
  if (event.key === null || projects.some((p) => event.key === envPrefix + p.id)) {
    storageError("Environment changed in another tab. Reload this page before continuing.");
  }
});

window.addEventListener("beforeunload", (event) => {
  if (savingProjects) event.preventDefault();
});

setInterval(async () => {
  if (!token || polling || $("connect").querySelector("button").disabled) return;
  polling = true;
  try {
    await refresh();
    setConnected(true);
  } catch (error) {
    showError(error);
    setConnected(false);
    $("init").disabled = true;
    $("plan-button").disabled = true;
    $("plan-selected").disabled = true;
    $("apply").disabled = true;
    $("clear").disabled = true;
    $("cancel").disabled = true;
    $("approve").disabled = true;
    $("reject").disabled = true;
  } finally {
    polling = false;
  }
}, 750);
