const POLL_MS = 5000;
const REACHABILITY = ["icmp", "tsping"];
const PREVIEW_MS = 300;
const FIELDS = [
  "name", "addr", "site", "parent", "network", "insecure_tls", "http_headers", "checks",
  "interval", "timeout", "fail_threshold", "recover_threshold", "flap_limit", "flap_window",
];
const INT_FIELDS = new Set(["fail_threshold", "recover_threshold", "flap_limit"]);

const $ = (selector, root = document) => root.querySelector(selector);
const $$ = (selector, root = document) => [...root.querySelectorAll(selector)];

const app = {
  monitors: [], routes: [], sinks: [], signature: "", editing: null, deleting: null, probeSave: null,
  lastOk: true, peers: [], pickedName: "", checks: [], routingGen: 0, routingTouched: false,
  previewGen: 0, previewTimer: 0, routeEditing: null, routeDeleting: null, me: null,
  silencing: null,
};

async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  let data = null;
  if (res.status !== 204) {
    try {
      data = await res.json();
    } catch {
      data = null;
    }
  }
  return { status: res.status, ok: res.ok, data };
}

// --- role: pure, no DOM; ui_role_test.go runs this block ---
function canWrite(me) {
  if (!me) return false;
  if (me.authorization === false) return true;
  return me.role === "editor";
}

function roleLabel(me) {
  if (!me) return "";
  const who = me.user || me.node || "";
  if (!me.role) return who;
  return who ? `${who} · ${me.role}` : me.role;
}

function blockedMessage(me) {
  if (me && me.identified === false) {
    return "tail-watch could not identify you. Open it through its Tailscale Service address, not the collector's IP and port.";
  }
  return "The tailnet policy has not granted this user a role.";
}

function denialMessage(status, body) {
  if (status !== 403) return "";
  const errors = body && Array.isArray(body.errors) ? body.errors : [];
  if (errors.length > 0) return errors.join(" ");
  return "The tailnet policy refused this request.";
}
// --- end role ---

function failureLines(res, fallback) {
  const denied = denialMessage(res.status, res.data);
  if (denied) return [denied];
  if (res.data && Array.isArray(res.data.errors) && res.data.errors.length > 0) return res.data.errors;
  return [fallback];
}

async function loadMe() {
  const res = await api("GET", "/api/v1/me").catch(() => null);
  if (!res || !res.ok || !res.data) return;
  app.me = res.data;
  applyRole();
}

function applyRole() {
  const me = app.me;
  const label = roleLabel(me);
  const who = $("#who");
  who.textContent = label;
  who.hidden = !me || me.authorization === false || label === "";
  const write = canWrite(me);
  $("#save").disabled = !write;
  $("#route-save").disabled = !write;
  $("#silence-save").disabled = !write;
  showView();
}

function roleBlocked() {
  return Boolean(app.me && app.me.authorization && !app.me.role);
}

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (key === "class") node.className = value;
    else if (key === "text") node.textContent = value;
    else node.setAttribute(key, value);
  }
  for (const child of children) node.append(child);
  return node;
}

function showBanner(message, kind = "info") {
  const banner = $("#banner");
  banner.textContent = message;
  banner.className = `banner ${kind}`;
  banner.hidden = message === "";
}

async function refresh() {
  if (!app.me || roleBlocked()) await loadMe();
  if (roleBlocked()) {
    app.monitors = [];
    app.routes = [];
    app.signature = "";
    app.lastOk = false;
    showBanner(blockedMessage(app.me), "error");
    $("#rows").replaceChildren();
    $("#empty").hidden = true;
    $(".table-wrap").hidden = true;
    return;
  }
  try {
    const res = await api("GET", "/api/v1/targets");
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    app.monitors = res.data ?? [];
    const routes = await api("GET", "/api/v1/routes").catch(() => null);
    if (routes && routes.ok) app.routes = routes.data ?? [];
    if (!app.lastOk) showBanner("");
    app.lastOk = true;
    render();
  } catch {
    app.lastOk = false;
    showBanner("Lost contact with the collector. Retrying every few seconds.", "error");
  }
}

function render() {
  const signature = JSON.stringify([app.monitors, app.routes]);
  if (signature === app.signature) return;
  app.signature = signature;
  const rows = $("#rows");
  rows.replaceChildren(...app.monitors.map(rowFor));
  $("#empty").hidden = app.monitors.length > 0;
  $(".table-wrap").hidden = app.monitors.length === 0;
}

function badge(state) {
  const label = state || "UNKNOWN";
  return el("span", { class: `badge state-${label.toLowerCase()}`, text: label });
}

function cell(label, ...children) {
  return el("td", { "data-label": label }, ...children);
}

function degradedSummary(d) {
  if (!d) return "";
  if (d.reason === "path_relayed") {
    const from = d.previous_kind ? `${d.previous_kind} → ` : "";
    let to = d.path_kind || "relayed";
    if (d.derp_region) to += ` (${d.derp_region})`;
    return `Degraded: ${from}${to}`;
  }
  if (d.reason === "latency_spike") {
    if (d.latency_ms !== undefined && d.baseline_ms !== undefined) {
      return `Degraded: latency ${d.latency_ms} ms (baseline ${d.baseline_ms} ms)`;
    }
    return "Degraded: latency spike";
  }
  return `Degraded: ${d.reason}`;
}

function rowFor(m) {
  const title = el("strong", { text: m.name });
  const name = el("div", { class: "name" }, title);
  if (Array.isArray(m.degraded) && m.degraded.length > 0) {
    title.append(el("span", { class: "badge badge-degraded", text: "Degraded" }));
    for (const d of m.degraded) {
      name.append(el("span", { class: "degraded-note", text: degradedSummary(d) }));
    }
  }
  if (m.parent) name.append(el("span", { class: "muted", text: `behind ${m.parent}` }));
  if (m.silence) name.append(el("span", { class: "silence-note", text: silenceNote(m.silence, new Date()) }));
  const checks = el("div", { class: "checks" }, ...m.checks.map((c) => el("code", { text: c, title: c })));
  const source = el("span", {
    class: `badge source-${m.source}`,
    text: m.source === "config" ? "Config file" : "UI",
  });
  const actions = el("td", { class: "row-actions" });
  if (canWrite(app.me)) {
    if (m.silence) {
      const end = el("button", { type: "button", text: "End silence", "aria-label": `End silence ${m.name}` });
      end.addEventListener("click", () => endSilence(m));
      actions.append(end);
    } else {
      const silence = el("button", { type: "button", text: "Silence", "aria-label": `Silence ${m.name}` });
      silence.addEventListener("click", () => openSilence(m));
      actions.append(silence);
    }
  }
  if (!m.readonly && canWrite(app.me)) {
    const edit = el("button", { type: "button", text: "Edit", "aria-label": `Edit ${m.name}` });
    edit.addEventListener("click", () => openEditor(m));
    const del = el("button", { type: "button", class: "quiet-danger", text: "Delete", "aria-label": `Delete ${m.name}` });
    del.addEventListener("click", () => openConfirm(m));
    actions.append(edit, del);
  }
  return el(
    "tr",
    { "data-name": m.name },
    cell("State", badge(m.state)),
    cell("Monitor", name),
    cell("Address", el("span", { class: "mono", text: m.addr })),
    cell("Site", document.createTextNode(m.site || "")),
    cell("Routing", document.createTextNode(routingText(m, app.routes))),
    cell("Checks", checks),
    cell("Source", source),
    actions,
  );
}

function fieldBox(name, root = document) {
  return $(`.field[data-field="${name}"]`, root) ?? $(`.field[data-field-alias="${name}"]`, root);
}

function control(name) {
  return $(`#f-${name}`);
}

function clearErrors(root = $("#form")) {
  for (const box of root.querySelectorAll(".field")) {
    box.classList.remove("invalid");
    $(":scope > .error", box).textContent = "";
    $("input, select, textarea", box)?.removeAttribute("aria-invalid");
  }
  for (const row of root.querySelectorAll(".check-row")) {
    row.classList.remove("invalid");
    $(".check-error", row).textContent = "";
    for (const input of row.querySelectorAll("input, select")) input.removeAttribute("aria-invalid");
  }
  const formError = $(".form-error", root);
  if (formError) {
    formError.hidden = true;
    formError.textContent = "";
  }
  const result = $("#check-result", root);
  if (result) {
    result.hidden = true;
    result.textContent = "";
  }
}

function showErrors(errors, root = $("#form")) {
  const general = [];
  for (const message of errors) {
    const match = /^([a-z_.]+)(?:\[(\d+)\])?: (.*)$/s.exec(message);
    const row = match && match[1] === "checks" && match[2] !== undefined
      ? root.querySelectorAll(".check-row")[Number(match[2])]
      : undefined;
    if (row) {
      const target = $(".check-error", row);
      const text = match[3].replace(/^target [^:]+: /, "");
      target.textContent = target.textContent ? `${target.textContent}\n${text}` : text;
      row.classList.add("invalid");
      for (const input of row.querySelectorAll("input, select")) input.setAttribute("aria-invalid", "true");
      continue;
    }
    const fieldName = match && match[1];
    const box = fieldName && (fieldBox(fieldName, root) ?? fieldBox(fieldName.replace(/\./g, "_"), root));
    if (!box) {
      general.push(message);
      continue;
    }
    const prefix = match[2] === undefined ? "" : `Line ${Number(match[2]) + 1}: `;
    const text = prefix + match[3].replace(/^target [^:]+: /, "");
    const target = $(":scope > .error", box);
    target.textContent = target.textContent ? `${target.textContent}\n${text}` : text;
    box.classList.add("invalid");
    $("input, select, textarea", box)?.setAttribute("aria-invalid", "true");
  }
  if (general.length > 0) {
    const formError = $(".form-error", root);
    if (formError) {
      formError.textContent = general.join("\n");
      formError.hidden = false;
    }
  }
  const first = root.querySelector(".check-row.invalid input, .check-row.invalid select, .field.invalid input, .field.invalid select, .field.invalid textarea");
  if (first) first.focus();
}

function fillParents(selected, self) {
  const select = control("parent");
  select.replaceChildren(el("option", { value: "", text: "None" }));
  for (const m of app.monitors) {
    if (m.name === self) continue;
    if (m.checks.length !== 1 || !REACHABILITY.includes(m.checks[0])) continue;
    select.append(el("option", { value: m.name, text: m.name }));
  }
  select.value = selected || "";
}

// loadPeers refreshes the address suggestions while the form is open. An
// unreachable endpoint, an unseeded list and an empty list all degrade to
// free text: the datalist stays empty and nothing is shown.
async function loadPeers() {
  app.peers = [];
  fillPeers();
  updateRouteHint();
  try {
    const res = await api("GET", "/api/v1/peers");
    if (res.ok && res.data && res.data.seeded) app.peers = res.data.peers ?? [];
  } catch {
    app.peers = [];
  }
  fillPeers();
  updateRouteHint();
}

function peerLabel(p) {
  const state = p.online === null || p.online === undefined ? "unknown" : p.online ? "online" : "offline";
  return [p.ips[0] ?? "", ...(p.tags ?? []), state].filter((s) => s !== "").join(" · ");
}

function fillPeers() {
  $("#peers").replaceChildren(
    ...app.peers.map((p) => el("option", { value: peerValue(p), label: peerLabel(p) })),
  );
}

function peerValue(p) {
  return p.name || p.ips[0] || "";
}

// fillNameFromPeer copies a chosen suggestion into Name. It leaves a name the
// operator typed alone, replaces one it filled earlier, and never touches the
// read-only name of an existing monitor.
function fillNameFromPeer() {
  if (app.editing) return;
  const value = control("addr").value;
  if (!app.peers.some((p) => peerValue(p) === value)) return;
  const name = control("name");
  if (name.value === "" || name.value === app.pickedName) {
    name.value = value;
    app.pickedName = value;
  }
}

function parseIPv4(s) {
  const parts = s.split(".");
  if (parts.length !== 4) return null;
  const bytes = new Uint8Array(4);
  for (let i = 0; i < 4; i++) {
    if (!/^\d{1,3}$/.test(parts[i])) return null;
    const n = Number(parts[i]);
    if (n > 255) return null;
    bytes[i] = n;
  }
  return bytes;
}

function parseIPv6(s) {
  if (s.includes(".")) return null;
  const halves = s.split("::");
  if (halves.length > 2) return null;
  const groups = (part) => {
    if (part === "") return [];
    const out = [];
    for (const g of part.split(":")) {
      if (!/^[0-9a-fA-F]{1,4}$/.test(g)) return null;
      out.push(parseInt(g, 16));
    }
    return out;
  };
  const head = groups(halves[0]);
  const tail = halves.length === 2 ? groups(halves[1]) : [];
  if (head === null || tail === null) return null;
  const missing = 8 - head.length - tail.length;
  if (missing < 0 || (halves.length === 1 && missing !== 0)) return null;
  const all = [...head, ...Array(missing).fill(0), ...tail];
  const bytes = new Uint8Array(16);
  all.forEach((g, i) => {
    bytes[2 * i] = g >> 8;
    bytes[2 * i + 1] = g & 0xff;
  });
  return bytes;
}

function parseIP(s) {
  return parseIPv4(s) ?? parseIPv6(s);
}

function parsePrefix(s) {
  const slash = s.lastIndexOf("/");
  if (slash < 0) return null;
  const addr = parseIP(s.slice(0, slash));
  if (!addr) return null;
  const bits = Number(s.slice(slash + 1));
  if (!Number.isInteger(bits) || bits < 0 || bits > addr.length * 8) return null;
  return { addr, bits };
}

function prefixContains(prefix, addr) {
  if (addr.length !== prefix.addr.length) return false;
  let left = prefix.bits;
  for (let i = 0; i < addr.length && left > 0; i++) {
    const take = Math.min(left, 8);
    const mask = (0xff << (8 - take)) & 0xff;
    if ((addr[i] & mask) !== (prefix.addr[i] & mask)) return false;
    left -= take;
  }
  return true;
}

// routeOwner returns the name of the peer that routes the typed address, using
// the longest matching prefix, or "" when the text is not an IP or no peer
// routes it.
function routeOwner(text, peers) {
  const addr = parseIP(text.trim());
  if (!addr) return "";
  let best = null;
  for (const p of peers) {
    const name = peerValue(p);
    for (const r of p.routes ?? []) {
      const prefix = parsePrefix(r);
      if (!prefix || !prefixContains(prefix, addr)) continue;
      if (!best || prefix.bits > best.bits || (prefix.bits === best.bits && name < best.name)) {
        best = { bits: prefix.bits, name };
      }
    }
  }
  return best ? best.name : "";
}

// updateRouteHint shows the routing peer under the address field. The parent
// select is never touched.
function updateRouteHint() {
  const hint = $("#addr-route");
  const owner = routeOwner(control("addr").value, app.peers);
  hint.textContent = owner ? `Handled by ${owner}` : "";
  hint.hidden = !owner;
}

// --- check conversion: pure, no DOM; ui_checks_test.go runs this block ---

function blankCheck(type) {
  return {
    type, scheme: "http", port: "", path: "/", text: "", raw: "", window: "", severity: "",
    status: "", method: "GET",
    name: "", rrtype: "A", expect: "",
  };
}

function bracketed(addr) {
  const a = addr.trim();
  return a.includes(":") && !a.startsWith("[") ? `[${a}]` : a;
}

function normalHost(host) {
  return host.trim().toLowerCase().replace(/^\[(.*)\]$/, "$1").replace(/\.$/, "");
}

// checkToString builds the check string the collector accepts. The host of an
// HTTP check is the address, so it cannot differ from it.
function checkToString(row, addr) {
  switch (row.type) {
    case "icmp":
    case "tsping":
      return row.type;
    case "tcp":
      return `tcp:${row.port.trim()}`;
    case "tls": {
      // A severity needs a window before it, so it brings the default 7d.
      const window = row.window.trim() === "" && row.severity !== "" ? "7d" : row.window.trim();
      const tail = (window === "" ? "" : `|${window}`) + (row.severity === "" ? "" : `|${row.severity}`);
      return `tls:${row.port.trim()}${tail}`;
    }
    case "key-expiry": {
      // A severity needs a window before it, so it brings the default 7d.
      const window = row.window.trim() === "" && row.severity !== "" ? "7d" : row.window.trim();
      if (window === "") return "key-expiry";
      return `key-expiry:${window}${row.severity === "" ? "" : `|${row.severity}`}`;
    }
    case "dns": {
      const name = row.name.trim();
      const rrtype = (row.rrtype || "A").trim();
      const expect = (row.expect || "").trim();
      let out = `dns:${name}`;
      if (rrtype === "AAAA" || expect !== "") out += `|${rrtype}`;
      if (expect !== "") out += `|${expect}`;
      return out;
    }
    case "http": {
      const port = row.port.trim();
      const path = row.path.trim().startsWith("/") ? row.path.trim() : `/${row.path.trim()}`;
      const text = row.text === "" ? "" : `|${row.text}`;
      const status = (row.status ?? "").trim();
      const method = row.method === "HEAD" ? "method=HEAD " : "";
      const expected = status === "" ? "" : `status=${status} `;
      return `http:${expected}${method}${row.scheme}://${bracketed(addr)}${port === "" ? "" : `:${port}`}${path}${text}`;
    }
    default:
      return row.raw.trim();
  }
}

// checkFromString turns a stored check into a row. A string no typed row can
// express, or an HTTP check for a host other than the address, is a custom row
// that keeps the raw string.
function checkFromString(s, addr) {
  if (s === "icmp" || s === "tsping") return blankCheck(s);
  const tcp = /^tcp:(\d{1,5})$/.exec(s);
  if (tcp) return { ...blankCheck("tcp"), port: tcp[1] };
  const tls = /^tls:(\d{1,5})(?:\|(\d+[dh])(?:\|(warn|page))?)?$/.exec(s);
  if (tls) return { ...blankCheck("tls"), port: tls[1], window: tls[2] ?? "", severity: tls[3] ?? "" };
  const keyExpiry = /^key-expiry(?::(\d+[dh])(?:\|(warn|page))?)?$/.exec(s);
  if (keyExpiry) return { ...blankCheck("key-expiry"), window: keyExpiry[1] ?? "", severity: keyExpiry[2] ?? "" };
  const dns = /^dns:([^|]+)(?:\|(AAAA)(?:\|([^|]+))?|\|(A)\|([^|]+))?$/.exec(s);
  if (dns) {
    return {
      ...blankCheck("dns"),
      name: dns[1],
      rrtype: dns[2] || dns[4] || "A",
      expect: dns[3] || dns[5] || "",
    };
  }
  const http = /^http:(?:status=([0-9x,]+) )?(?:method=(HEAD) )?(https?):\/\/(\[[^\]/?#|]+\]|[^/:?#|[\]]+)(?::(\d+))?(\/[^#|]*)?(?:\|([\s\S]*))?$/.exec(s);
  if (http && normalHost(http[4]) === normalHost(addr)) {
    return {
      ...blankCheck("http"),
      status: http[1] ?? "",
      method: http[2] ?? "GET",
      scheme: http[3],
      port: http[5] ?? "",
      path: http[6] ?? "",
      text: http[7] ?? "",
    };
  }
  return { ...blankCheck("custom"), raw: s };
}

// --- end check conversion ---

// --- http headers: pure, no DOM; ui_checks_test.go runs this block ---

function headersToText(obj) {
  if (!obj) return "";
  return Object.keys(obj).sort().map((name) => `${name}: ${obj[name]}`).join("\n");
}

function headersFromText(text) {
  const pairs = [];
  const seen = new Set();
  const lines = String(text ?? "").split("\n");
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].trim() === "") continue;
    const cut = lines[i].indexOf(":");
    if (cut < 0) return { headers: null, error: `line ${i + 1} has no ':'` };
    const name = lines[i].slice(0, cut).trim();
    if (name === "") return { headers: null, error: `line ${i + 1} has an empty header name` };
    const key = name.toLowerCase();
    if (seen.has(key)) return { headers: null, error: `line ${i + 1} repeats header ${name}` };
    seen.add(key);
    pairs.push([name, lines[i].slice(cut + 1).trim()]);
  }
  return { headers: Object.fromEntries(pairs), error: "" };
}

// --- end http headers ---

// --- route form: pure, no DOM; ui_routes_test.go runs this block ---

// routeOptionLabel is the text of one Routes option: name, severity, sinks.
function routeOptionLabel(route) {
  const sinks = Array.isArray(route.sinks) ? route.sinks.join(", ") : "";
  return [route.name, route.severity, sinks].filter((part) => part).join(" · ");
}

// reasonWords is the phrase shown for a preview drop or an unknown row.
function reasonWords(reason) {
  switch (reason) {
    case "not_in_route":
      return "not in route";
    case "events":
      return "filtered by event";
    case "min_severity":
      return "below this sink's minimum severity";
    case "match.sites":
      return "filtered by site";
    case "match.targets":
      return "filtered by target";
    case "match.tags":
      return "filtered by tag";
    case "missing_sink":
      return "missing from the config";
    default:
      return reason || "";
  }
}

// previewWords is one sink's fate in the preview.
function previewWords(row) {
  if (row.outcome === "sent") return "sent";
  const words = reasonWords(row.reason);
  if (row.outcome === "unknown") return words ? `unknown, ${words}` : "unknown";
  return words || "dropped";
}

// downNotifiesNoOne is true when no sink would receive target.down, including
// a route that names no sinks. An unknown row is not a drop.
function downNotifiesNoOne(sinks) {
  const list = Array.isArray(sinks) ? sinks : [];
  return list.every((row) => row.outcome === "dropped");
}

// routingChoice is the select value for a stored monitor. A new monitor, and
// one with neither key, is unrouted page.
function routingChoice(def) {
  if (def && def.route) return `route:${def.route}`;
  const severity = def && def.severity ? def.severity : "page";
  return `severity:${severity}`;
}

// routingPayload is the definition fragment for a select value. A route sends
// no severity, and an unrouted choice sends no route.
function routingPayload(value) {
  if (typeof value === "string" && value.startsWith("route:")) {
    return { route: value.slice("route:".length) };
  }
  const severity = typeof value === "string" && value.startsWith("severity:")
    ? value.slice("severity:".length)
    : "page";
  return { severity: severity === "" ? "page" : severity };
}

// routingText is the Routing column: the route and its current severity, or
// the monitor's own severity when it is not on a route.
function routingText(monitor, routes) {
  const route = monitor && monitor.route ? monitor.route : "";
  if (!route) return `${(monitor && monitor.severity) || "page"} · all sinks`;
  const found = (Array.isArray(routes) ? routes : []).find((item) => item.name === route);
  const severity = (found && found.severity) || (monitor && monitor.severity) || "";
  return severity ? `${route} · ${severity}` : route;
}

// --- end route form ---

// --- silence: pure, no DOM; ui_silences_test.go runs this block ---
function silenceNote(silence, now) {
  const end = new Date(silence.ends_at);
  const at = new Date(now);
  const pad = (n) => String(n).padStart(2, "0");
  const clock = `${pad(end.getHours())}:${pad(end.getMinutes())}`;
  const sameDay = end.getFullYear() === at.getFullYear()
    && end.getMonth() === at.getMonth()
    && end.getDate() === at.getDate();
  const when = sameDay ? clock : `${end.getFullYear()}-${pad(end.getMonth() + 1)}-${pad(end.getDate())} ${clock}`;
  const who = silence.created_by ? silence.created_by : "unknown";
  return `Silenced until ${when} by ${who}: ${silence.reason}`;
}

function silencePayload(target, duration, reason) {
  return { target, reason, duration };
}
// --- end silence ---

function fillRouteOptions(routes) {
  const group = $("#route-options");
  group.replaceChildren(...(routes ?? []).map((route) => el("option", {
    value: `route:${route.name}`,
    text: routeOptionLabel(route),
  })));
}

// loadFormRoutes fills the picker from GET /routes. A failed fetch leaves the
// unrouted choices, and keeps a stored route so an edit does not drop it.
async function loadFormRoutes() {
  const gen = ++app.routingGen;
  const want = routingChoice(app.editing ? app.editing.definition : null);
  let routes = [];
  let ok = false;
  try {
    const res = await api("GET", "/api/v1/routes");
    ok = Boolean(res.ok);
    if (ok) routes = res.data ?? [];
  } catch {
    ok = false;
  }
  if (gen !== app.routingGen) return;
  const select = control("route");
  // Rebuilding the options drops the selected one, so an operator's pick made
  // while the fetch was in flight is read first and put back.
  const target = app.routingTouched ? select.value : want;
  fillRouteOptions(ok ? routes : []);
  if (ok) app.routes = routes;
  const group = $("#route-options");
  if (want.startsWith("route:") && !group.querySelector(`option[value="${CSS.escape(want)}"]`)) {
    group.append(el("option", { value: want, text: want.slice("route:".length) }));
  }
  select.value = target;
  if (select.value !== target) select.value = "severity:page";
  schedulePreview();
}

function schedulePreview() {
  clearTimeout(app.previewTimer);
  app.previewTimer = setTimeout(runPreview, PREVIEW_MS);
}

async function runPreview() {
  const gen = ++app.previewGen;
  const def = collect();
  const box = $("#route-preview");
  if (!def.name || !def.addr) {
    box.hidden = true;
    box.replaceChildren();
    return;
  }
  let res = null;
  try {
    res = await api("POST", "/api/v1/route-preview", def);
  } catch {
    res = null;
  }
  if (gen !== app.previewGen) return;
  if (!res || !res.ok || !res.data) {
    box.hidden = false;
    box.replaceChildren(el("p", { class: "hint", id: "preview-status", text: "Preview unavailable." }));
    return;
  }
  renderPreview(res.data);
}

function previewLine(row) {
  return el(
    "p",
    { class: `preview-row ${row.outcome}`, "data-sink": row.sink, "data-outcome": row.outcome },
    el("span", { class: "mono", text: row.sink }),
    document.createTextNode(`: ${previewWords(row)}`),
  );
}

function renderPreview(view) {
  const box = $("#route-preview");
  const warn = el("p", {
    id: "preview-warn",
    class: "notice warn",
    text: "This monitor's outage would notify no one.",
  });
  warn.hidden = !downNotifiesNoOne(view.down && view.down.sinks);
  const down = view.down ?? { severity: "", sinks: [] };
  const flapping = view.flapping ?? { severity: "", sinks: [] };
  box.replaceChildren(
    warn,
    el("h3", { text: `Down · ${down.severity}` }),
    el("div", { id: "preview-down" }, ...(down.sinks ?? []).map(previewLine)),
    el("h3", { text: `Flapping · ${flapping.severity}` }),
    el("div", { id: "preview-flapping" }, ...(flapping.sinks ?? []).map(previewLine)),
  );
  box.hidden = false;
}

const CHECK_TYPE_LABELS = [
  ["icmp", "Ping (ICMP)"],
  ["tsping", "Tailscale ping"],
  ["tcp", "TCP port"],
  ["tls", "TLS certificate"],
  ["key-expiry", "Node key expiry"],
  ["dns", "DNS lookup"],
  ["http", "HTTP request"],
];

function checkInput(row, i, cls, label, field, props = {}) {
  const input = el("input", { class: cls, "aria-label": `Check ${i + 1} ${label}`, autocomplete: "off", spellcheck: "false", ...props });
  input.value = row[field];
  input.addEventListener("input", () => {
    row[field] = input.value;
  });
  return input;
}

function checkRowEl(row, i) {
  const box = el("div", { class: "check-row", role: "group", "aria-label": `Check ${i + 1}` });
  const type = el("select", { class: "check-type", "aria-label": `Check ${i + 1} type` });
  const labels = row.type === "custom" ? [...CHECK_TYPE_LABELS, ["custom", "Custom"]] : CHECK_TYPE_LABELS;
  for (const [value, label] of labels) type.append(el("option", { value, text: label }));
  type.value = row.type;
  type.addEventListener("change", () => {
    app.checks[i] = blankCheck(type.value);
    renderChecks(i);
  });
  box.append(type);
  if (row.type === "tcp") {
    box.append(checkInput(row, i, "check-port", "port", "port", { inputmode: "numeric", placeholder: "445" }));
  } else if (row.type === "tls") {
    const severity = el("select", { class: "check-severity", "aria-label": `Check ${i + 1} severity` },
      el("option", { value: "", text: "monitor severity" }),
      el("option", { value: "warn", text: "warn" }),
      el("option", { value: "page", text: "page" }));
    severity.value = row.severity;
    severity.addEventListener("change", () => {
      row.severity = severity.value;
    });
    box.append(
      checkInput(row, i, "check-port", "port", "port", { inputmode: "numeric", placeholder: "443" }),
      checkInput(row, i, "check-window", "expiry window", "window", { placeholder: "7d", title: "Fail when the certificate expires within this many days (d) or hours (h)" }),
      severity,
    );
  } else if (row.type === "key-expiry") {
    const severity = el("select", { class: "check-severity", "aria-label": `Check ${i + 1} severity` },
      el("option", { value: "", text: "monitor severity" }),
      el("option", { value: "warn", text: "warn" }),
      el("option", { value: "page", text: "page" }));
    severity.value = row.severity;
    severity.addEventListener("change", () => {
      row.severity = severity.value;
    });
    box.append(
      checkInput(row, i, "check-window", "expiry window", "window", { placeholder: "7d", title: "Fail when the node key expires within this many days (d) or hours (h)" }),
      severity,
    );
  } else if (row.type === "dns") {
    const rrtype = el("select", { class: "check-rrtype", "aria-label": `Check ${i + 1} record type` },
      el("option", { value: "A", text: "A" }),
      el("option", { value: "AAAA", text: "AAAA" }));
    rrtype.value = row.rrtype || "A";
    rrtype.addEventListener("change", () => {
      row.rrtype = rrtype.value;
    });
    box.append(
      checkInput(row, i, "check-name", "name", "name", {
        placeholder: "nas.corp.example",
        title: "The address field is the resolver. 100.100.100.100 asks tailscaled.",
      }),
      rrtype,
      checkInput(row, i, "check-expect", "expected address", "expect", { placeholder: "expected address (optional)" }),
    );
  } else if (row.type === "http") {
    const scheme = el("select", { class: "check-scheme", "aria-label": `Check ${i + 1} scheme` },
      el("option", { value: "http", text: "http" }), el("option", { value: "https", text: "https" }));
    scheme.value = row.scheme;
    scheme.addEventListener("change", () => {
      row.scheme = scheme.value;
    });
    const method = el("select", { class: "check-method", "aria-label": `Check ${i + 1} method` },
      el("option", { value: "GET", text: "GET" }),
      el("option", { value: "HEAD", text: "HEAD" }));
    method.value = row.method || "GET";
    method.addEventListener("change", () => {
      row.method = method.value;
    });
    box.append(
      scheme,
      checkInput(row, i, "check-port", "port", "port", { inputmode: "numeric", placeholder: "port" }),
      checkInput(row, i, "check-path", "path", "path", { placeholder: "/" }),
      checkInput(row, i, "check-status", "expected status", "status", { placeholder: "2xx,302", title: "Leave empty to accept any status from 200 through 399" }),
      method,
      checkInput(row, i, "check-text", "must contain", "text", { placeholder: "must contain (optional)" }),
    );
  } else if (row.type === "custom") {
    box.append(checkInput(row, i, "check-raw", "text", "raw"));
  }
  const remove = el("button", { type: "button", class: "check-remove quiet-danger", text: "Remove", "aria-label": `Remove check ${i + 1}` });
  remove.addEventListener("click", () => {
    app.checks.splice(i, 1);
    renderChecks();
    $("#add-check").focus();
  });
  box.append(remove, el("p", { class: "error check-error" }));
  return box;
}

// renderChecks rebuilds the rows from app.checks and focuses the type select
// of row focusIndex, if given.
function renderChecks(focusIndex) {
  $("#check-rows").replaceChildren(...app.checks.map(checkRowEl));
  if (focusIndex !== undefined) $$(".check-type")[focusIndex]?.focus();
}

function notesFor(m) {
  const notes = [];
  if (m && m.state === "DOWN") {
    notes.push("This monitor is down. Saving closes its open incident; a new one opens if the new definition fails its checks.");
  }
  if (m && m.dependents && m.dependents.length > 0) {
    notes.push(`Other monitors depend on this one (${m.dependents.join(", ")}). Saving briefly releases them, and they may alert while it is down.`);
  }
  return notes.map((text) => el("p", { class: "notice warn", text }));
}

function openEditor(m) {
  app.editing = m ?? null;
  app.pickedName = "";
  app.routingTouched = false;
  clearTimeout(app.previewTimer);
  app.previewGen += 1;
  clearErrors();
  $("#form").reset();
  const preview = $("#route-preview");
  preview.hidden = true;
  preview.replaceChildren();
  const def = m ? m.definition ?? {} : {};
  $("#editor-title").textContent = m ? `Edit ${m.name}` : "Add monitor";
  $("#editor-notes").replaceChildren(...notesFor(m));
  for (const name of FIELDS) {
    if (name === "parent" || name === "checks") continue;
    const input = control(name);
    if (name === "insecure_tls") input.checked = Boolean(def.insecure_tls);
    else if (name === "http_headers") input.value = headersToText(def.http_headers);
    else input.value = def[name] === undefined ? "" : String(def[name]);
  }
  app.checks = (def.checks ?? []).map((c) => checkFromString(c, def.addr ?? ""));
  renderChecks();
  fillParents(def.parent, m?.name);
  control("name").readOnly = Boolean(m);
  $("#editor details").open = ["interval", "timeout", "fail_threshold", "recover_threshold", "flap_limit", "flap_window"]
    .some((name) => def[name] !== undefined);
  const dg = def.degrade ?? {};
  control("degrade_enabled").value = dg.enabled === undefined ? "" : String(dg.enabled);
  control("degrade_threshold").value = dg.threshold === undefined ? "" : String(dg.threshold);
  control("degrade_latency_ratio").value = dg.latency_ratio === undefined ? "" : String(dg.latency_ratio);
  control("degrade_latency_floor").value = dg.latency_floor === undefined ? "" : String(dg.latency_floor);
  const dgDetails = $("#degrade-details");
  if (dgDetails) {
    dgDetails.open = dg.enabled !== undefined || dg.threshold !== undefined
      || dg.latency_ratio !== undefined || dg.latency_floor !== undefined;
  }
  $("#editor").showModal();
  loadFormRoutes();
  loadPeers();
  (m ? control("addr") : control("name")).focus();
}

function collect() {
  const def = {};
  for (const name of FIELDS) {
    const input = control(name);
    if (name === "insecure_tls") {
      if (input.checked) def.insecure_tls = true;
    } else if (name === "http_headers") {
      const parsed = headersFromText(input.value);
      if (parsed.headers && Object.keys(parsed.headers).length > 0) def.http_headers = parsed.headers;
    } else if (name === "checks") {
      const addr = control("addr").value;
      def.checks = app.checks.map((row) => checkToString(row, addr));
    } else {
      const value = input.value.trim();
      if (value === "") continue;
      def[name] = INT_FIELDS.has(name) && /^-?\d+$/.test(value) ? Number(value) : value;
    }
  }
  Object.assign(def, routingPayload(control("route").value));
  const dg = {};
  const dgEnabled = control("degrade_enabled").value;
  if (dgEnabled === "true") dg.enabled = true;
  else if (dgEnabled === "false") dg.enabled = false;
  const dgThreshold = control("degrade_threshold").value.trim();
  if (dgThreshold !== "" && /^-?\d+$/.test(dgThreshold)) dg.threshold = Number(dgThreshold);
  const dgRatio = control("degrade_latency_ratio").value.trim();
  if (dgRatio !== "" && Number.isFinite(Number(dgRatio))) dg.latency_ratio = Number(dgRatio);
  const dgFloor = control("degrade_latency_floor").value.trim();
  if (dgFloor !== "") dg.latency_floor = dgFloor;
  if (Object.keys(dg).length > 0) def.degrade = dg;
  return def;
}

// persist runs the unchanged create or replace call for a definition whose
// probe passed or was confirmed.
async function persist(def) {
  const save = $("#save");
  save.disabled = true;
  try {
    const editing = app.editing;
    const res = editing
      ? await api("PUT", `/api/v1/targets/${encodeURIComponent(editing.name)}`, def)
      : await api("POST", "/api/v1/targets", def);
    if (res.ok) {
      $("#editor").close();
      showBanner(`Saved ${def.name}.`, "ok");
      await refresh();
      return;
    }
    showErrors(failureLines(res, `Request failed (HTTP ${res.status}).`));
  } catch {
    showErrors(["Could not reach the collector."]);
  } finally {
    save.disabled = !canWrite(app.me);
  }
}

// submit probes the definition first. All checks passing saves at once; a
// failing check asks for confirmation; a failed probe saves nothing.
function rejectHeaders() {
  const parsed = headersFromText(control("http_headers").value);
  if (!parsed.error) return false;
  showErrors([`http_headers: ${parsed.error}`]);
  return true;
}

async function submit(event) {
  event.preventDefault();
  clearErrors();
  if (rejectHeaders()) return;
  const def = collect();
  const save = $("#save");
  save.disabled = true;
  let probe = null;
  try {
    probe = await api("POST", "/api/v1/probe", def);
  } catch {
    probe = null;
  } finally {
    save.disabled = !canWrite(app.me);
  }
  if (!probe) {
    showErrors(["Could not reach the collector."]);
    return;
  }
  if (!probe.ok) {
    showErrors(failureLines(probe, `Probe failed (HTTP ${probe.status}).`));
    return;
  }
  const failures = (probe.data?.results ?? [])
    .map((r, index) => ({ ...r, index }))
    .filter((r) => !r.ok);
  if (failures.length === 0) {
    await persist(def);
    return;
  }
  openProbeConfirm(def, failures);
}

function openProbeConfirm(def, failures) {
  app.probeSave = { def, failures };
  $("#probe-failures").replaceChildren(
    ...failures.map((f) => el("li", {}, el("code", { text: f.check }), document.createTextNode(`: ${f.error}`))),
  );
  $("#probe-confirm").showModal();
  $("#probe-confirm-no").focus();
}

// declineProbe closes the confirmation without saving and marks the failing
// check rows with the per-row error display, leaving every value intact.
function declineProbe() {
  $("#probe-confirm").close();
  const pending = app.probeSave;
  app.probeSave = null;
  if (!pending) return;
  const rows = document.querySelectorAll("#form .check-row");
  for (const f of pending.failures) {
    const row = rows[f.index];
    if (!row) continue;
    $(".check-error", row).textContent = f.error;
    row.classList.add("invalid");
    for (const input of row.querySelectorAll("input, select")) input.setAttribute("aria-invalid", "true");
  }
}

async function confirmProbeSave() {
  const pending = app.probeSave;
  app.probeSave = null;
  $("#probe-confirm").close();
  if (pending) await persist(pending.def);
}

async function check() {
  clearErrors();
  if (rejectHeaders()) return;
  const res = await api("POST", "/api/v1/probe", collect()).catch(() => null);
  if (!res) {
    showErrors(["Could not reach the collector."]);
  } else if (res.ok) {
    const lines = (res.data?.results ?? []).map((r) => r.ok
      ? el("span", { class: "ok", text: `${r.check}: ok (${r.latency_ms} ms)` })
      : el("span", { class: "failed", text: `${r.check}: failed (${r.error})` }));
    const result = $("#check-result");
    if (lines.length > 0) result.replaceChildren(...lines);
    else result.textContent = "No checks to run.";
    result.hidden = false;
  } else {
    showErrors(failureLines(res, `Request failed (HTTP ${res.status}).`));
  }
}

function openConfirm(m) {
  app.deleting = m;
  $("#confirm-title").textContent = `Delete ${m.name}?`;
  $("#confirm-text").textContent = "It stops being checked and is removed from the list.";
  const warning = $("#confirm-warning");
  const ok = $("#confirm-ok");
  ok.disabled = false;
  if (m.dependents && m.dependents.length > 0) {
    warning.textContent = `It is the parent of ${m.dependents.join(", ")}. Delete or change those first.`;
    warning.hidden = false;
    ok.disabled = true;
  } else if (m.state === "DOWN") {
    warning.textContent = "This monitor is down. Deleting it closes its open incident and sends a recovery marked as removed.";
    warning.hidden = false;
  } else {
    warning.hidden = true;
  }
  $("#confirm").showModal();
  $("#confirm-cancel").focus();
}

function openSilence(m) {
  app.silencing = m;
  clearErrors($("#silence-form"));
  $("#silence-form").reset();
  $("#silence-duration").value = "2h";
  $("#silence-title").textContent = `Silence ${m.name}`;
  $("#silence-dialog").showModal();
  $("#silence-reason").focus();
}

async function saveSilence(event) {
  event.preventDefault();
  const m = app.silencing;
  if (!m) return;
  clearErrors($("#silence-form"));
  const body = silencePayload(m.name, $("#silence-duration").value, $("#silence-reason").value);
  const save = $("#silence-save");
  save.disabled = true;
  try {
    const res = await api("POST", "/api/v1/silences", body);
    if (res.ok) {
      $("#silence-dialog").close();
      showBanner(`Silenced ${m.name}.`, "ok");
      await refresh();
      return;
    }
    showErrors(failureLines(res, `Request failed (HTTP ${res.status}).`), $("#silence-form"));
  } catch {
    showErrors(["Could not reach the collector."], $("#silence-form"));
  } finally {
    save.disabled = !canWrite(app.me);
  }
}

async function endSilence(m) {
  try {
    const res = await api("DELETE", `/api/v1/silences/${encodeURIComponent(m.name)}`);
    if (res.ok) {
      showBanner(`Ended the silence on ${m.name}.`, "ok");
      await refresh();
      return;
    }
    showBanner(failureLines(res, `Could not end the silence (HTTP ${res.status}).`).join(" "), "error");
  } catch {
    showBanner("Could not reach the collector.", "error");
  }
}

async function confirmDelete() {
  const m = app.deleting;
  if (!m) return;
  $("#confirm-ok").disabled = true;
  try {
    const res = await api("DELETE", `/api/v1/targets/${encodeURIComponent(m.name)}`);
    $("#confirm").close();
    if (res.ok) showBanner(`Deleted ${m.name}.`, "ok");
    else showBanner(failureLines(res, `Delete failed (HTTP ${res.status}).`).join(" "), "error");
    await refresh();
  } catch {
    $("#confirm").close();
    showBanner("Could not reach the collector.", "error");
  }
}

function setCurrent(id, on) {
  const link = $(id);
  if (on) link.setAttribute("aria-current", "page");
  else link.removeAttribute("aria-current");
}

function showView() {
  const routes = location.hash === "#routes";
  const write = canWrite(app.me);
  const blocked = roleBlocked();
  $("#view-routes").hidden = !routes || blocked;
  $("#view-monitors").hidden = routes || blocked;
  $("#add").hidden = routes || !write;
  $("#add-route").hidden = !routes || !write;
  document.querySelectorAll(".write-hint").forEach((hint) => {
    hint.hidden = !write;
  });
  setCurrent("#nav-routes", routes);
  setCurrent("#nav-monitors", !routes);
  if (routes && !blocked) loadRoutePage();
}

function sinkFilterText(match) {
  const parts = [];
  const add = (label, values) => {
    if (values && values.length > 0) parts.push(`${label}: ${values.join(", ")}`);
  };
  add("sites", match && match.sites);
  add("targets", match && match.targets);
  add("tags", match && match.tags);
  return parts.length > 0 ? parts.join("; ") : "all monitors";
}

function sinkRow(sink) {
  return el(
    "tr",
    { "data-sink": sink.name },
    cell("Name", el("strong", { text: sink.name })),
    cell("Type", document.createTextNode(sink.type || "")),
    cell("Events", document.createTextNode(
      (sink.events ?? []).length > 0 ? sink.events.join(", ") : "all events",
    )),
    cell("Minimum severity", document.createTextNode(sink.min_severity || "info")),
    cell("Filters", document.createTextNode(sinkFilterText(sink.match))),
    cell("Mention", document.createTextNode(sink.mention_on_page || "")),
  );
}

function routeSinkChips(route) {
  const missing = new Set(route.missing_sinks ?? []);
  const chips = (route.sinks ?? []).map((name) => el("code", {
    class: missing.has(name) ? "missing" : "",
    text: missing.has(name) ? `${name} (missing)` : name,
  }));
  return el("div", { class: "checks" }, ...chips);
}

function routeRow(route) {
  const source = el("span", {
    class: `badge source-${route.source}`,
    text: route.source === "config" ? "Config file" : "UI",
  });
  const actions = el("td", { class: "row-actions" });
  if (!route.readonly && canWrite(app.me)) {
    const edit = el("button", { type: "button", text: "Edit", "aria-label": `Edit route ${route.name}` });
    edit.addEventListener("click", () => openRouteEditor(route));
    const del = el("button", {
      type: "button", class: "quiet-danger", text: "Delete", "aria-label": `Delete route ${route.name}`,
    });
    del.addEventListener("click", () => openRouteConfirm(route));
    actions.append(edit, del);
  }
  return el(
    "tr",
    { "data-route": route.name },
    cell("Route", el("strong", { text: route.name })),
    cell("Severity", document.createTextNode(route.severity || "")),
    cell("Sinks", routeSinkChips(route)),
    cell("Mention", document.createTextNode(route.mention || "")),
    cell("Used by", document.createTextNode((route.used_by ?? []).join(", "))),
    cell("Source", source),
    actions,
  );
}

async function loadRoutePage() {
  try {
    const [routes, sinks] = await Promise.all([
      api("GET", "/api/v1/routes"),
      api("GET", "/api/v1/sinks"),
    ]);
    if (!routes.ok || !sinks.ok) throw new Error("HTTP");
    app.routes = routes.data ?? [];
    app.sinks = sinks.data ?? [];
  } catch {
    showBanner("Could not load routes.", "error");
    return;
  }
  $("#sink-rows").replaceChildren(...app.sinks.map(sinkRow));
  $("#sinks-wrap").hidden = app.sinks.length === 0;
  $("#sinks-empty").hidden = app.sinks.length > 0;
  $("#route-rows").replaceChildren(...app.routes.map(routeRow));
  $("#routes-wrap").hidden = app.routes.length === 0;
  $("#routes-empty").hidden = app.routes.length > 0;
}

function renderSinkChoices(selected) {
  const chosen = new Set(selected ?? []);
  $("#r-sinks").replaceChildren(...app.sinks.map((sink) => {
    const id = `r-sink-${sink.name}`;
    const input = el("input", { type: "checkbox", id, value: sink.name });
    input.checked = chosen.has(sink.name);
    const label = el("label", { class: "sink-choice", for: id }, input, document.createTextNode(` ${sink.name}`));
    return label;
  }));
}

function openRouteEditor(route) {
  app.routeEditing = route ?? null;
  clearErrors($("#route-form"));
  $("#route-form").reset();
  $("#route-editor-title").textContent = route ? `Edit ${route.name}` : "Add route";
  $("#r-name").value = route ? route.name : "";
  $("#r-name").readOnly = Boolean(route);
  $("#r-severity").value = route && route.severity ? route.severity : "page";
  $("#r-mention").value = route && route.mention ? route.mention : "";
  renderSinkChoices(route ? route.sinks : []);
  $("#route-editor").showModal();
  (route ? $("#r-severity") : $("#r-name")).focus();
}

function collectRoute() {
  const body = {
    name: $("#r-name").value.trim(),
    severity: $("#r-severity").value,
    sinks: [...$("#r-sinks").querySelectorAll("input:checked")].map((input) => input.value),
  };
  const mention = $("#r-mention").value.trim();
  if (mention !== "") body.mention = mention;
  return body;
}

async function saveRoute(event) {
  event.preventDefault();
  clearErrors($("#route-form"));
  const body = collectRoute();
  const save = $("#route-save");
  save.disabled = true;
  try {
    const editing = app.routeEditing;
    const res = editing
      ? await api("PUT", `/api/v1/routes/${encodeURIComponent(editing.name)}`, body)
      : await api("POST", "/api/v1/routes", body);
    if (res.ok) {
      $("#route-editor").close();
      showBanner(`Saved route ${body.name}.`, "ok");
      await loadRoutePage();
      return;
    }
    showErrors(failureLines(res, `Request failed (HTTP ${res.status}).`), $("#route-form"));
  } catch {
    showErrors(["Could not reach the collector."], $("#route-form"));
  } finally {
    save.disabled = !canWrite(app.me);
  }
}

function openRouteConfirm(route) {
  app.routeDeleting = route;
  $("#route-confirm-title").textContent = `Delete ${route.name}?`;
  const used = route.used_by ?? [];
  $("#route-confirm-text").textContent = used.length > 0
    ? `It is used by ${used.join(", ")}.`
    : "Monitors can no longer select it.";
  const warning = $("#route-confirm-warning");
  warning.hidden = true;
  warning.textContent = "";
  $("#route-confirm-ok").disabled = false;
  $("#route-confirm").showModal();
  $("#route-confirm-cancel").focus();
}

async function confirmRouteDelete() {
  const route = app.routeDeleting;
  if (!route) return;
  $("#route-confirm-ok").disabled = true;
  try {
    const res = await api("DELETE", `/api/v1/routes/${encodeURIComponent(route.name)}`);
    if (res.ok) {
      $("#route-confirm").close();
      showBanner(`Deleted route ${route.name}.`, "ok");
      await loadRoutePage();
      return;
    }
    const warning = $("#route-confirm-warning");
    warning.textContent = failureLines(res, `Delete failed (HTTP ${res.status}).`).join(" ");
    warning.hidden = false;
  } catch {
    const warning = $("#route-confirm-warning");
    warning.textContent = "Could not reach the collector.";
    warning.hidden = false;
  } finally {
    $("#route-confirm-ok").disabled = false;
  }
}

$("#add").addEventListener("click", () => openEditor(null));
$("#add-check").addEventListener("click", () => {
  app.checks.push(blankCheck("icmp"));
  renderChecks(app.checks.length - 1);
});
$("#form").addEventListener("submit", submit);
$("#check").addEventListener("click", check);
$("#cancel").addEventListener("click", () => $("#editor").close());
$("#f-route").addEventListener("change", () => {
  app.routingTouched = true;
  schedulePreview();
});
$("#f-name").addEventListener("input", schedulePreview);
$("#f-site").addEventListener("input", schedulePreview);
$("#f-addr").addEventListener("input", () => {
  fillNameFromPeer();
  updateRouteHint();
  schedulePreview();
});
$("#confirm-cancel").addEventListener("click", () => $("#confirm").close());
$("#confirm-ok").addEventListener("click", confirmDelete);
$("#probe-confirm-no").addEventListener("click", declineProbe);
$("#probe-confirm-yes").addEventListener("click", confirmProbeSave);
$("#probe-confirm").addEventListener("cancel", (event) => {
  event.preventDefault();
  declineProbe();
});
$("#nav-monitors").addEventListener("click", () => { location.hash = "#monitors"; });
$("#nav-routes").addEventListener("click", () => { location.hash = "#routes"; });
$("#add-route").addEventListener("click", () => openRouteEditor(null));
$("#route-form").addEventListener("submit", saveRoute);
$("#route-cancel").addEventListener("click", () => $("#route-editor").close());
$("#route-confirm-cancel").addEventListener("click", () => $("#route-confirm").close());
$("#route-confirm-ok").addEventListener("click", confirmRouteDelete);
$("#silence-form").addEventListener("submit", saveSilence);
$("#silence-cancel").addEventListener("click", () => $("#silence-dialog").close());
window.addEventListener("hashchange", showView);
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) refresh();
});

loadMe().then(() => {
  showView();
  refresh();
});
setInterval(() => {
  if (!document.hidden) refresh();
}, POLL_MS);
