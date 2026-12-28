const tg = window.Telegram && window.Telegram.WebApp ? window.Telegram.WebApp : null;

const state = {
  token: "",
  botId: "",
  homeBotId: "",
  isManager: false,
  overview: null,
  models: [],
  usagePeriod: "week",
  configTab: "memory",
  currentDir: "",
  previewPath: "",
  editingSkill: "",
  editingGlobalSkill: "",
  selectedWeekdays: new Set(["Mon", "Wed", "Fri"]),
  activity: [],
  eventSource: null,
};

const WEEKDAYS = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined && text !== null) node.textContent = String(text);
  return node;
}

function clear(node) {
  while (node.firstChild) node.removeChild(node.firstChild);
}

function haptic() {
  try { tg?.HapticFeedback?.impactOccurred("light"); } catch (_) {}
}

let toastTimer = null;
function toast(message, isError = false) {
  const node = document.getElementById("toast");
  node.textContent = message;
  node.className = isError ? "toast error" : "toast";
  if (toastTimer) clearTimeout(toastTimer);
  toastTimer = setTimeout(() => node.classList.add("hidden"), 2600);
}

function showGate(message) {
  document.getElementById("gate-message").textContent = message;
  document.getElementById("gate").classList.remove("hidden");
  document.getElementById("app").classList.add("hidden");
}

async function api(method, path, body) {
  const headers = { Authorization: "Bearer " + state.token };
  const opts = { method, headers };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  const resp = await fetch(path, opts);
  const data = await resp.json().catch(() => ({}));
  if (!resp.ok) {
    throw new Error(data.error || "Request failed (" + resp.status + ")");
  }
  return data;
}

function botPath(suffix) {
  return "/api/bots/" + encodeURIComponent(state.botId) + suffix;
}

function fmtBytes(n) {
  if (n < 1024) return n + " B";
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + " KB";
  return (n / (1024 * 1024)).toFixed(1) + " MB";
}

function fmtTime(iso) {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toISOString().replace("T", " ").slice(0, 16) + " UTC";
}

function pushActivity(text) {
  const stamp = new Date().toTimeString().slice(0, 8);
  state.activity.unshift("[" + stamp + "] " + text);
  if (state.activity.length > 20) state.activity.length = 20;
  renderActivity();
}

function renderActivity() {
  const box = document.getElementById("activity-log");
  clear(box);
  if (state.activity.length === 0) {
    box.appendChild(el("div", "empty", "No live events yet."));
    return;
  }
  for (const line of state.activity) {
    box.appendChild(el("div", "activity-row", line));
  }
}

function connectSSE() {
  if (state.eventSource) {
    state.eventSource.close();
    state.eventSource = null;
  }
  const indicator = document.getElementById("live-indicator");
  indicator.textContent = "Connecting";
  indicator.className = "badge badge-muted";
  const url = botPath("/events") + "?token=" + encodeURIComponent(state.token);
  const es = new EventSource(url);
  state.eventSource = es;

  es.addEventListener("snapshot", (ev) => {
    indicator.textContent = "Live";
    indicator.className = "badge badge-ok";
    try {
      state.overview = JSON.parse(ev.data);
      renderOverview();
    } catch (_) {}
  });
  es.addEventListener("update", (ev) => {
    try {
      const data = JSON.parse(ev.data);
      if (data.type === "turn_start") {
        pushActivity("Turn started (#" + data.jobId + ")");
        refreshOverview();
        refreshQueue();
      } else if (data.type === "tool") {
        pushActivity("Tool: " + (data.tool || data.action || "running") + " (step " + (data.steps || 0) + ")");
        if (state.overview) {
          state.overview.activeAction = data.action || data.tool || "Working";
          state.overview.activeSteps = data.steps || state.overview.activeSteps;
          state.overview.activeElapsedSec = data.elapsedSec || state.overview.activeElapsedSec;
          renderOverview();
        }
      } else if (data.type === "tool_done") {
        pushActivity((data.failed ? "Tool failed: " : "Tool done: ") + (data.tool || "tool"));
      } else if (data.type === "turn_end") {
        pushActivity("Turn " + (data.status || "finished") + (data.message ? " - " + data.message : ""));
        refreshOverview();
        refreshQueue();
      } else if (data.type === "queue_update") {
        if (data.message) pushActivity(data.message);
        refreshOverview();
        refreshQueue();
      } else if (data.type === "schedule_update") {
        pushActivity("Schedule update" + (data.message ? ": " + data.message : ""));
        refreshOverview();
      }
    } catch (_) {}
  });
  es.onerror = () => {
    indicator.textContent = "Offline";
    indicator.className = "badge badge-warn";
  };
}

function renderOverview() {
  const ov = state.overview;
  if (!ov) return;
  document.getElementById("bot-title").textContent = ov.name || ov.id;
  const dot = document.getElementById("status-dot");
  const activeTitle = document.getElementById("active-title");
  const activeMeta = document.getElementById("active-meta");
  const stopBtn = document.getElementById("stop-btn");

  if (ov.activeJobId > 0) {
    dot.className = "dot dot-running";
    activeTitle.textContent = "Running #" + ov.activeJobId;
    activeMeta.textContent = (ov.activeAction || "Working") + " · " + (ov.activeSteps || 0) + " steps · " + (ov.activeElapsedSec || 0) + "s";
    stopBtn.classList.remove("hidden");
  } else {
    dot.className = "dot dot-idle";
    activeTitle.textContent = "Idle";
    activeMeta.textContent = "Ready for tasks";
    stopBtn.classList.add("hidden");
  }

  document.getElementById("ov-provider").textContent = ov.providerDisplay || ov.provider;
  document.getElementById("ov-model").textContent = ov.model || "default";
  document.getElementById("ov-queue").textContent = ov.queuedCount || 0;
  document.getElementById("ov-schedules").textContent = ov.enabledSchedules || 0;
  document.getElementById("ov-timeout").textContent = ov.turnTimeout || "-";
  document.getElementById("ov-timezone").textContent = ov.timezone || "UTC";

  const provList = document.getElementById("provider-list");
  clear(provList);
  for (const name of (ov.installedProviders || [])) {
    const pill = el("button", "pill" + (ov.provider === name ? " active" : ""), name);
    pill.type = "button";
    pill.addEventListener("click", () => switchProvider(name, ""));
    provList.appendChild(pill);
  }
  for (const acct of (ov.antigravityAccounts || [])) {
    const active = ov.provider === "antigravity" && (ov.accountId || "") === (acct.id || "");
    const pill = el("button", "pill" + (active ? " active" : ""), "agy · " + acct.name);
    pill.type = "button";
    pill.addEventListener("click", () => switchProvider("antigravity", acct.id || ""));
    provList.appendChild(pill);
  }
}

async function refreshOverview() {
  try {
    state.overview = await api("GET", botPath("/overview"));
    renderOverview();
  } catch (err) {
    toast(err.message, true);
  }
}

async function switchProvider(provider, accountId) {
  haptic();
  try {
    const res = await api("POST", botPath("/provider"), { provider, accountId });
    state.overview = res.overview;
    state.models = [];
    document.getElementById("model-list").classList.add("hidden");
    renderOverview();
    toast(res.message || "Provider updated");
  } catch (err) {
    toast(err.message, true);
  }
}

async function loadModels() {
  const btn = document.getElementById("load-models-btn");
  btn.disabled = true;
  btn.textContent = "Loading...";
  try {
    const res = await api("GET", botPath("/models"));
    state.models = res.models || [];
    renderModelList();
    if (state.models.length === 0) toast("No catalog models returned");
  } catch (err) {
    toast(err.message, true);
  } finally {
    btn.disabled = false;
    btn.textContent = "Catalog";
  }
}

function renderModelList() {
  const box = document.getElementById("model-list");
  clear(box);
  const query = document.getElementById("model-search").value.trim().toLowerCase();
  const filtered = state.models.filter((m) =>
    !query || (m.ID || "").toLowerCase().includes(query) || (m.Name || "").toLowerCase().includes(query)
  );
  if (filtered.length === 0) {
    box.classList.add("hidden");
    return;
  }
  box.classList.remove("hidden");
  for (const m of filtered.slice(0, 60)) {
    const item = el("div", "list-item clickable");
    const main = el("div", "list-item-main");
    main.appendChild(el("div", "list-item-title", m.Name || m.ID));
    main.appendChild(el("div", "list-item-sub mono", m.ID));
    item.appendChild(main);
    if (state.overview && state.overview.model === m.ID) {
      item.appendChild(el("span", "badge badge-ok", "Active"));
    }
    item.addEventListener("click", () => setModel(m.ID));
    box.appendChild(item);
  }
}

async function setModel(model) {
  haptic();
  try {
    const res = await api("POST", botPath("/model"), { model });
    state.overview = res.overview;
    renderOverview();
    renderModelList();
    toast(model ? "Model set: " + model : "Using provider default");
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshQueue() {
  try {
    const data = await api("GET", botPath("/queue"));
    const qBox = document.getElementById("queue-list");
    const oBox = document.getElementById("outbox-list");
    const retryBtn = document.getElementById("retry-outbox-btn");
    clear(qBox);
    clear(oBox);

    const queued = data.queued || [];
    if (queued.length === 0) {
      qBox.appendChild(el("div", "empty", "Queue is empty."));
    } else {
      for (const job of queued) {
        const row = el("div", "list-item");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title", "#" + job.id + " · " + (job.source === "schedule" ? "[schedule] " : "") + job.text));
        main.appendChild(el("div", "list-item-sub mono", fmtTime(job.createdAt)));
        const btn = el("button", "btn btn-danger-outline btn-sm", "Cancel");
        btn.type = "button";
        btn.addEventListener("click", async () => {
          haptic();
          try {
            await api("POST", botPath("/queue/" + job.id + "/cancel"));
            toast("Cancelled #" + job.id);
            refreshQueue();
            refreshOverview();
          } catch (err) {
            toast(err.message, true);
          }
        });
        row.appendChild(main);
        row.appendChild(btn);
        qBox.appendChild(row);
      }
    }

    const undelivered = data.undelivered || [];
    if (undelivered.length === 0) {
      retryBtn.classList.add("hidden");
    } else {
      retryBtn.classList.remove("hidden");
      for (const job of undelivered) {
        const row = el("div", "list-item");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title", "Outbox #" + job.id + " (attempts: " + job.deliveryAttempts + ")"));
        main.appendChild(el("div", "list-item-sub", job.deliveryError || "Pending delivery"));
        row.appendChild(main);
        oBox.appendChild(row);
      }
    }
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshSchedules() {
  try {
    const data = await api("GET", botPath("/schedules"));
    const box = document.getElementById("schedule-list");
    clear(box);
    const list = data.schedules || [];
    if (list.length === 0) {
      box.appendChild(el("div", "empty", "No scheduled tasks."));
      return;
    }
    for (const task of list) {
      const card = el("div", "list-item list-item-col");
      const top = el("div", "row gap-sm");
      const main = el("div", "list-item-main");
      main.appendChild(el("div", "list-item-title", task.Name));
      main.appendChild(el("div", "list-item-sub mono", task.ScheduleKind + ": " + task.ScheduleSpec + " (" + task.Timezone + ")"));
      top.appendChild(main);
      top.appendChild(el("span", task.Enabled ? "badge badge-ok" : "badge badge-muted", task.Enabled ? "Active" : "Paused"));
      card.appendChild(top);

      card.appendChild(el("div", "muted small mono mt-sm", (task.Kind === "reminder" ? "Reminder" : "Agent") + " · next: " + fmtTime(task.NextRunAt)));
      const actions = el("div", "row gap-sm mt-sm");
      const toggleBtn = el("button", "btn btn-ghost btn-sm", task.Enabled ? "Pause" : "Resume");
      toggleBtn.type = "button";
      toggleBtn.addEventListener("click", async () => {
        haptic();
        try {
          await api("POST", botPath("/schedules/" + encodeURIComponent(task.ID) + (task.Enabled ? "/pause" : "/resume")));
          toast(task.Enabled ? "Paused" : "Resumed");
          refreshSchedules();
          refreshOverview();
        } catch (err) {
          toast(err.message, true);
        }
      });

      const runsWrap = el("div", "list mt-sm hidden");
      const runsBtn = el("button", "btn btn-ghost btn-sm", "Runs");
      runsBtn.type = "button";
      runsBtn.addEventListener("click", async () => {
        if (!runsWrap.classList.contains("hidden")) {
          runsWrap.classList.add("hidden");
          return;
        }
        try {
          const res = await api("GET", botPath("/schedules/" + encodeURIComponent(task.ID) + "/runs"));
          clear(runsWrap);
          const runs = res.runs || [];
          if (runs.length === 0) {
            runsWrap.appendChild(el("div", "empty", "No runs recorded."));
          } else {
            for (const run of runs.slice(0, 10)) {
              const r = el("div", "activity-row row gap-sm");
              const info = el("span", "flex-1 mono small", run.Status + " · " + fmtTime(run.ScheduledAt) + (run.Error ? " (" + run.Error + ")" : ""));
              r.appendChild(info);
              if (run.Status === "queued" || run.Status === "running") {
                const cBtn = el("button", "btn btn-danger-outline btn-sm", "Cancel");
                cBtn.type = "button";
                cBtn.addEventListener("click", async () => {
                  await api("POST", botPath("/schedules/runs/" + encodeURIComponent(run.ID) + "/cancel"));
                  toast("Cancel requested");
                  runsWrap.classList.add("hidden");
                });
                r.appendChild(cBtn);
              }
              runsWrap.appendChild(r);
            }
          }
          runsWrap.classList.remove("hidden");
        } catch (err) {
          toast(err.message, true);
        }
      });

      const delBtn = el("button", "btn btn-danger-outline btn-sm", "Delete");
      delBtn.type = "button";
      delBtn.addEventListener("click", async () => {
        if (!confirm("Delete schedule " + task.Name + "?")) return;
        haptic();
        try {
          await api("DELETE", botPath("/schedules/" + encodeURIComponent(task.ID)));
          toast("Deleted");
          refreshSchedules();
          refreshOverview();
        } catch (err) {
          toast(err.message, true);
        }
      });

      actions.appendChild(toggleBtn);
      actions.appendChild(runsBtn);
      actions.appendChild(delBtn);
      card.appendChild(actions);
      card.appendChild(runsWrap);
      box.appendChild(card);
    }
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshUsage() {
  try {
    const data = await api("GET", botPath("/usage?period=" + encodeURIComponent(state.usagePeriod)));
    const total = data.selected?.Total || {};
    document.getElementById("u-turns").textContent = total.Turns || 0;
    document.getElementById("u-input").textContent = (total.InputTokens || 0) + " / " + (total.CachedInputTokens || 0);
    document.getElementById("u-output").textContent = (total.OutputTokens || 0) + " / " + (total.ReasoningTokens || 0);
    document.getElementById("u-cost").textContent = "$" + Number(total.Cost || 0).toFixed(4);

    renderUsageChart(data.daily || []);

    const box = document.getElementById("usage-providers");
    clear(box);
    const list = data.selected?.ByProvider || [];
    if (list.length === 0) {
      box.appendChild(el("div", "empty", "No usage recorded in this period."));
    } else {
      for (const p of list) {
        const row = el("div", "list-item");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title", p.Provider));
        main.appendChild(el("div", "list-item-sub mono", (p.Turns || 0) + " turns · in=" + (p.InputTokens || 0) + " · out=" + (p.OutputTokens || 0)));
        row.appendChild(main);
        row.appendChild(el("span", "mono small", "$" + Number(p.Cost || 0).toFixed(4)));
        box.appendChild(row);
      }
    }
  } catch (err) {
    toast(err.message, true);
  }
}

function renderUsageChart(days) {
  const wrap = document.getElementById("usage-chart");
  clear(wrap);
  const hover = document.getElementById("chart-hover");
  if (!days.length) {
    wrap.appendChild(el("div", "empty", "No data."));
    return;
  }
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  const w = 360;
  const h = 130;
  svg.setAttribute("viewBox", "0 0 " + w + " " + h);
  const maxTurns = Math.max(1, ...days.map((d) => d.turns || 0));
  const barW = Math.floor((w - 20) / days.length);
  days.forEach((d, idx) => {
    const val = d.turns || 0;
    const bh = Math.max(val > 0 ? 6 : 2, Math.round((val / maxTurns) * 92));
    const rect = document.createElementNS(ns, "rect");
    rect.setAttribute("x", String(10 + idx * barW + 3));
    rect.setAttribute("y", String(108 - bh));
    rect.setAttribute("width", String(Math.max(4, barW - 6)));
    rect.setAttribute("height", String(bh));
    rect.setAttribute("rx", "3");
    rect.setAttribute("fill", val > 0 ? "var(--accent)" : "var(--border)");
    rect.style.cursor = "pointer";
    rect.addEventListener("click", () => {
      hover.textContent = d.date + " · " + val + " turns · $" + Number(d.cost || 0).toFixed(4);
    });
    svg.appendChild(rect);
    if (idx === 0 || idx === days.length - 1 || idx === Math.floor(days.length / 2)) {
      const label = document.createElementNS(ns, "text");
      label.setAttribute("x", String(10 + idx * barW + barW / 2));
      label.setAttribute("y", "124");
      label.setAttribute("text-anchor", "middle");
      label.setAttribute("font-size", "9");
      label.setAttribute("fill", "var(--muted)");
      label.textContent = d.date.slice(5);
      svg.appendChild(label);
    }
  });
  wrap.appendChild(svg);
}

async function refreshConfigPane() {
  if (state.configTab === "memory") {
    const res = await api("GET", botPath("/memory"));
    document.getElementById("memory-editor").value = res.content || "";
  } else if (state.configTab === "soul") {
    const res = await api("GET", botPath("/soul"));
    document.getElementById("soul-editor").value = res.soul || "";
  } else if (state.configTab === "skills") {
    const res = await api("GET", botPath("/skills"));
    const box = document.getElementById("skills-list");
    clear(box);
    const docs = res.skills || [];
    if (docs.length === 0) {
      box.appendChild(el("div", "empty", "No skills yet."));
    } else {
      for (const doc of docs) {
        const row = el("div", "list-item clickable");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title mono", doc.name));
        main.appendChild(el("div", "list-item-sub", doc.description || ""));
        row.appendChild(main);
        row.appendChild(el("span", "badge badge-muted", doc.source || "bot"));
        row.addEventListener("click", () => openSkillEditor(doc.name));
        box.appendChild(row);
      }
    }
  } else if (state.configTab === "mcp") {
    const res = await api("GET", botPath("/mcp"));
    const box = document.getElementById("mcp-list");
    clear(box);
    const servers = res.servers || [];
    if (servers.length === 0) {
      box.appendChild(el("div", "empty", "No MCP servers configured."));
    } else {
      for (const srv of servers) {
        const row = el("div", "list-item");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title mono", srv.name));
        const envKeys = srv.env ? Object.keys(srv.env).join(", ") : "";
        main.appendChild(el("div", "list-item-sub mono", srv.command + (srv.args?.length ? " " + srv.args.join(" ") : "") + (envKeys ? " · env: " + envKeys : "")));
        const del = el("button", "btn btn-danger-outline btn-sm", "Delete");
        del.type = "button";
        del.addEventListener("click", async () => {
          await api("DELETE", botPath("/mcp/" + encodeURIComponent(srv.name)));
          toast("Deleted " + srv.name);
          refreshConfigPane();
        });
        row.appendChild(main);
        row.appendChild(del);
        box.appendChild(row);
      }
    }
  }
}

async function openSkillEditor(name) {
  try {
    const doc = await api("GET", botPath("/skills/" + encodeURIComponent(name)));
    state.editingSkill = name;
    document.getElementById("skill-editor-title").textContent = name + " (" + (doc.source || "bot") + ")";
    document.getElementById("skill-editor").value = doc.content || "";
    document.getElementById("delete-skill-btn").classList.toggle("hidden", doc.source !== "bot");
    document.getElementById("skill-editor-wrap").classList.remove("hidden");
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshFiles(dir) {
  try {
    const data = await api("GET", botPath("/files?path=" + encodeURIComponent(dir || "")));
    state.currentDir = data.path || "";
    document.getElementById("file-breadcrumb").textContent = "/" + state.currentDir;
    document.getElementById("file-up-btn").classList.toggle("hidden", !state.currentDir);
    const box = document.getElementById("file-list");
    clear(box);
    const entries = data.entries || [];
    if (entries.length === 0) {
      box.appendChild(el("div", "empty", "Directory is empty."));
      return;
    }
    for (const entry of entries) {
      const row = el("div", "list-item clickable");
      const main = el("div", "list-item-main");
      main.appendChild(el("div", "list-item-title mono", (entry.isDir ? "[DIR] " : "") + entry.name));
      row.appendChild(main);
      if (!entry.isDir) {
        row.appendChild(el("span", "muted small num", fmtBytes(entry.size || 0)));
      }
      row.addEventListener("click", () => {
        if (entry.isDir) {
          refreshFiles(entry.path);
        } else {
          previewFile(entry.path);
        }
      });
      box.appendChild(row);
    }
  } catch (err) {
    toast(err.message, true);
  }
}

async function previewFile(path) {
  try {
    const data = await api("GET", botPath("/files/preview?path=" + encodeURIComponent(path)));
    state.previewPath = path;
    document.getElementById("file-preview-name").textContent = path + (data.truncated ? " (truncated)" : "");
    document.getElementById("file-preview-body").textContent = data.binary ? "Binary file (" + fmtBytes(data.size || 0) + ")" : (data.content || "");
    document.getElementById("file-preview-card").classList.remove("hidden");
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshSystem() {
  if (!state.isManager) return;
  try {
    const botsRes = await api("GET", "/api/manager/bots");
    const box = document.getElementById("sys-bots-list");
    clear(box);
    const switcher = document.getElementById("bot-switcher");
    clear(switcher);
    for (const b of (botsRes.bots || [])) {
      const opt = el("option", "", b.id);
      opt.value = b.id;
      if (b.id === state.botId) opt.selected = true;
      switcher.appendChild(opt);

      const row = el("div", "list-item list-item-col");
      const top = el("div", "row gap-sm");
      const main = el("div", "list-item-main");
      main.appendChild(el("div", "list-item-title", b.name + " (" + b.id + ")"));
      main.appendChild(el("div", "list-item-sub mono", b.provider + (b.model ? " · " + b.model : "") + (b.error ? " · " + b.error : "")));
      top.appendChild(main);
      const cls = b.state === "running" ? "badge-ok" : b.state === "failed" ? "badge-fail" : "badge-muted";
      top.appendChild(el("span", "badge " + cls, b.state));
      row.appendChild(top);
      const actions = el("div", "row gap-sm mt-sm");
      const restart = el("button", "btn btn-ghost btn-sm", "Restart");
      restart.type = "button";
      restart.addEventListener("click", async () => {
        haptic();
        try {
          await api("POST", "/api/manager/bots/" + encodeURIComponent(b.id) + "/restart");
          toast("Restarted " + b.id);
          refreshSystem();
        } catch (err) { toast(err.message, true); }
      });
      const stop = el("button", "btn btn-danger-outline btn-sm", "Stop");
      stop.type = "button";
      stop.addEventListener("click", async () => {
        haptic();
        try {
          await api("POST", "/api/manager/bots/" + encodeURIComponent(b.id) + "/stop");
          toast("Stopped " + b.id);
          refreshSystem();
        } catch (err) { toast(err.message, true); }
      });
      actions.appendChild(restart);
      actions.appendChild(stop);
      row.appendChild(actions);
      box.appendChild(row);
    }

    const gRes = await api("GET", "/api/manager/skills/global");
    const gBox = document.getElementById("global-skills-list");
    clear(gBox);
    const gSkills = gRes.skills || [];
    if (gSkills.length === 0) {
      gBox.appendChild(el("div", "empty", "No global skills."));
    } else {
      for (const doc of gSkills) {
        const row = el("div", "list-item clickable");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title mono", doc.name));
        main.appendChild(el("div", "list-item-sub", doc.description || ""));
        row.appendChild(main);
        row.addEventListener("click", async () => {
          const full = await api("GET", "/api/manager/skills/global/" + encodeURIComponent(doc.name));
          state.editingGlobalSkill = doc.name;
          document.getElementById("global-skill-name").value = doc.name;
          document.getElementById("global-skill-editor").value = full.content || "";
          document.getElementById("delete-global-skill-btn").classList.remove("hidden");
          document.getElementById("global-skill-editor-wrap").classList.remove("hidden");
        });
        gBox.appendChild(row);
      }
    }
  } catch (err) {
    toast(err.message, true);
  }
}

async function runDoctor() {
  const btn = document.getElementById("sys-doctor-btn");
  btn.disabled = true;
  try {
    const res = await api("GET", "/api/manager/doctor");
    const box = document.getElementById("sys-doctor-list");
    clear(box);
    for (const c of (res.checks || [])) {
      const row = el("div", "list-item");
      const main = el("div", "list-item-main");
      main.appendChild(el("div", "list-item-title mono", c.area));
      main.appendChild(el("div", "list-item-sub", c.message));
      const cls = c.level === "OK" ? "badge-ok" : c.level === "WARN" ? "badge-warn" : "badge-fail";
      row.appendChild(main);
      row.appendChild(el("span", "badge " + cls, c.level));
      box.appendChild(row);
    }
  } catch (err) {
    toast(err.message, true);
  } finally {
    btn.disabled = false;
  }
}

function switchView(name) {
  document.querySelectorAll(".view").forEach((v) => v.classList.add("hidden"));
  document.getElementById("view-" + name).classList.remove("hidden");
  document.querySelectorAll(".tab-btn").forEach((b) => b.classList.toggle("active", b.dataset.view === name));
  if (name === "overview") { refreshOverview(); refreshQueue(); }
  else if (name === "schedules") refreshSchedules();
  else if (name === "usage") refreshUsage();
  else if (name === "config") refreshConfigPane().catch((e) => toast(e.message, true));
  else if (name === "files") refreshFiles(state.currentDir);
  else if (name === "system") refreshSystem();
}

function bindUI() {
  document.querySelectorAll(".tab-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      haptic();
      switchView(btn.dataset.view);
    });
  });
  document.getElementById("refresh-btn").addEventListener("click", () => {
    const active = document.querySelector(".tab-btn.active")?.dataset.view || "overview";
    switchView(active);
  });
  document.getElementById("bot-switcher").addEventListener("change", (ev) => {
    state.botId = ev.target.value;
    state.currentDir = "";
    state.models = [];
    state.activity = [];
    renderActivity();
    document.getElementById("file-preview-card").classList.add("hidden");
    document.getElementById("skill-editor-wrap").classList.add("hidden");
    connectSSE();
    switchView("overview");
  });
  document.getElementById("stop-btn").addEventListener("click", async () => {
    haptic();
    try {
      await api("POST", botPath("/stop"));
      toast("Stop requested");
      refreshOverview();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("load-models-btn").addEventListener("click", loadModels);
  document.getElementById("model-search").addEventListener("input", renderModelList);
  document.getElementById("apply-model-btn").addEventListener("click", () => setModel(document.getElementById("model-search").value.trim()));
  document.getElementById("default-model-btn").addEventListener("click", () => {
    document.getElementById("model-search").value = "";
    setModel("");
  });
  document.getElementById("retry-outbox-btn").addEventListener("click", async () => {
    await api("POST", botPath("/outbox/retry"));
    toast("Retry triggered");
    refreshQueue();
  });
  document.getElementById("clear-log-btn").addEventListener("click", () => {
    state.activity = [];
    renderActivity();
  });
  document.getElementById("clear-history-btn").addEventListener("click", async () => {
    if (!confirm("Clear conversation history and provider session?")) return;
    try {
      const res = await api("POST", botPath("/clear"), { reset: false });
      toast(res.message || "Cleared");
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("reset-memory-btn").addEventListener("click", async () => {
    if (!confirm("Reset conversation history and MEMORY.md to default?")) return;
    try {
      const res = await api("POST", botPath("/clear"), { reset: true });
      toast(res.message || "Reset");
    } catch (err) { toast(err.message, true); }
  });

  // Schedule form
  const picker = document.getElementById("weekday-picker");
  for (const day of WEEKDAYS) {
    const p = el("button", "pill" + (state.selectedWeekdays.has(day) ? " active" : ""), day);
    p.type = "button";
    p.addEventListener("click", () => {
      if (state.selectedWeekdays.has(day)) state.selectedWeekdays.delete(day);
      else state.selectedWeekdays.add(day);
      p.classList.toggle("active", state.selectedWeekdays.has(day));
    });
    picker.appendChild(p);
  }
  const syncSchFields = () => {
    const t = document.getElementById("sch-type").value;
    document.getElementById("sch-weekly-days").classList.toggle("hidden", t !== "weekly");
    document.getElementById("sch-time-field").classList.toggle("hidden", t !== "daily" && t !== "weekly");
    document.getElementById("sch-once-field").classList.toggle("hidden", t !== "once");
    document.getElementById("sch-interval-field").classList.toggle("hidden", t !== "interval");
    const kind = document.getElementById("sch-kind").value;
    document.getElementById("sch-payload-label").textContent = kind === "reminder" ? "Reminder Text" : "Agent Prompt";
  };
  document.getElementById("sch-type").addEventListener("change", syncSchFields);
  document.getElementById("sch-kind").addEventListener("change", syncSchFields);
  document.getElementById("toggle-sch-form-btn").addEventListener("click", () => {
    if (state.overview?.timezone) document.getElementById("sch-tz").value = state.overview.timezone;
    document.getElementById("sch-form").classList.toggle("hidden");
  });
  document.getElementById("cancel-sch-form-btn").addEventListener("click", () => {
    document.getElementById("sch-form").classList.add("hidden");
  });
  document.getElementById("sch-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const t = document.getElementById("sch-type").value;
    let scheduleKind = "calendar";
    let scheduleSpec = "";
    if (t === "daily") {
      scheduleSpec = "daily " + document.getElementById("sch-time").value.trim();
    } else if (t === "weekly") {
      const days = WEEKDAYS.filter((d) => state.selectedWeekdays.has(d)).join(",");
      scheduleSpec = "weekly " + days + " " + document.getElementById("sch-time").value.trim();
    } else if (t === "once") {
      scheduleKind = "once";
      scheduleSpec = document.getElementById("sch-at").value.trim();
    } else {
      scheduleKind = "interval";
      scheduleSpec = document.getElementById("sch-every").value.trim();
    }
    try {
      await api("POST", botPath("/schedules"), {
        kind: document.getElementById("sch-kind").value,
        name: document.getElementById("sch-name").value.trim(),
        payload: document.getElementById("sch-payload").value.trim(),
        scheduleKind,
        scheduleSpec,
        timezone: document.getElementById("sch-tz").value.trim(),
        misfirePolicy: document.getElementById("sch-misfire").value,
      });
      document.getElementById("sch-form").reset();
      document.getElementById("sch-form").classList.add("hidden");
      toast("Schedule created");
      refreshSchedules();
      refreshOverview();
    } catch (err) { toast(err.message, true); }
  });

  // Usage period tabs
  document.querySelectorAll("#usage-periods .seg-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll("#usage-periods .seg-btn").forEach((b) => b.classList.remove("active"));
      btn.classList.add("active");
      state.usagePeriod = btn.dataset.period;
      refreshUsage();
    });
  });

  // Config subtabs
  document.querySelectorAll("#config-tabs .seg-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll("#config-tabs .seg-btn").forEach((b) => b.classList.remove("active"));
      btn.classList.add("active");
      state.configTab = btn.dataset.sub;
      document.querySelectorAll(".cfg-pane").forEach((p) => p.classList.add("hidden"));
      document.getElementById("cfg-" + state.configTab).classList.remove("hidden");
      refreshConfigPane().catch((e) => toast(e.message, true));
    });
  });
  document.getElementById("save-memory-btn").addEventListener("click", async () => {
    try {
      await api("PUT", botPath("/memory"), { content: document.getElementById("memory-editor").value });
      toast("MEMORY.md saved");
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("save-soul-btn").addEventListener("click", async () => {
    try {
      await api("PUT", botPath("/soul"), { soul: document.getElementById("soul-editor").value });
      toast("Soul saved and reloaded");
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("new-skill-btn").addEventListener("click", () => {
    const name = document.getElementById("skill-name-input").value.trim();
    if (!name) { toast("Enter a skill name first", true); return; }
    state.editingSkill = name;
    document.getElementById("skill-editor-title").textContent = name + " (new private)";
    document.getElementById("skill-editor").value = "---\nname: " + name + "\ndescription: Describe when to use this skill\n---\n\n# " + name + "\n\nInstructions here.\n";
    document.getElementById("delete-skill-btn").classList.add("hidden");
    document.getElementById("skill-editor-wrap").classList.remove("hidden");
  });
  document.getElementById("save-skill-btn").addEventListener("click", async () => {
    if (!state.editingSkill) return;
    try {
      await api("PUT", botPath("/skills/" + encodeURIComponent(state.editingSkill)), { content: document.getElementById("skill-editor").value });
      toast("Skill saved");
      document.getElementById("skill-editor-wrap").classList.add("hidden");
      refreshConfigPane();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("delete-skill-btn").addEventListener("click", async () => {
    if (!state.editingSkill || !confirm("Delete private skill " + state.editingSkill + "?")) return;
    try {
      await api("DELETE", botPath("/skills/" + encodeURIComponent(state.editingSkill)));
      toast("Skill deleted");
      document.getElementById("skill-editor-wrap").classList.add("hidden");
      refreshConfigPane();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("close-skill-btn").addEventListener("click", () => {
    document.getElementById("skill-editor-wrap").classList.add("hidden");
  });

  document.getElementById("mcp-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const name = document.getElementById("mcp-name").value.trim();
    const command = document.getElementById("mcp-cmd").value.trim();
    const argsRaw = document.getElementById("mcp-args").value.trim();
    const args = argsRaw ? argsRaw.split(/\s+/) : [];
    const envRaw = document.getElementById("mcp-env").value.trim();
    const env = {};
    if (envRaw) {
      for (const line of envRaw.split("\n")) {
        const idx = line.indexOf("=");
        if (idx > 0) env[line.slice(0, idx).trim()] = line.slice(idx + 1).trim();
      }
    }
    try {
      await api("POST", botPath("/mcp"), { name, command, args, env });
      document.getElementById("mcp-form").reset();
      toast("MCP server added");
      refreshConfigPane();
    } catch (err) { toast(err.message, true); }
  });

  // Files
  document.getElementById("file-up-btn").addEventListener("click", () => {
    const parts = state.currentDir.split("/").filter(Boolean);
    parts.pop();
    refreshFiles(parts.join("/"));
  });
  document.getElementById("file-close-btn").addEventListener("click", () => {
    document.getElementById("file-preview-card").classList.add("hidden");
  });
  document.getElementById("file-send-btn").addEventListener("click", async () => {
    if (!state.previewPath) return;
    try {
      await api("POST", botPath("/files/send"), { path: state.previewPath });
      toast("Sent to Telegram chat");
    } catch (err) { toast(err.message, true); }
  });

  // System (manager)
  document.getElementById("sys-reload-btn").addEventListener("click", async () => {
    try {
      await api("POST", "/api/manager/reload");
      toast("Reloaded");
      refreshSystem();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("sys-doctor-btn").addEventListener("click", runDoctor);
  document.getElementById("new-global-skill-btn").addEventListener("click", () => {
    state.editingGlobalSkill = "";
    document.getElementById("global-skill-name").value = "";
    document.getElementById("global-skill-editor").value = "---\nname: my-skill\ndescription: Describe this shared skill\n---\n\n# My Skill\n\nInstructions here.\n";
    document.getElementById("delete-global-skill-btn").classList.add("hidden");
    document.getElementById("global-skill-editor-wrap").classList.remove("hidden");
  });
  document.getElementById("save-global-skill-btn").addEventListener("click", async () => {
    const name = document.getElementById("global-skill-name").value.trim();
    if (!name) { toast("Name is required", true); return; }
    try {
      await api("PUT", "/api/manager/skills/global/" + encodeURIComponent(name), { content: document.getElementById("global-skill-editor").value });
      toast("Global skill saved");
      document.getElementById("global-skill-editor-wrap").classList.add("hidden");
      refreshSystem();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("delete-global-skill-btn").addEventListener("click", async () => {
    const name = state.editingGlobalSkill || document.getElementById("global-skill-name").value.trim();
    if (!name || !confirm("Delete global skill " + name + "?")) return;
    try {
      await api("DELETE", "/api/manager/skills/global/" + encodeURIComponent(name));
      toast("Global skill deleted");
      document.getElementById("global-skill-editor-wrap").classList.add("hidden");
      refreshSystem();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("close-global-skill-btn").addEventListener("click", () => {
    document.getElementById("global-skill-editor-wrap").classList.add("hidden");
  });
}

async function init() {
  if (tg) {
    tg.ready();
    tg.expand();
  }
  const params = new URLSearchParams(window.location.search);
  const botId = params.get("bot") || "";
  const initData = tg?.initData || "";
  if (!botId || !initData) {
    showGate("Open this dashboard from your Telegram Bot using /panel or the Dashboard button.");
    return;
  }
  try {
    const resp = await fetch("/api/auth", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ botId, initData }),
    });
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      showGate(data.error || "Authentication failed.");
      return;
    }
    state.token = data.token;
    state.botId = data.botId;
    state.homeBotId = data.botId;
    state.isManager = Boolean(data.isManager);
    document.getElementById("gate").classList.add("hidden");
    document.getElementById("app").classList.remove("hidden");
    if (state.isManager) {
      document.getElementById("tab-system").classList.remove("hidden");
      document.getElementById("bot-switcher").classList.remove("hidden");
      refreshSystem();
    }
    bindUI();
    renderActivity();
    await refreshOverview();
    await refreshQueue();
    connectSSE();
  } catch (err) {
    showGate("Connection failed: " + err.message);
  }
}

init();
