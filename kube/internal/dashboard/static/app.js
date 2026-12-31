// sax k dashboard. Plain DOM, no build step. Text from the cluster is
// always set as textContent, never parsed as HTML.
"use strict";

const $ = (id) => document.getElementById(id);
const state = { ns: localStorage.getItem("saxk.ns") || "", page: "overview", arg: [], timer: 0 };

function el(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "on") for (const [ev, f] of Object.entries(v)) e.addEventListener(ev, f);
    else if (v !== undefined && v !== null && v !== false) e.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids.flat()) if (k !== null && k !== undefined) e.append(k instanceof Node ? k : String(k));
  return e;
}

async function failure(res) {
  const text = await res.text();
  try { return new Error(JSON.parse(text).error || text); } catch { return new Error(text || res.statusText); }
}

async function api(path, params) {
  const q = new URLSearchParams(params || {});
  const res = await fetch(path + (q.toString() ? "?" + q : ""), { credentials: "same-origin" });
  if (!res.ok) throw await failure(res);
  const type = res.headers.get("Content-Type") || "";
  return type.startsWith("application/json") ? res.json() : res.text();
}

async function act(path, body) {
  const res = await fetch(path, {
    method: "POST", credentials: "same-origin",
    headers: { "Content-Type": "application/json", "X-Sax-Dashboard": "1" },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw await failure(res);
}

function age(t) {
  if (!t || t.startsWith("0001")) return "";
  const s = Math.max(0, (Date.now() - Date.parse(t)) / 1000);
  if (s < 120) return Math.round(s) + "s";
  if (s < 7200) return Math.round(s / 60) + "m";
  if (s < 172800) return Math.round(s / 3600) + "h";
  return Math.round(s / 86400) + "d";
}

function bytes(n) {
  const u = ["B", "Ki", "Mi", "Gi", "Ti"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return n.toFixed(i ? 1 : 0) + u[i];
}

const toneOf = (s) => /^(Running|Ready|Available|Complete|Bound|Succeeded|Active|Normal)/.test(s) ? "ok"
  : /(Pending|Rolling|Progress|Terminating|Suspended|Warning|ContainerCreating)/.test(s) ? "warn"
  : /(Fail|Err|BackOff|NotReady|Unavailable|Stalled|OOM|Lost)/.test(s) ? "bad" : "";
const status = (s) => el("span", { class: toneOf(s) }, s);
const refName = (r) => (r.namespace ? r.namespace + "/" : "") + r.name;

// table renders rows with columns [label, cell(row), {num}].
function table(label, cols, rows) {
  if (!rows.length) return el("p", { class: "muted" }, "None.");
  return el("div", { class: "wrap" }, el("table", {},
    el("caption", { class: "skip" }, label),
    el("thead", {}, el("tr", {}, cols.map((c) => el("th", { scope: "col" }, c[0])))),
    el("tbody", {}, rows.map((r) => el("tr", {}, cols.map((c) => {
      const v = c[1](r);
      return el("td", { class: (c[2] && c[2].num ? "num" : "") + (c[0] === "" ? "actions" : "") || null }, v);
    })))),
  ));
}

// The dialog: YAML, logs and confirmations share it.
let onClose = null;
function openDialog(title, body, actions) {
  const d = $("dlg");
  if (d.open) {
    const f = onClose;
    onClose = null;
    if (f) f();
    d.close();
  }
  $("dlg-title").textContent = title;
  $("dlg-body").replaceChildren(body);
  $("dlg-actions").replaceChildren(...(actions || []));
  d.showModal();
}
$("dlg").addEventListener("close", () => { if (onClose) { const f = onClose; onClose = null; f(); } });
$("dlg-close").addEventListener("click", () => $("dlg").close());

function confirmAction(question, verb, run) {
  const err = el("p", { class: "error", role: "alert", hidden: true });
  const yes = el("button", { type: "button", class: "primary", on: { click: async () => {
    yes.disabled = true;
    try { await run(); $("dlg").close(); reload(); } catch (e) { err.hidden = false; err.textContent = e.message; yes.disabled = false; }
  } } }, verb);
  const no = el("button", { type: "button", on: { click: () => $("dlg").close() } }, "Cancel");
  openDialog("Confirm", el("div", {}, el("p", {}, question), err), [no, yes]);
  no.focus();
}

async function showYAML(ref) {
  const pre = el("pre", { tabindex: "0", "aria-label": "YAML" }, "Loading…");
  openDialog(ref.resource + " " + refName(ref), pre);
  try { pre.textContent = await api("/api/object", ref); } catch (e) { pre.textContent = e.message; pre.className = "bad"; }
}

const maxLogChunks = 5000;

function showLogs(pod) {
  const pre = el("pre", { tabindex: "0", "aria-label": "Log", "aria-live": "off" });
  const pick = el("select", { "aria-label": "Container" }, pod.containers.map((c) => el("option", { value: c }, c)));
  const follow = el("input", { type: "checkbox", id: "follow", checked: true });
  let ctl = null;
  async function start() {
    if (ctl) ctl.abort();
    ctl = new AbortController();
    pre.textContent = "";
    const q = new URLSearchParams({ ns: pod.ref.namespace, pod: pod.ref.name, container: pick.value, follow: follow.checked ? "1" : "0" });
    try {
      const res = await fetch("/api/logs?" + q, { signal: ctl.signal, credentials: "same-origin" });
      if (!res.ok) throw await failure(res);
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        const box = $("dlg-body");
        const stick = box.scrollHeight - box.scrollTop - box.clientHeight < 40;
        pre.append(value);
        while (pre.childNodes.length > maxLogChunks) pre.firstChild.remove(); // keep the page light
        if (stick) box.scrollTop = box.scrollHeight;
      }
    } catch (e) { if (e.name !== "AbortError") pre.append("\n" + e.message); }
  }
  pick.addEventListener("change", start);
  follow.addEventListener("change", start);
  const bar = el("div", {}, el("label", {}, "Container ", pick), " ", el("label", { for: "follow" }, follow, " Follow"));
  openDialog("Logs of " + refName(pod.ref), el("div", {}, bar, el("hr"), pre));
  onClose = () => ctl && ctl.abort();
  start();
}

const btn = (label, aria, f, cls) => el("button", { type: "button", "aria-label": aria, class: cls, on: { click: f } }, label);
const yamlBtn = (r) => btn("YAML", "YAML of " + refName(r), () => showYAML(r));
const delBtn = (r, what) => btn("Delete", "Delete " + refName(r), () =>
  confirmAction(`Delete ${what || r.resource} ${refName(r)}?`, "Delete", () => act("/api/delete", { ref: r })), "danger");

function scaleBtns(w) {
  const go = (n) => confirmAction(`Scale ${w.kind} ${refName(w.ref)} from ${w.replicas} to ${n} replicas?`, "Scale",
    () => act("/api/scale", { ref: w.ref, replicas: n }));
  return [
    btn("−", "Scale down " + refName(w.ref), () => go(w.replicas - 1)),
    btn("+", "Scale up " + refName(w.ref), () => go(w.replicas + 1)),
  ];
}

// The pages: what they show and the kinds whose changes reload them.
const pages = {
  overview: { title: "Overview", kinds: ["nodes", "pods", "namespaces", "jobs"], async render() {
    const o = await api("/api/overview");
    const cards = el("div", { class: "cards" }, o.nodes.map((n) => {
      const meter = (used, cap, fmt, what) => used === undefined ? el("p", { class: "muted" }, what + ": no metrics")
        : [el("div", {}, `${what} ${fmt(used)} of ${fmt(cap)}`),
          el("div", { class: "meter", role: "meter", "aria-label": what + " of " + n.ref.name,
            "aria-valuemin": "0", "aria-valuemax": String(cap), "aria-valuenow": String(used) },
          el("span", { style: null, "data-w": Math.min(100, cap ? (100 * used) / cap : 0) }))];
      return el("section", { class: "card", "aria-label": "Node " + n.ref.name },
        el("h3", {}, n.ref.name, " ", status(n.status)),
        el("p", { class: "muted" }, [n.roles.join(", ") || "node", n.address, n.version].filter(Boolean).join(" · ")),
        meter(n.cpu, n.cpuCapacity, (m) => (m / 1000).toFixed(2), "CPU"),
        meter(n.memory, n.memoryCapacity, bytes, "Memory"),
        el("p", {}, `${n.pods} pods`));
    }));
    const phases = Object.entries(o.podPhases).map(([p, c]) => `${c} ${p}`).join(", ") || "no pods";
    return [
      el("h3", {}, `Nodes (${o.nodes.filter((n) => n.ready).length} of ${o.nodes.length} ready)`), cards,
      o.metricsError ? el("p", { class: "muted" }, "CPU and memory: " + o.metricsError) : null,
      el("h3", {}, "Problems"),
      table("Problems", [["Kind", (p) => status(p.kind)], ["Object", (p) => p.object], ["Container", (p) => p.container || ""],
        ["Reason", (p) => p.reason || ""], ["Message", (p) => p.message || ""]], o.problems),
      el("h3", {}, "Pods"), el("p", {}, phases),
      el("h3", {}, "Namespaces"),
      table("Namespaces", [["Name", (n) => n.name], ["Status", (n) => status(n.status)]], o.namespaces),
    ];
  } },
  workloads: { title: "Workloads", kinds: ["deployments", "statefulsets", "daemonsets", "jobs", "cronjobs"], async render() {
    const rows = await api("/api/workloads", { ns: state.ns });
    return table("Workloads", [["Kind", (w) => w.kind], ["Namespace", (w) => w.ref.namespace], ["Name", (w) => w.ref.name],
      ["Ready", (w) => w.ready], ["Status", (w) => status(w.status)], ["Images", (w) => w.images.join(", ")],
      ["Age", (w) => age(w.created)],
      ["", (w) => [w.scalable ? scaleBtns(w) : null,
        w.restartable ? btn("Restart", "Restart " + refName(w.ref), () => confirmAction(
          `Restart the pods of ${w.kind} ${refName(w.ref)} (rollout restart)?`, "Restart", () => act("/api/restart", { ref: w.ref }))) : null,
        yamlBtn(w.ref), delBtn(w.ref, w.kind)]]], rows);
  } },
  pods: { title: "Pods", kinds: ["pods"], async render() {
    const rows = await api("/api/pods", { ns: state.ns });
    return table("Pods", [["Namespace", (p) => p.ref.namespace], ["Name", (p) => p.ref.name], ["Ready", (p) => p.ready],
      ["Status", (p) => status(p.status)], ["Restarts", (p) => p.restarts, { num: true }], ["Node", (p) => p.node],
      ["IP", (p) => p.ip], ["Age", (p) => age(p.created)],
      ["", (p) => [btn("Logs", "Logs of " + refName(p.ref), () => showLogs(p)), yamlBtn(p.ref), delBtn(p.ref, "pod")]]], rows);
  } },
  network: { title: "Services and ingresses", kinds: ["services", "ingresses"], async render() {
    const [svcs, ings] = await Promise.all([api("/api/services", { ns: state.ns }), api("/api/ingresses", { ns: state.ns })]);
    return [el("h3", {}, "Services"),
      table("Services", [["Namespace", (s) => s.ref.namespace], ["Name", (s) => s.ref.name], ["Type", (s) => s.type],
        ["Cluster IP", (s) => s.clusterIP], ["External", (s) => s.external.join(", ")], ["Ports", (s) => s.ports.join(", ")],
        ["Age", (s) => age(s.created)], ["", (s) => [yamlBtn(s.ref), delBtn(s.ref, "service")]]], svcs),
      el("h3", {}, "Ingresses"),
      table("Ingresses", [["Namespace", (i) => i.ref.namespace], ["Name", (i) => i.ref.name], ["Class", (i) => i.class],
        ["Rules", (i) => i.rules.join("\n")], ["Address", (i) => i.address.join(", ")], ["TLS", (i) => (i.tls ? "yes" : "")],
        ["Age", (i) => age(i.created)], ["", (i) => [yamlBtn(i.ref), delBtn(i.ref, "ingress")]]], ings)];
  } },
  storage: { title: "Persistent volume claims", kinds: ["persistentvolumeclaims"], async render() {
    const rows = await api("/api/claims", { ns: state.ns });
    return table("Claims", [["Namespace", (c) => c.ref.namespace], ["Name", (c) => c.ref.name], ["Status", (c) => status(c.status)],
      ["Volume", (c) => c.volume], ["Capacity", (c) => c.capacity], ["Access", (c) => c.accessModes.join(", ")],
      ["Class", (c) => c.storageClass], ["Age", (c) => age(c.created)], ["", (c) => [yamlBtn(c.ref), delBtn(c.ref, "claim")]]], rows);
  } },
  events: { title: "Events", kinds: ["events"], async render() {
    const rows = await api("/api/events", { ns: state.ns });
    return table("Events", [["Last", (e) => age(e.last)], ["Type", (e) => status(e.type)], ["Namespace", (e) => e.ref.namespace],
      ["Object", (e) => e.object], ["Reason", (e) => e.reason], ["Message", (e) => e.message], ["Count", (e) => e.count, { num: true }]], rows);
  } },
  crds: { title: "Custom resources", kinds: ["customresourcedefinitions"], async render() {
    const rows = await api("/api/crds");
    return table("Custom resource definitions", [
      ["Kind", (c) => el("a", { href: `#/custom/${c.group}/${c.resource}` }, c.kind)], ["Group", (c) => c.group],
      ["Version", (c) => c.version], ["Scope", (c) => (c.namespaced ? "Namespaced" : "Cluster")], ["Age", (c) => age(c.created)],
      ["", (c) => yamlBtn({ group: "apiextensions.k8s.io", version: "v1", resource: "customresourcedefinitions", name: c.name })]], rows);
  } },
  custom: { title: "Custom resources", kinds: ["customresourcedefinitions"], async render() {
    const [group, resource] = state.arg;
    const t = await api("/api/custom", { group, resource, ns: state.ns });
    $("title").textContent = t.kind + " (" + resource + "." + group + ")";
    return table(t.kind, [["Namespace", (r) => r.ref.namespace || ""], ["Name", (r) => r.ref.name],
      ...t.columns.map((c, i) => [c.name, (r) => (c.type === "date" ? age(r.cells[i]) : r.cells[i])]),
      ["Age", (r) => age(r.created)], ["", (r) => [yamlBtn(r.ref), delBtn(r.ref, t.kind)]]], t.rows);
  } },
};

let loading = 0;
async function reload() {
  const page = pages[state.page] || pages.overview;
  const n = ++loading;
  const content = $("content");
  content.setAttribute("aria-busy", "true");
  try {
    const out = await page.render();
    if (n !== loading) return;
    $("error").hidden = true;
    content.replaceChildren(...[out].flat(2).filter(Boolean));
    for (const s of content.querySelectorAll(".meter > span")) s.style.width = s.dataset.w + "%";
  } catch (e) {
    if (n !== loading) return;
    $("error").hidden = false;
    $("error").textContent = e.message;
  } finally {
    if (n === loading) content.setAttribute("aria-busy", "false");
  }
}

function route() {
  const parts = (location.hash.replace(/^#\/?/, "") || "overview").split("/").map(decodeURIComponent);
  state.page = pages[parts[0]] ? parts[0] : "overview";
  state.arg = parts.slice(1);
  $("title").textContent = pages[state.page].title;
  for (const a of document.querySelectorAll("#nav a")) {
    const here = a.getAttribute("href") === "#/" + state.page || (state.page === "custom" && a.getAttribute("href") === "#/crds");
    if (here) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  }
  $("content").replaceChildren();
  reload();
}

function later() {
  clearTimeout(state.timer);
  state.timer = setTimeout(reload, 300);
}

function live() {
  const es = new EventSource("/api/watch");
  es.onopen = () => { $("live").textContent = "Live"; $("live").className = "live on"; };
  es.onerror = () => { $("live").textContent = "Reconnecting…"; $("live").className = "live"; };
  es.addEventListener("change", (ev) => {
    const kinds = JSON.parse(ev.data).kinds;
    if ($("dlg").open) return; // do not move the page under a dialog
    if (pages[state.page].kinds.some((k) => kinds.includes(k))) later();
    if (kinds.includes("namespaces")) namespaces();
  });
}

async function namespaces() {
  try {
    const names = await api("/api/namespaces");
    const sel = $("ns");
    sel.replaceChildren(el("option", { value: "" }, "All namespaces"), ...names.map((n) => el("option", { value: n }, n)));
    sel.value = names.includes(state.ns) ? state.ns : "";
  } catch { /* the pages show the API's refusal */ }
}

$("ns").addEventListener("change", (e) => {
  state.ns = e.target.value;
  localStorage.setItem("saxk.ns", state.ns);
  reload();
});
window.addEventListener("hashchange", route);
setInterval(() => { if (state.page === "overview" && !$("dlg").open) reload(); }, 15000); // metrics have no watch
namespaces();
route();
live();
