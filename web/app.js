(() => {
  "use strict";

  const main = "节点选择";
  const modes = {
    rule: { label: "规则", title: "规则模式" },
    global: { label: "全局", title: "全局模式" },
    direct: { label: "直连", title: "直连模式" }
  };
  const connectivityTargets = [
    { id: "site-baidu", label: "百度" },
    { id: "site-google", label: "Google" },
    { id: "site-github", label: "GitHub" }
  ];
  const platforms = {
    windows: { label: "Windows", name: "SIA Desktop" },
    android: { label: "Android", name: "SIA Mobile" },
    linux: { label: "Linux", name: "SIA Desktop" },
    openwrt: { label: "OpenWrt", name: "SIA Router" }
  };
  const types = {
    domain_suffix: "域名后缀",
    domain: "完整域名",
    domain_keyword: "域名关键词",
    ip_cidr: "IP 地址段"
  };
  const icons = {
    subscription: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M5 4h14v16H5zM8 8h8M8 12h5M8 16h7"/></svg>',
    refresh: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M20 11a8 8 0 1 0-2.3 5.7"/><path d="M20 4v7h-7"/></svg>',
    endpoint: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M8 8h8v8H8z"/><path d="M4 9V4h5M15 4h5v5M20 15v5h-5M9 20H4v-5"/></svg>',
    desktop: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="12" rx="1.5"/><path d="M8 20h8M10 16l-.5 4M14 16l.5 4"/></svg>',
    phone: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><rect x="7" y="2.5" width="10" height="19" rx="2"/><path d="M10 5h4M11 18.5h2"/></svg>',
    router: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="13" width="18" height="7" rx="1.5"/><path d="M7 16h.01M17 16h.01M12 13V8M8.5 6.5a5 5 0 0 1 7 0"/></svg>',
    upload: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 19V5"/><path d="m7 10 5-5 5 5"/></svg>',
    download: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 5v14"/><path d="m7 14 5 5 5-5"/></svg>',
    rules: '<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M4 6h16M4 12h10M4 18h16M16 10l3 2-3 2"/></svg>'
  };

  const dash = "—";
  const logLevels = { switch: "启停", run: "运行", detail: "详细" };
  const escape = value => String(value ?? "").replace(/[&<>"']/g, character => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"
  })[character]);
  const outbound = tag => ({ DIRECT: "直连", REJECT: "拒绝" })[tag] || tag;
  const option = (value, label, active) =>
    `<option value="${escape(value)}" ${value === active ? "selected" : ""}>${escape(label)}</option>`;
  const button = (label, action, attrs = "", style = "secondary") =>
    `<button class="btn btn-${style}" type="button" data-action="${action}" ${attrs}>${escape(label)}</button>`;
  const modeButton = (mode, active) => `<button class="segment" type="button" data-action="mode"
    data-mode="${mode}" aria-pressed="${mode === active}">${escape(modes[mode].title)}</button>`;
  const wait = milliseconds => new Promise(resolve => window.setTimeout(resolve, milliseconds));

  async function request(method, payload = {}) {
    let path = method;
    if (method === "delay") {
      path = "delay?id=" + encodeURIComponent(payload.id);
    } else if (method === "batch") {
      const query = new URLSearchParams({
        id: String(payload.id ?? ""),
        after: String(payload.after ?? "")
      });
      path = "batch?" + query;
    }
    const options = method === "change" ? {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-SIA-Request": "1" },
      body: JSON.stringify(payload)
    } : {};
    const response = await fetch("/api/" + path, options);
    try {
      return await response.json();
    } catch {
      return { error: response.ok ? "SIA 返回了无效数据" : `SIA 请求失败 (${response.status})` };
    }
  }

  function mount(root, send = request) {
    const android = window.SIAAndroid;
    const delays = new Map();
    const groupScrolls = new Map();
    let state, group = main, edit = null, localBatch = null;
    let nodeOrder = "default", sortTestPending = false;
    const sortedDelays = new Map();
    let coreUpdatesOpen = false, coreUpdateView = null, coreUpdateBusy = false;
    let coreUpdateTimer = 0, coreUpdateSerial = 0;
    let note = "", error = false, busy = false, syncing = false;
    let draft = "", subscriptionEdit = null, subscriptionNameDraft = "", subscriptionURLDraft = "";
    let clientsDraft = null, lanScopeDraft = null, query = "";
    let rulesOpen = false, deferredRender = false;
    let subscriptionSettledTask = "";
    let renderedSnapshot = "";
    let epoch = 0;
    let telemetry = null, telemetryError = false, telemetryInFlight = false, telemetrySerial = 0;
    let batchPolling = false, batchPollSerial = 0, batchPollId = "", batchAfter = "", batchSettledId = "";
    let failoverOpen = false, failoverEnabledDraft = false, failoverScopeDraft = "all";
    let failoverNodeDraft = new Set(), failoverQuery = "";
    let periodicEnabledDraft = false, periodicMinutesDraft = "20";
    let ruleSearchFrame = 0, candidateSearchFrame = 0;
    const connectivityResults = new Map();
    let connectionSnapshot = null;
    let logLevel = "switch", displayedLogs = [];

    function platform() {
      return platforms[state?.platform] || { label: state?.platform || "未知平台", name: "SIA" };
    }

    function fullDashboard() {
      return state?.platform === "openwrt" || state?.platform === "windows";
    }

    function nodeControls() {
      return fullDashboard() || state?.platform === "android";
    }

    function modeInfo() {
      return modes[state?.mode] || { label: "未知", title: "未知模式" };
    }

    function engineLabel(value = state?.engine) {
      if (value === "mihomo") return "Mihomo";
      if (value === "sing-box") return "sing-box";
      return value || dash;
    }

    function androidVpnState() {
      try {
        return android?.vpnState?.() || "未连接";
      } catch {
        return "未连接";
      }
    }

    function selectedName(scope = group) {
      if (!state) return dash;
      const selected = state.selected?.[scope] || (scope === main ? state.nodes?.[0]?.id : "");
      const selectedNode = state.nodes?.find(node => node.id === selected);
      if (selectedNode) return selectedNode.name;
      return scope === main ? "未导入节点" : "跟随节点选择";
    }

    function connectionLabel() {
      if (!state?.running) return `${engineLabel()} 已停止`;
      if (state.platform === "android") {
        const vpn = androidVpnState();
        return vpn !== "未连接" ? vpn : "本地代理已启动";
      }
      return `${engineLabel()} 已连接`;
    }

    function connectionDescription() {
      if (!state) return "";
      if (!state.running) {
        return `${modeInfo().title} · ${engineLabel()} · 核心未运行`;
      }
      const selected = state.selected?.[main] || state.nodes?.[0]?.id;
      const latency = selected && delays.get(selected)?.text;
      return [modeInfo().title, selectedName(main), latency].filter(Boolean).join(" · ");
    }

    function headerRoute() {
      if (!state) return "";
      return `<strong>${escape(modeInfo().title)}</strong> · ${escape(selectedName(main))}`;
    }

    function formatUpdated(value) {
      if (!value) return "尚未更新";
      const date = new Date(value);
      if (Number.isNaN(date.getTime())) return value;
      return date.toLocaleString("zh-CN", { hour12: false });
    }

    function message(text, failed = false) {
      note = text;
      error = failed;
      const elements = [root.querySelector(".sia-notice"), root.querySelector("dialog[open] [data-dialog-notice]")];
      for (const element of elements) {
        if (!element) continue;
        element.hidden = !note;
        element.dataset.error = String(error);
        element.textContent = note;
      }
    }

    async function api(method, args) {
      let result;
      try {
        result = await send(method, args);
      } catch (failure) {
        throw failure instanceof Error ? failure : new Error(String(failure || "无法读取 SIA 状态"));
      }
      if (!result || result.error) throw new Error(result?.error || "无法读取 SIA 状态");
      return result;
    }

    function selectedNodeId(scope = group) {
      return state.selected?.[scope] || (scope === main ? state.nodes[0]?.id : main);
    }

    function groupButtons() {
      const groups = Array.isArray(state.groups) ? state.groups : [main];
      return groups.map(name =>
        `<button class="group-button" type="button" data-action="group"
          data-group="${escape(name)}" aria-pressed="${name === group}">${escape(name)}</button>`
      ).join("");
    }

    function nodeMark(kind) {
      const marks = {
        shadowsocks: "SS", ss: "SS", vless: "VL", vmess: "VM",
        trojan: "TJ", anytls: "AT", http: "HT", socks5: "SK", socks: "SK"
      };
      return marks[String(kind || "").toLowerCase()] || String(kind || "N").slice(0, 2).toUpperCase();
    }

    function latencyParts(id) {
      const value = delays.get(id);
      if (!value) return { text: dash, quality: "none" };
      if (value.text === "测试中") return { text: "测试中", quality: "testing" };
      if (value.text === "无响应") return { text: "无响应", quality: "low" };
      const number = Number.parseInt(value.text, 10);
      const quality = number <= 80 ? "high" : number <= 180 ? "medium" : "low";
      return { text: value.text, quality };
    }

    function nodeRows() {
      if (!state.nodes?.length) {
        return '<p class="sia-empty">尚未导入节点。请在订阅面板导入 Clash YAML、节点链接或 Base64 订阅。</p>';
      }
      const selected = selectedNodeId();
      const nodes = nodeOrder === "delay" ? state.nodes.slice().sort((left, right) =>
        (sortedDelays.get(left.id) ?? Infinity) - (sortedDelays.get(right.id) ?? Infinity)) : state.nodes;
      const members = group === main
        ? nodes
        : [{ id: main, name: "跟随节点选择", kind: "" }, ...nodes];
      return members.map(node => {
        const isNode = node.id !== main;
        const active = node.id === selected;
        const latency = latencyParts(node.id);
        const testDisabled = !state.running || latency.quality === "testing" || busy;
        return `<div class="node-row" data-selected="${active}">
          <div class="node-identity">
            <span class="region-code" aria-hidden="true">${escape(isNode ? nodeMark(node.kind) : "F")}</span>
            <span class="node-copy">
              <span class="node-name"><span title="${escape(node.name)}">${escape(node.name)}</span>
                <span class="node-active-mark">当前</span></span>
              <span class="node-meta">${escape(isNode ? String(node.kind || "").toUpperCase() : "跟随主分组")}</span>
            </span>
          </div>
          <span class="latency" data-quality="${latency.quality}" data-delay="${escape(node.id)}">
            <span class="latency-bars" aria-hidden="true"><i></i><i></i><i></i></span>
            <span>${escape(latency.text)}</span>
          </span>
          <span class="node-actions">
            ${isNode ? button("测速", "delay", `data-id="${escape(node.id)}" ${testDisabled ? "disabled" : ""}`) : ""}
            ${button(active ? "已选" : "选择", "select",
              `data-id="${escape(node.id)}" ${active || busy ? "disabled" : ""}`, active ? "quiet selected" : "quiet")}
          </span>
        </div>`;
      }).join("");
    }

    function ruleRows() {
      if (!state) return "";
      const items = [];
      const filter = query.trim().toLowerCase();
      const append = (rule, index, source) => {
        const fields = [rule.value, rule.label, outbound(rule.outbound), types[rule.type], source];
        if (filter && !fields.join(" ").toLowerCase().includes(filter)) return;
        items.push(`<div class="rule-row">
          <span class="rule-copy">
            <strong>${escape(rule.value)}</strong>
            <small>${escape(types[rule.type] || rule.type)} · ${escape(rule.label || source)}</small>
          </span>
          <span class="rule-outbound">${escape(outbound(rule.outbound))}</span>
          ${index >= 0 ? `<span class="rule-actions">
            ${button("编辑", "edit", `data-index="${index}"`, "secondary")}
            ${button("删除", "delete", `data-index="${index}"`, "secondary")}
          </span>` : ""}
        </div>`);
      };
      (state.custom || []).forEach((rule, index) => append(rule, index, "自定义"));
      (state.rules || []).forEach(rule => append(rule, -1, "本地"));
      (state.built_in_rules || []).forEach(rule => append(rule, -1, "内置"));
      return items.join("") || '<p class="sia-empty">没有匹配的规则。</p>';
    }

    function ruleForm() {
      const selection = state.custom?.[edit] || {};
      const title = edit === null ? "添加自定义规则" : "编辑自定义规则";
      return `<form class="rule-form" data-form="rule">
            <div class="rule-form-grid">
              <label class="field"><span>类型</span><span class="select-wrap"><select name="type">
                ${Object.entries(types).map(([id, label]) => option(id, label, selection.type)).join("")}
              </select></span></label>
              <label class="field"><span>${title}</span><input required name="value" maxlength="244"
                value="${escape(selection.value)}" placeholder="example.com"></label>
              <label class="field"><span>出口</span><span class="select-wrap"><select name="outbound">
                ${["DIRECT", "REJECT", ...state.groups].map(tag => option(tag, outbound(tag), selection.outbound)).join("")}
              </select></span></label>
            </div>
            <div class="rule-form-actions">
              <button class="btn btn-primary" type="submit">${edit === null ? "添加规则" : "保存规则"}</button>
              ${edit === null ? "" : button("取消编辑", "cancel-edit", "", "secondary")}
            </div>
          </form>`;
    }

    function ruleCountText() {
      const count = `${state.custom?.length || 0} 条自定义 · ${state.rules?.length || 0} 条本地规则`;
      return state.built_in_rules?.length ? `${count} · ${state.built_in_rules.length} 条内置规则` : count;
    }

    function ruleDialog() {
      return `<dialog class="rule-dialog" aria-labelledby="rule-dialog-title">
        <div class="dialog-head">
          <div><h2 id="rule-dialog-title">分流规则</h2>
            <p>${state.built_in_rules?.length ? "按自定义、本地、内置的顺序匹配规则。" : "自定义规则优先于本地规则。"}</p></div>
          ${button("关闭", "rules-close", "", "secondary")}
        </div>
        <div class="dialog-body">
          <p class="dialog-notice" data-dialog-notice role="status" hidden></p>
          ${ruleForm()}
          <div class="rule-browser">
            <div class="rule-browser-head">
              <div><strong>规则列表</strong><small data-rule-count>${ruleCountText()}</small></div>
              <label class="rule-search"><span class="visually-hidden">查找规则</span>
                <input type="search" data-field="rule-query" value="${escape(query)}" placeholder="查找域名、地址或分类">
              </label>
            </div>
            <div class="rule-list" data-rule-list>${ruleRows()}</div>
          </div>
        </div>
      </dialog>`;
    }

    function proxyExtras() {
      if (state.platform === "windows") {
        return `<label class="switch-card system-proxy-card">
          <span class="switch-copy"><strong>Windows 系统代理</strong>
            <small>让使用 Windows 系统代理的应用通过 SIA 连接</small></span>
          <input class="switch-input" data-field="system" type="checkbox"
            aria-label="Windows 系统代理" ${state.system ? "checked" : ""}>
        </label>`;
      }
      if (state.platform === "android") {
        return `<div class="switch-card static-card">
          <span class="endpoint-port" aria-hidden="true">${icons.phone}</span>
          <span class="switch-copy"><strong>Android VPN</strong>
            <small data-vpn-status>${escape(androidVpnState())}</small></span>
          ${state.running ? button("连接 VPN", "vpn", "", "quiet") : ""}
        </div>`;
      }
      return "";
    }

    function localEndpoint() {
      return `<div class="endpoint-card"><span class="endpoint-port" aria-hidden="true">${icons.endpoint}</span>
        <span class="endpoint-copy"><span>本地监听</span><code>${escape(state.proxy || dash)}</code></span></div>`;
    }

    function lanScope() {
      return lanScopeDraft ?? (state.lan_scope === "all" ? "all" : "specific");
    }

    function lanForm() {
      if (state.platform !== "openwrt") return "";
      const clients = clientsDraft ?? state.clients ?? "";
      const scope = lanScope();
      const allDevices = scope === "all";
      return `<form class="lan-form lan-block ${allDevices ? "is-all" : ""}" data-form="lan" data-lan-form data-scope="${scope}">
        <div class="lan-form-head">
          <span class="lan-title">${icons.router}<strong>局域网 IPv4 TCP 与 DNS</strong></span>
          <label class="lan-switch"><input name="enable" type="checkbox" ${state.lan ? "checked" : ""}>启用转发</label>
        </div>
        <div class="lan-scope">
          <span class="field-label" id="lan-scope-label">转发范围</span>
          <div class="segmented segmented--two" role="group" aria-labelledby="lan-scope-label">
            <button class="segment" type="button" data-action="lan-scope" data-scope="all"
              aria-pressed="${allDevices}">所有设备</button>
            <button class="segment" type="button" data-action="lan-scope" data-scope="specific"
              aria-pressed="${!allDevices}">指定 IP</button>
          </div>
        </div>
        <div class="lan-row">
          <label class="field" data-lan-clients ${allDevices ? "hidden" : ""}>
            <span class="field-label">指定设备 IPv4</span>
            <input name="clients" value="${escape(clients)}" inputmode="decimal"
              placeholder="192.168.50.20, 192.168.50.21" autocomplete="off">
          </label>
          <button class="btn btn-secondary btn-small" type="submit">保存局域网设置</button>
        </div>
        <p class="lan-hint" data-lan-hint>${allDevices
          ? "转发已确认局域网接口内所有设备的 IPv4 TCP 连接与 DNS 查询；指定 IP 列表会保留。"
          : "仅转发所列设备的 IPv4 TCP 连接与 DNS 查询；其他设备保持原网络设置。"}</p>
      </form>`;
    }

    function paintLanScope() {
      const form = root.querySelector("[data-lan-form]");
      if (!form) return;
      const scope = lanScope();
      const allDevices = scope === "all";
      form.dataset.scope = scope;
      form.classList.toggle("is-all", allDevices);
      const field = form.querySelector("[data-lan-clients]");
      if (field) field.hidden = allDevices;
      form.querySelectorAll("[data-action='lan-scope']").forEach(item => {
        item.setAttribute("aria-pressed", String(item.dataset.scope === scope));
      });
      const hint = form.querySelector("[data-lan-hint]");
      if (hint) {
        hint.textContent = allDevices
          ? "转发已确认局域网接口内所有设备的 IPv4 TCP 连接与 DNS 查询；指定 IP 列表会保留。"
          : "仅转发所列设备的 IPv4 TCP 连接与 DNS 查询；其他设备保持原网络设置。";
      }
    }

    function architectureLabel() {
      const architecture = state.architecture || "";
      return ({ amd64: "x64", arm64: "ARM64" })[architecture] || architecture || "未知";
    }

    function deviceCard() {
      const info = platform();
      const icon = state.platform === "android" ? icons.phone : state.platform === "openwrt" ? icons.router : icons.desktop;
      const scope = lanScope();
      return `<section class="card" id="device" aria-labelledby="device-title">
        <header class="card-head"><div class="card-title"><h2 id="device-title">当前设备</h2></div>
          <div class="card-tools">${state.core_updates_enabled ? button("更新管理", "core-updates-open", "", "secondary btn-small") : ""}
            <span class="tiny-badge tiny-badge--brand">${escape(info.label)}</span></div></header>
        <div class="card-body">
          <div class="device-hero">
            <span class="device-symbol" aria-hidden="true">${icon}</span>
            <div><div class="device-title">${escape(info.name)}</div>
              <p>${escape(info.label)} · ${escape(architectureLabel())}</p></div>
          </div>
          <dl class="detail-list">
            <div class="detail-row"><dt>代理核心</dt><dd>${escape(engineLabel())}</dd></div>
            <div class="detail-row"><dt>运行版本</dt><dd>${escape(state.version || dash)}</dd></div>
            <div class="detail-row"><dt>监听地址</dt><dd><code>${escape(state.proxy || dash)}</code></dd></div>
            ${state.platform === "openwrt" ? `<div class="detail-row"><dt>局域网</dt>
              <dd>${state.lan ? (scope === "all" ? "所有设备" : "指定 IP") : "未启用"}</dd></div>` : ""}
            ${state.platform === "windows" ? `<div class="detail-row"><dt>系统代理</dt>
              <dd>${state.system ? (state.running ? "已启用" : "待启动") : "未启用"}</dd></div>` : ""}
          </dl>
        </div>
      </section>`;
    }

    function coreUpdateDialog() {
      const rows = [
        ["mihomo", "Mihomo"],
        ["sing-box", "sing-box"],
        ["geo", "规则库"],
        ["sia", "SIA 软件"],
      ].map(([item, name]) => `
        <div class="core-update-row" data-core-engine="${item}">
          <div>
            <strong>${name}</strong>
            <small><span data-core-installed>已安装 ${dash}</span> · <span data-core-latest aria-live="polite">正在查询…</span></small>
            <p data-core-error hidden></p>
            <small data-update-notice hidden></small>
          </div>
          ${button("更新", "core-update", `data-engine="${item}" aria-label="更新 ${name}" disabled`, "secondary btn-small")}
        </div>`).join("");
      return `<dialog class="rule-dialog core-update-dialog" aria-labelledby="core-update-title">
        <div class="dialog-head"><h2 id="core-update-title">更新管理</h2>
          ${button("关闭", "core-updates-close", "", "secondary btn-small")}</div>
        <div class="dialog-body"><div class="core-update-list">${rows}</div></div>
      </dialog>`;
    }

    function paintCoreUpdates(errorMessage = "", item = "") {
      const dialog = root.querySelector(".core-update-dialog");
      if (!dialog) return;
      const current = coreUpdateView;
      const checking = !current || current.phase === "checking";
      const working = coreUpdateBusy || Boolean(current?.phase);
      const outcomes = [...(current?.cores || []), current?.rule_library, current?.application];
      for (const row of dialog.querySelectorAll("[data-core-engine]")) {
        const engine = row.dataset.coreEngine;
        const value = outcomes.find(entry => entry?.engine === engine);
        const installed = value?.installed && engine === "geo" ? formatUpdated(value.installed) : value?.installed;
        const latest = value?.latest && engine === "geo" ? formatUpdated(value.latest) : value?.latest;
        row.querySelector("[data-core-installed]").textContent = "已安装 " + (installed || dash);
        row.querySelector("[data-core-latest]").textContent = checking ? "正在查询…" : "最新 " + (latest || dash);
        const rowError = row.querySelector("[data-core-error]");
        rowError.textContent = (errorMessage && (!item || item === engine) ? errorMessage : value?.error) || "";
        rowError.hidden = !rowError.textContent;
        const notice = row.querySelector("[data-update-notice]");
        notice.textContent = value?.notice || "";
        notice.hidden = !notice.textContent;
        const action = row.querySelector("[data-action='core-update']");
        const installReady = Boolean(android?.installUpdate && current?.android_package &&
          engine !== "geo" && value?.can_update);
        action.dataset.install = String(installReady);
        if (current?.engine === engine && current.phase) {
          action.textContent = current.phase === "applying" ? "正在应用…" : "正在下载…";
        } else {
          action.textContent = installReady ? "安装" : value?.latest && !value.can_update ? "已是最新" : "更新";
        }
        action.disabled = working || !value?.can_update;
      }
    }

    async function readCoreUpdates() {
      const serial = ++coreUpdateSerial;
      try {
        const result = await api("core-updates");
        if (!coreUpdatesOpen || serial !== coreUpdateSerial) return;
        coreUpdateView = result;
        paintCoreUpdates();
        if (result.phase) coreUpdateTimer = window.setTimeout(readCoreUpdates, 1000);
      } catch (failure) {
        if (!coreUpdatesOpen || serial !== coreUpdateSerial) return;
        paintCoreUpdates(failure.message);
        if (coreUpdateView?.phase) coreUpdateTimer = window.setTimeout(readCoreUpdates, 1500);
      }
    }

    async function runCoreOperation(action, engine) {
      if (coreUpdateBusy || coreUpdateView?.phase) return;
      coreUpdateBusy = true;
      window.clearTimeout(coreUpdateTimer);
      const serial = ++coreUpdateSerial;
      paintCoreUpdates();
      try {
        await api("change", { action, engine });
        if (!coreUpdatesOpen || serial !== coreUpdateSerial) return;
        coreUpdateBusy = false;
        await readCoreUpdates();
      } catch (failure) {
        if (!coreUpdatesOpen || serial !== coreUpdateSerial) return;
        coreUpdateBusy = false;
        paintCoreUpdates(failure.message, engine);
      }
    }

    function subscriptionTaskInfo() {
      const task = state?.subscription_task;
      if (!task) return null;
      const finished = !task.running;
      let copy = "";
      if (task.running) {
        copy = task.cancelled ? "正在取消更新…" : `正在更新 ${Number(task.done) || 0}/${Number(task.total) || 0}`;
      } else if (task.cancelled) {
        copy = "更新已取消，原节点和时间保持不变。";
      } else if (task.error) {
        copy = task.error;
      } else {
        copy = "订阅更新完成。";
      }
      return { task, finished, copy };
    }

    function openWrtSourceRows() {
      const sources = Array.isArray(state.subscription_sources) ? state.subscription_sources : [];
      if (!sources.length) {
        return '<li class="subscription-empty">尚未添加订阅。添加后可按来源单独更新或删除。</li>';
      }
      const task = state.subscription_task;
      const updating = new Set(task?.running && !task.cancelled ? task.targets || [] : []);
      return sources.map(source => {
        const active = updating.has(source.id);
        return `<li class="subscription-item" data-source="${escape(source.id)}">
          <div class="subscription-source-copy">
            <h3>${escape(source.name)}</h3>
            <p class="subscription-meta">${Number(source.count) || 0} 个节点 · 更新于 ${escape(formatUpdated(source.updated))}</p>
            <p class="subscription-error ${source.failed ? "" : "is-ok"}" ${active || source.failed ? "" : "hidden"}>
              ${escape(active ? "正在更新，当前节点暂不受影响" : source.status)}
            </p>
          </div>
          <div class="subscription-actions">
            ${button("更新", "subscription-update", `data-id="${escape(source.id)}" ${task?.running ? "disabled" : ""}`, "secondary btn-small")}
            ${button("编辑", "subscription-edit", `data-id="${escape(source.id)}" ${task?.running ? "disabled" : ""}`, "secondary btn-small")}
            ${button("删除", "subscription-delete", `data-id="${escape(source.id)}" ${task?.running ? "disabled" : ""}`, "secondary btn-small")}
          </div>
        </li>`;
      }).join("");
    }

    function subscriptionSourceForm() {
      if (!subscriptionEdit) return "";
      const editing = subscriptionEdit.mode === "edit";
      return `<form class="subscription-form" data-form="subscription-source">
        <div class="subscription-form-head">
          <h3>${editing ? "编辑订阅" : "添加订阅"}</h3>
          <span>${editing ? "链接留空时保留原链接" : "链接只保存在路由器本机"}</span>
        </div>
        <div class="subscription-fields">
          <label class="field"><span>名称${editing ? "" : "（选填）"}</span>
            <input name="name" maxlength="60" autocomplete="off" value="${escape(subscriptionNameDraft)}"
              placeholder="例如：备用线路" ${editing ? "required" : ""}></label>
          <label class="field"><span>订阅链接${editing ? "（选填）" : ""}</span>
            <input name="url" type="password" autocomplete="off" value="${escape(subscriptionURLDraft)}"
              placeholder="${editing ? "留空保留原链接" : "粘贴 HTTP 或 HTTPS 链接"}" ${editing ? "" : "required"}></label>
        </div>
        <div class="subscription-actions">
          ${button("取消", "subscription-form-close", "", "secondary btn-small")}
          <button class="btn btn-primary btn-small" type="submit">${editing ? "保存修改" : "导入订阅"}</button>
        </div>
      </form>`;
    }

    function connectivityResultText(id) {
      return connectivityResults.get(id)?.text || "点击检测";
    }

    function connectionTests() {
      return `<section class="connection-tests" aria-labelledby="connection-tests-title">
        <h3 id="connection-tests-title">连接测试</h3>
        <div class="connection-test-grid">
          ${connectivityTargets.map(target => {
            const result = connectivityResults.get(target.id);
            const stateName = result?.state || "idle";
            return `<button class="btn btn-secondary btn-small connection-test-button"
              type="button" data-action="site-test" data-site-id="${escape(target.id)}"
              data-state="${escape(stateName)}" ${stateName === "testing" ? "disabled" : ""}>
              <strong>${escape(target.label)}</strong>
              <span class="connection-test-result" data-site-result="${escape(target.id)}">${escape(connectivityResultText(target.id))}</span>
            </button>`;
          }).join("")}
        </div>
        <p class="visually-hidden" role="status" data-site-status></p>
      </section>`;
    }

    function subscriptionSourcesCard() {
      const sources = Array.isArray(state.subscription_sources) ? state.subscription_sources : [];
      const taskInfo = subscriptionTaskInfo();
      const running = Boolean(taskInfo?.task?.running);
      return `<section class="card" id="subscription" aria-labelledby="subscription-title">
        <header class="card-head"><div class="card-title"><h2 id="subscription-title">订阅</h2>
          <span class="tiny-badge ${sources.length ? "tiny-badge--live" : ""}">${sources.length ? `${sources.length} 条` : "待导入"}</span></div>
          <div class="card-tools">
            ${button(running ? "取消更新" : "更新全部", running ? "subscription-cancel" : "subscription-update-all",
              running || !sources.length ? (running ? "" : "disabled") : "", "secondary btn-small")}
            ${button("添加订阅", "subscription-form-open", running ? "disabled" : "", "secondary btn-small")}
            ${button("管理规则", "rules-open", "", "secondary btn-small")}
          </div></header>
        <div class="card-body">
          ${taskInfo ? `<div class="subscription-progress" data-running="${taskInfo.task.running}" data-error="${Boolean(!taskInfo.task.running && taskInfo.task.error)}"
            role="status"><span class="subscription-progress-dot" aria-hidden="true"></span><span>${escape(taskInfo.copy)}</span></div>` : ""}
          <ul class="subscription-list" aria-label="已添加的订阅">${openWrtSourceRows()}</ul>
          ${subscriptionSourceForm()}
          <div class="subscription-footer"><span class="subscription-total">${sources.length
            ? `${sources.length} 条订阅 · ${state.nodes?.length || 0} 个去重节点`
            : "尚未添加订阅"}</span></div>
          ${connectionTests()}
        </div>
      </section>`;
    }

    function subscriptionCard() {
      if (fullDashboard()) return subscriptionSourcesCard();
      const source = state.has_url ? "已保存订阅" : "尚未导入订阅";
      const badge = state.has_url ? "可更新" : "待导入";
      const submitLabel = state.has_url ? "更新订阅" : "导入订阅";
      const skipped = state.skipped ? ` · 跳过 ${state.skipped} 项` : "";
      return `<section class="card" id="subscription" aria-labelledby="subscription-title">
        <header class="card-head"><div class="card-title"><h2 id="subscription-title">订阅</h2>
          <span class="tiny-badge ${state.has_url ? "tiny-badge--live" : ""}">${badge}</span></div>
          <div class="card-tools">${button("管理规则", "rules-open", "", "secondary btn-small")}</div></header>
        <div class="card-body">
          <div class="subscription-source"><span class="source-icon" aria-hidden="true">${icons.subscription}</span>
            <span class="source-copy"><strong>${source}</strong>
              <span>${state.nodes?.length || 0} 个节点${escape(skipped)}</span></span></div>
          <form class="subscription-form" data-form="subscription">
            <label class="field"><span>订阅链接</span>
              <input name="url" type="password" autocomplete="off" value="${escape(draft)}"
                placeholder="${state.has_url ? "留空更新已保存的链接" : "粘贴 HTTP 或 HTTPS 订阅链接"}"></label>
            <div class="sub-footer"><p>最近更新 <strong>${escape(formatUpdated(state.updated))}</strong></p>
              ${button(submitLabel, "subscription", "", state.has_url ? "secondary" : "primary")}</div>
          </form>
        </div>
      </section>`;
    }

    function filteredLogs() {
      const lines = Array.isArray(state.logs) ? state.logs : [];
      if (!fullDashboard() || logLevel === "detail") return lines.slice().reverse();
      const levels = Array.isArray(state.log_levels) ? state.log_levels : [];
      return lines.filter((_, index) => levels[index] === "switch" ||
        (logLevel === "run" && levels[index] === "run")).reverse();
    }

    function logRows(lines) {
      return lines.map(line => {
        const match = /^(\d{2}:\d{2}:\d{2})\s+(.*)$/.exec(line);
        return `<li class="log-item"><time class="log-time">${escape(match ? match[1] : "")}</time>
          <span class="log-copy">${escape(match ? match[2] : line)}</span></li>`;
      }).join("") || '<li class="log-empty">暂无运行记录。</li>';
    }

    function logsCard() {
      const controls = fullDashboard() ? `<div class="log-levels" role="group" aria-label="日志级别">
        ${Object.entries(logLevels).map(([level, label]) =>
          button(label, "log-level", `data-level="${level}" aria-pressed="${level === logLevel}"`, "log-level")
        ).join("")}</div>` : "";
      return `<section class="card logs-card" id="logs" aria-labelledby="logs-title">
        <header class="card-head"><div class="card-title"><h2 id="logs-title">运行日志</h2></div>
          <div class="card-tools">${controls}${button("查看最新", "log-latest", "hidden", "secondary btn-small log-jump")}
            ${button("清空", "clear-logs", state.logs?.length ? "" : "disabled", "secondary btn-small")}</div></header>
        <div class="card-body" data-log-viewport><ol class="log-list">${logRows(displayedLogs)}</ol></div>
      </section>`;
    }

    function paintLogs(reset = false) {
      const card = root.querySelector("#logs");
      const viewport = card?.querySelector("[data-log-viewport]");
      if (!viewport) return;
      const lines = filteredLogs();
      const changed = lines.length !== displayedLogs.length || lines.some((line, index) => line !== displayedLogs[index]);
      const latest = card.querySelector("[data-action='log-latest']");
      card.querySelector("[data-action='clear-logs']").disabled = !state.logs?.length;
      if (!reset && viewport.scrollTop > 1) {
        latest.hidden = !changed || !lines.length;
        return;
      }
      if (reset) viewport.scrollTop = 0;
      if (changed) {
        displayedLogs = lines;
        viewport.querySelector(".log-list").innerHTML = logRows(lines);
      }
      latest.hidden = true;
    }

    function activityCard() {
      return `<section class="card activity-card" id="connections" aria-labelledby="connections-title">
        <header class="card-head"><div class="card-title"><h2 id="connections-title">活动连接</h2>
          <span class="tiny-badge tiny-badge--brand" data-truncation hidden>已截断</span></div></header>
        <div class="card-body">
          <div class="activity-summary" aria-label="流量与活动连接概览">
            <article class="traffic-summary" data-summary="upload">
              <span class="traffic-label">${icons.upload}上传</span>
              <span class="traffic-speed"><strong data-metric="upload-rate">${dash}</strong><span data-unit="upload-rate"></span></span>
              <span class="traffic-total">累计 <strong data-metric="upload-total">${dash}</strong></span>
            </article>
            <article class="traffic-summary" data-summary="download">
              <span class="traffic-label">${icons.download}下载</span>
              <span class="traffic-speed"><strong data-metric="download-rate">${dash}</strong><span data-unit="download-rate"></span></span>
              <span class="traffic-total">累计 <strong data-metric="download-total">${dash}</strong></span>
            </article>
            <article class="connection-summary" data-summary="connections">
              <span class="traffic-label">活动连接</span>
              <span class="traffic-speed"><strong data-metric="connections">${dash}</strong><span>个</span></span>
            </article>
          </div>
          <div class="connection-view" data-connection-view tabindex="0"
            role="region" aria-label="活动连接列表" hidden>
            <table class="connection-table">
              <caption class="visually-hidden">当前活动连接</caption>
              <thead><tr><th scope="col">来源</th><th scope="col">目标</th>
                <th scope="col">规则 / 分组</th><th scope="col">实际出口</th></tr></thead>
              <tbody data-connection-rows></tbody>
            </table>
          </div>
          <div class="connection-empty" data-connection-empty>
            <span data-connection-empty-copy>正在读取实时连接…</span>
            <button class="btn btn-secondary btn-small" type="button" data-activity-action data-action="telemetry-retry" hidden>重试统计</button>
          </div>
          <p class="connection-note" data-connection-note hidden></p>
        </div>
      </section>`;
    }

    function batchRunning() {
      return Boolean(localBatch?.running || (nodeControls() && state.batch?.running));
    }

    function batchButtonLabel() {
      if (batchRunning()) return "停止测速";
      if (localBatch?.total || state.batch?.total) return "重新测速";
      return "批量测速";
    }

    function batchButtonDisabled() {
      if (nodeControls() && state.batch?.running) return false;
      return !state.running || !state.nodes?.length || busy;
    }

    function failoverSettings() {
      const value = state?.failover || {};
      const periodic = state?.periodic_test || {};
      const minutes = Number(periodic.minutes);
      return {
        enabled: Boolean(value.enabled),
        scope: value.scope === "specific" ? "specific" : "all",
        nodeIds: Array.isArray(value.node_ids) ? value.node_ids : [],
        candidateCount: Number(value.candidate_count) || 0,
        periodicEnabled: Boolean(periodic.enabled),
        periodicMinutes: Number.isInteger(minutes) && minutes > 0 ? minutes : 20
      };
    }

    function failoverStatusText() {
      if (!nodeControls()) return "";
      const settings = failoverSettings();
      if (!settings.enabled) return "自动切换已关闭";
      if (settings.scope === "specific" && settings.nodeIds.length === 0) {
        return "自动切换需重新指定候选节点";
      }
      if (settings.scope === "specific") {
        const schedule = settings.periodicEnabled ? ` · 每 ${settings.periodicMinutes} 分钟择优` : "";
        return `自动切换已开启 · 指定 ${settings.nodeIds.length} 个节点${schedule}`;
      }
      const schedule = settings.periodicEnabled ? ` · 每 ${settings.periodicMinutes} 分钟择优` : "";
      return `自动切换已开启 · 所有节点（${state.nodes?.length || 0} 个）${schedule}`;
    }

    function failoverCandidateRows() {
      const queryText = failoverQuery.trim().toLocaleLowerCase("zh-CN");
      const nodes = (state.nodes || []).filter(node => {
        if (!queryText) return true;
        return [node.name, node.id, node.kind].some(value =>
          String(value || "").toLocaleLowerCase("zh-CN").includes(queryText)
        );
      });
      if (!nodes.length) {
        return `<p class="candidate-empty">${queryText ? "没有匹配的节点。" : "尚未导入节点。"}</p>`;
      }
      return nodes.map(node => `<label class="candidate-item">
        <input type="checkbox" data-failover-node="${escape(node.id)}"
          ${failoverNodeDraft.has(node.id) ? "checked" : ""}>
        <span class="candidate-copy"><strong>${escape(node.name)}</strong>
          <span>${escape(String(node.kind || "节点").toUpperCase())} · <code>${escape(node.id)}</code></span></span>
      </label>`).join("");
    }

    function failoverCandidateCount() {
      if (failoverScopeDraft === "all") return `${state.nodes?.length || 0} 个候选节点`;
      return `已选 ${failoverNodeDraft.size} 个节点`;
    }

    function failoverSaveDisabled() {
      const minutes = Number(periodicMinutesDraft);
      const invalidPeriodic = periodicEnabledDraft &&
        (!Number.isInteger(minutes) || minutes < 1 || minutes > 153722867);
      return busy || invalidPeriodic || failoverEnabledDraft &&
        ((failoverScopeDraft === "all" && !state.nodes?.length) ||
          (failoverScopeDraft === "specific" && failoverNodeDraft.size === 0));
    }

    function paintFailoverDraft(refreshCandidates = true) {
      const form = root.querySelector("[data-form='failover']");
      if (!form) return;
      const pane = form.querySelector("[data-failover-pane]");
      if (pane) pane.hidden = failoverScopeDraft !== "specific";
      if (refreshCandidates && failoverScopeDraft === "specific") {
        const list = form.querySelector("[data-failover-candidates]");
        if (list) list.innerHTML = failoverCandidateRows();
      }
      const count = form.querySelector("[data-failover-count]");
      if (count) count.textContent = failoverCandidateCount();
      const periodic = form.querySelector("[name='periodic']");
      const minutes = form.querySelector("[name='periodic_minutes']");
      if (periodic) {
        periodic.checked = periodicEnabledDraft;
        periodic.disabled = !failoverEnabledDraft;
      }
      if (minutes) {
        minutes.value = periodicMinutesDraft;
        minutes.disabled = !failoverEnabledDraft || !periodicEnabledDraft;
        minutes.required = !minutes.disabled;
      }
      const save = form.querySelector("button[type='submit']");
      if (save) save.disabled = failoverSaveDisabled();
    }

    function periodicControls() {
      return `<div class="periodic-test">
        <label class="periodic-toggle"><input type="checkbox" name="periodic"
          ${periodicEnabledDraft ? "checked" : ""} ${failoverEnabledDraft ? "" : "disabled"}>
          <strong>定时测速并切到最快</strong></label>
        <label class="periodic-interval"><span>每隔</span>
          <input type="number" name="periodic_minutes" min="1" max="153722867" step="1"
            value="${escape(periodicMinutesDraft)}" aria-label="定时测速间隔（分钟）"
            ${failoverEnabledDraft && periodicEnabledDraft ? "" : "disabled"}>
          <span>分钟</span></label>
      </div>`;
    }

    function failoverDialog() {
      if (!failoverOpen || !nodeControls()) return "";
      return `<dialog class="rule-dialog failover-dialog" id="failover"
        aria-labelledby="failover-title">
        <div class="dialog-head"><h2 id="failover-title">自动切换</h2>
          ${button("关闭", "failover-close", "", "secondary btn-small")}</div>
        <form class="dialog-body" data-form="failover">
          <label class="failover-enabled"><strong>启用自动切换</strong>
            <input type="checkbox" name="enabled" ${failoverEnabledDraft ? "checked" : ""}></label>
          <p class="failover-help">当前节点连续两次无响应时，从所选范围切换到延迟最低的可用节点。</p>
          <fieldset class="scope-fieldset"><legend>候选节点范围</legend>
            <div class="scope-choices">
              <label><input type="radio" name="scope" value="all"
                ${failoverScopeDraft === "all" ? "checked" : ""}>所有节点</label>
              <label><input type="radio" name="scope" value="specific"
                ${failoverScopeDraft === "specific" ? "checked" : ""}>指定节点</label>
            </div>
          </fieldset>
          <div class="candidate-pane" data-failover-pane ${failoverScopeDraft === "specific" ? "" : "hidden"}>
            <label class="field"><span>搜索节点</span>
              <input type="search" name="query" value="${escape(failoverQuery)}"
                placeholder="输入名称、协议或节点 ID" autocomplete="off"></label>
            <div class="candidate-list" data-failover-candidates>${failoverScopeDraft === "specific" ? failoverCandidateRows() : ""}</div>
          </div>
          ${periodicControls()}
          <p class="dialog-notice" data-dialog-notice role="status" hidden></p>
          <div class="failover-footer">
            <span class="failover-count" data-failover-count>${escape(failoverCandidateCount())}</span>
            <div class="failover-actions">
              ${button("取消", "failover-close", "", "secondary btn-small")}
              <button class="btn btn-primary btn-small" type="submit"
                ${failoverSaveDisabled() ? "disabled" : ""}>保存设置</button>
            </div>
          </div>
        </form>
      </dialog>`;
    }

    function resourceRow() {
      return `<div class="resource-row proxy-resources" role="group" aria-label="系统资源">
        <article class="resource-item"><span class="resource-label">内存占用</span>
          <p class="resource-value"><strong data-resource="memory">${dash}</strong><span class="resource-unit" data-resource-unit="memory"></span></p></article>
        <article class="resource-item"><span class="resource-label">CPU 占用</span>
          <p class="resource-value"><strong data-resource="cpu">${dash}</strong><span class="resource-unit" data-resource-unit="cpu"></span></p></article>
        <article class="resource-item"><span class="resource-label">CPU 温度</span>
          <p class="resource-value"><strong data-resource="temperature">${dash}</strong><span class="resource-unit" data-resource-unit="temperature"></span></p></article>
        <article class="resource-item"><span class="resource-label">系统负载</span>
          <p class="resource-value"><strong data-resource="load">${dash}</strong></p></article>
      </div>`;
    }

    function nodesCard() {
      const settings = failoverSettings();
      const autoButton = nodeControls()
        ? button(settings.enabled ? "自动切换已开启" : "自动切换", "failover-open", "",
          settings.enabled ? "secondary btn-small is-automatic" : "secondary btn-small")
        : "";
      return `<section class="card nodes-card" id="nodes" aria-labelledby="nodes-title">
        <header class="card-head"><div class="card-title"><h2 id="nodes-title">节点</h2>
          <span class="tiny-badge">${state.nodes?.length || 0} 个节点</span></div>
          <div class="card-tools">${nodeControls() ? `<span class="select-wrap node-order">
            <select data-field="node-order" aria-label="节点排序">
              ${option("default", "默认排序", nodeOrder)}${option("delay", "延迟排序", nodeOrder)}
            </select></span>` : ""}${autoButton}${button(batchButtonLabel(), "batch",
            batchButtonDisabled() ? "disabled" : "", "secondary btn-small")}</div></header>
        <div class="card-body">
          <div class="group-selector" role="group" aria-label="SIA 分组选择">${groupButtons()}</div>
          <div class="node-list" aria-live="polite">${nodeRows()}</div>
          <div class="node-status"><span>${escape(group)} · ${state.nodes?.length || 0} 个可选节点</span>
            ${nodeControls() ? `<span class="failover-status" data-failover-status>${escape(failoverStatusText())}</span>` : ""}
            <span data-batch-status></span></div>
        </div>
      </section>`;
    }

    function dashboard() {
      const info = platform();
      const extras = proxyExtras();
      const consoleLabel = fullDashboard() ? `${info.label} 控制台` : "连接控制台";
      return `<header class="top-shell app-header">
        <a class="skip-link" href="#workspace">跳到工作区</a>
        <div class="shell topbar header-inner">
          <a class="brand" href="#workspace" aria-label="SIA ${escape(consoleLabel)}">
            <span class="brand-glyph" aria-hidden="true"><span class="brand-lines"><span></span><span></span><span></span></span></span>
            <span class="brand-copy"><span class="brand-word">SIA</span><span class="brand-sub">${escape(consoleLabel)}</span></span>
          </a>
          <div class="header-state">
            <span class="header-route" data-header-route>${headerRoute()}</span>
            <span class="header-run ${state.running ? "" : "is-stopped"}" data-header-run>
              <span class="run-dot" aria-hidden="true"></span><span data-header-state>${escape(connectionLabel())}</span>
            </span>
          </div>
        </div>
      </header>
      <main class="shell" id="workspace">
        <h1 class="visually-hidden">SIA ${escape(info.label)} 代理控制台</h1>
        <div class="sia-notice" role="status" aria-live="polite" data-error="${error}" ${note ? "" : "hidden"}>${escape(note)}</div>
        <div class="dashboard">
          <div class="dashboard-column left-column">
            <section class="card proxy-card" id="proxy" aria-labelledby="proxy-title">
              <header class="card-head"><div class="card-title"><h2 id="proxy-title">代理运行</h2></div>
                <span class="tiny-badge ${state.running ? "tiny-badge--live" : "tiny-badge--danger"}" data-proxy-badge>${state.running ? "运行中" : "已停止"}</span></header>
              <div class="card-body">
                <div class="proxy-status">
                  <div class="status-seal" data-status-seal data-running="${state.running}" aria-hidden="true"><span class="status-dot"></span></div>
                  <div class="status-copy"><span class="meta-label">代理状态</span>
                    <div class="proxy-state-title" data-live-title>${escape(connectionLabel())}</div>
                    <p data-live-description>${escape(connectionDescription())}</p></div>
                  ${button(state.running ? "停止代理" : "启动代理", state.running ? "stop" : "start",
                    "", state.running ? "primary" : "primary stopped")}
                </div>
                <div class="control-sheet">
                  <div class="control-row">
                    <div class="field"><span id="mode-label">连接模式</span>
                      <div class="segmented" role="group" aria-labelledby="mode-label">${Object.keys(modes).map(mode => modeButton(mode, state.mode)).join("")}</div>
                    </div>
                    <label class="field"><span>代理核心</span><span class="select-wrap">
                      <select data-field="engine">${option("mihomo", "Mihomo", state.engine)}${option("sing-box", "sing-box", state.engine)}</select>
                    </span></label>
                  </div>
                  ${fullDashboard() ? extras : `<div class="connection-row">${extras}${localEndpoint()}</div>`}
                  ${lanForm()}
                </div>
                ${fullDashboard() ? resourceRow() : ""}
              </div>
            </section>
            ${nodesCard()}
          </div>
          <div class="dashboard-column right-column">
            <div class="right-overview">
              ${deviceCard()}
              ${subscriptionCard()}
            </div>
            ${logsCard()}
          </div>
        </div>
        ${fullDashboard() ? activityCard() : ""}
        <footer class="workspace-footer"><span class="footer-brand">SIA CONNECTION</span>
          <span>${escape(info.label)} · ${escape(state.version || dash)} · ${escape(architectureLabel())}</span></footer>
      </main>`;
    }

    function errorView(text) {
      root.innerHTML = `<div class="sia-error-state"><div class="brand-glyph" aria-hidden="true">
        <span class="brand-lines"><span></span><span></span><span></span></span></div>
        <div><h1>无法读取 SIA</h1><p>${escape(text)}</p>
          ${button("重新连接", "retry", "", "primary")}</div></div>`;
    }

    function modalOpen() {
      return rulesOpen || failoverOpen || coreUpdatesOpen;
    }

    function openDialog(markup, focus) {
      root.insertAdjacentHTML("beforeend", markup);
      const dialog = root.lastElementChild;
      try {
        dialog.showModal();
      } catch {
        dialog.setAttribute("open", "");
      }
      if (focus) dialog.querySelector(focus)?.focus({ preventScroll: true });
    }

    function captureConnectionSnapshot() {
      const view = root.querySelector("[data-connection-view]");
      const rows = root.querySelector("[data-connection-rows]");
      if (!view || !rows || view.hidden || view.scrollTop <= 1) return connectionSnapshot;
      connectionSnapshot = { markup: rows.innerHTML, scrollTop: view.scrollTop };
      return connectionSnapshot;
    }

    function restoreConnectionSnapshot() {
      if (!connectionSnapshot) return;
      const view = root.querySelector("[data-connection-view]");
      const rows = root.querySelector("[data-connection-rows]");
      const empty = root.querySelector("[data-connection-empty]");
      if (!view || !rows) return;
      rows.innerHTML = connectionSnapshot.markup;
      view.hidden = false;
      if (empty) empty.hidden = true;
      view.scrollTop = connectionSnapshot.scrollTop;
      window.requestAnimationFrame(() => {
        applyConnectionWindow();
        view.scrollTop = connectionSnapshot?.scrollTop ?? 0;
      });
    }

    function render({ nodeScrollTop = null } = {}) {
      if (!state || !root.isConnected) return;
      if (modalOpen()) {
        deferredRender = true;
        return;
      }
      deferredRender = false;
      root.dataset.platform = state.platform || "";
      const currentList = root.querySelector(".node-list");
      const scrollTop = nodeScrollTop === null ? currentList?.scrollTop || 0 : nodeScrollTop;
      const logScrollTop = root.querySelector("[data-log-viewport]")?.scrollTop || 0;
      captureConnectionSnapshot();
      const groups = Array.isArray(state.groups) ? state.groups : [main];
      if (!groups.includes(group)) group = main;
      root.innerHTML = dashboard();
      const nextList = root.querySelector(".node-list");
      if (nextList) nextList.scrollTop = scrollTop;
      const logViewport = root.querySelector("[data-log-viewport]");
      if (logViewport) logViewport.scrollTop = logScrollTop;
      paintLogs();
      restoreConnectionSnapshot();
      renderedSnapshot = snapshot(state);
      paintLiveStatus();
      paintTelemetry();
      paintBatchStatus();
    }

    function paintLiveStatus() {
      if (!state || modalOpen()) return;
      const title = root.querySelector("[data-live-title]");
      const description = root.querySelector("[data-live-description]");
      if (title) title.textContent = connectionLabel();
      if (description) description.textContent = connectionDescription();
      const badge = root.querySelector("[data-proxy-badge]");
      if (badge) {
        badge.textContent = state.running ? "运行中" : "已停止";
        badge.classList.toggle("tiny-badge--live", state.running);
        badge.classList.toggle("tiny-badge--danger", !state.running);
      }
      const seal = root.querySelector("[data-status-seal]");
      if (seal) seal.dataset.running = String(state.running);
      const headerRun = root.querySelector("[data-header-run]");
      if (headerRun) headerRun.classList.toggle("is-stopped", !state.running);
      const headerState = root.querySelector("[data-header-state]");
      if (headerState) headerState.textContent = connectionLabel();
      const headerRouteElement = root.querySelector("[data-header-route]");
      if (headerRouteElement) headerRouteElement.innerHTML = headerRoute();
      const vpnStatus = root.querySelector("[data-vpn-status]");
      if (vpnStatus) vpnStatus.textContent = androidVpnState();
      const toggle = root.querySelector("[data-action='start'], [data-action='stop']");
      if (toggle) {
        toggle.dataset.action = state.running ? "stop" : "start";
        toggle.textContent = state.running ? "停止代理" : "启动代理";
        toggle.classList.toggle("stopped", !state.running);
      }
      root.querySelectorAll("[data-action='delay']").forEach(item => {
        item.disabled = !state.running || delays.get(item.dataset.id)?.text === "测试中";
      });
      const batchButton = root.querySelector("[data-action='batch']");
      if (batchButton) batchButton.disabled = batchButtonDisabled();
    }

    function updateRuleList(keepScroll = false) {
      const list = root.querySelector("[data-rule-list]");
      if (!list) return;
      const position = keepScroll ? list.scrollTop : 0;
      list.innerHTML = ruleRows();
      list.scrollTop = position;
      const count = root.querySelector("[data-rule-count]");
      if (count) count.textContent = ruleCountText();
    }

    function paintRuleForm(focus = false) {
      const form = root.querySelector("[data-form='rule']");
      if (!form) return;
      form.insertAdjacentHTML("afterend", ruleForm());
      const replacement = form.nextElementSibling;
      form.remove();
      if (focus) replacement.querySelector("[name='value']")?.focus({ preventScroll: true });
    }

    async function mutate(payload, done) {
      if (busy) return;
      const wasRunning = state?.running;
      busy = true;
      epoch++;
      telemetrySerial++;
      batchPollSerial++;
      batchPolling = false;
      message("正在处理…");
      if (failoverOpen) paintFailoverDraft(false);
      try {
        state = await api("change", payload);
        if (done) done();
        if (payload.action === "start" && !wasRunning) telemetry = null;
        if (payload.action === "engine") telemetry = null;
        if (payload.action === "lan") {
          clientsDraft = null;
          lanScopeDraft = null;
        }
        const messages = {
          start: "代理已启动",
          stop: "代理已停止",
          "clear-logs": "运行日志已清空",
          subscription: "订阅已更新",
          "subscription-add": "正在添加订阅…",
          "subscription-update": "正在更新订阅…",
          "subscription-update-all": "正在更新全部订阅…",
          "subscription-edit": payload.url ? "正在替换订阅…" : "订阅名称已保存",
          "subscription-delete": "订阅已删除",
          "subscription-cancel": "正在取消订阅更新…",
          lan: "局域网设置已保存",
          "rule-add": "自定义规则已添加",
          "rule-edit": "自定义规则已保存",
          "rule-delete": "自定义规则已删除",
          failover: payload.enabled ? "自动切换设置已保存" : "自动切换已关闭",
          "batch-start": "批量测速已启动",
          "batch-cancel": "批量测速已停止"
        };
        message(messages[payload.action] || "设置已保存");
      } catch (failure) {
        message(failure.message, true);
      } finally {
        busy = false;
        if (failoverOpen) paintFailoverDraft(false);
        render();
        syncBatchPolling();
        measureForNodeOrder();
        if (payload.action === "start") window.setTimeout(() => void pollTelemetry(), 0);
      }
    }

    function updateDelay(id, text) {
      delays.set(id, { text });
      if (modalOpen()) {
        deferredRender = true;
        return;
      }
      const element = Array.from(root.querySelectorAll("[data-delay]"))
        .find(item => item.dataset.delay === id);
      if (!element) return;
      const value = latencyParts(id);
      element.dataset.quality = value.quality;
      const label = element.querySelector("span:last-child");
      if (label) label.textContent = value.text;
      if (id === (state?.selected?.[main] || state?.nodes?.[0]?.id)) paintLiveStatus();
    }

    function redrawNodeOrder() {
      if (modalOpen()) {
        deferredRender = true;
        return;
      }
      const list = root.querySelector(".node-list");
      if (!list) return;
      const scrollTop = list.scrollTop;
      const active = document.activeElement;
      const focus = list.contains(active) ? active.dataset : null;
      list.innerHTML = nodeRows();
      list.scrollTop = scrollTop;
      if (focus?.id && focus.action) {
        list.querySelector(`[data-id="${CSS.escape(focus.id)}"][data-action="${CSS.escape(focus.action)}"]`)?.focus({ preventScroll: true });
      }
    }

    function applyDelayOrder() {
      if (nodeOrder !== "delay") return;
      sortedDelays.clear();
      for (const [id, value] of delays) {
        const delay = Number.parseInt(value.text, 10);
        if (Number.isFinite(delay) && delay > 0) sortedDelays.set(id, delay);
      }
      redrawNodeOrder();
    }

    function measureForNodeOrder() {
      if (!sortTestPending || !root.isConnected || busy || modalOpen() || !state?.running || !state.nodes?.length) return;
      sortTestPending = false;
      if (!batchRunning()) void mutate({ action: "batch-start" });
    }

    async function test(id) {
      if (delays.get(id)?.text === "测试中") return;
      updateDelay(id, "测试中");
      try {
        const result = await api("delay", { id });
        if (Number.isFinite(Number(result.delay))) updateDelay(id, `${Number(result.delay)} ms`);
        else updateDelay(id, "无响应");
      } catch {
        updateDelay(id, "无响应");
      }
      if (!batchRunning()) applyDelayOrder();
    }

    function paintConnectivityResult(id, value) {
      const button = root.querySelector(`[data-action="site-test"][data-site-id="${id}"]`);
      const label = root.querySelector(`[data-site-result="${id}"]`);
      if (button) {
        button.dataset.state = value.state;
        button.disabled = value.state === "testing";
      }
      if (label) label.textContent = value.text;
      const status = root.querySelector("[data-site-status]");
      if (status) status.textContent = `${connectivityTargets.find(target => target.id === id)?.label || id} ${value.text}`;
    }

    async function testSite(id) {
      const target = connectivityTargets.find(item => item.id === id);
      if (!target || connectivityResults.get(id)?.state === "testing") return;
      const testing = { state: "testing", text: "检测中…" };
      connectivityResults.set(id, testing);
      paintConnectivityResult(id, testing);
      try {
        const result = await api("delay", { id });
        if (!result.reachable || !Number.isInteger(Number(result.http_status))) {
          throw new Error("连接测试失败");
        }
        const status = Number(result.http_status);
        const delay = Number(result.delay);
        const timing = Number.isFinite(delay) ? `${delay} ms` : "";
        let value;
        if (status === 204) {
          value = { state: "ok", text: ["可连接", timing].filter(Boolean).join(" · ") };
        } else if (status >= 400) {
          value = { state: "limited", text: [`HTTP ${status}`, timing].filter(Boolean).join(" · ") };
        } else {
          value = { state: "ok", text: [`HTTP ${status}`, timing].filter(Boolean).join(" · ") };
        }
        connectivityResults.set(id, value);
        paintConnectivityResult(id, value);
      } catch (failure) {
        const value = { state: "failed", text: `失败 · ${failure.message || "无法连接"}` };
        connectivityResults.set(id, value);
        paintConnectivityResult(id, value);
      }
    }

    async function localBatchTest() {
      if (localBatch?.running) {
        localBatch.cancel = true;
        return;
      }
      const queue = state.nodes.map(node => node.id);
      if (!queue.length) return;
      let index = 0;
      localBatch = { total: queue.length, done: 0, running: true, cancel: false };
      paintBatchStatus();
      const current = localBatch;
      const worker = async () => {
        while (!current.cancel && index < queue.length) {
          await test(queue[index++]);
          current.done++;
          paintBatchStatus();
        }
      };
      await Promise.all(Array.from({ length: Math.min(queue.length, 4) }, worker));
      current.running = false;
      paintBatchStatus();
    }

    function batchTest() {
      if (!state?.nodes?.length || (!state.running && !state.batch?.running && !localBatch?.running)) return;
      if (nodeControls()) {
        void mutate({ action: state.batch?.running ? "batch-cancel" : "batch-start" });
        return;
      }
      void localBatchTest();
    }

    function applyBatchResults(result, id) {
      if (!result || result.id !== id || result.id !== batchPollId ||
          !nodeControls() || state?.batch?.id !== id) return false;
      const offset = Number(batchAfter || 0);
      const revision = Number(result.revision);
      const done = Number(result.done);
      const total = Number(result.total);
      const results = Array.isArray(result.results) ? result.results : null;
      if (!Number.isInteger(offset) || !Number.isInteger(revision) || revision < offset ||
          !Number.isInteger(done) || done < 0 || !Number.isInteger(total) || total < 0 ||
          !results || results.length !== revision - offset) return false;
      state.batch = {
        id: result.id,
        running: Boolean(result.running),
        total,
        done,
        revision
      };
      for (const item of results) {
        if (!item?.id) continue;
        if (item.failed) updateDelay(item.id, "无响应");
        else if (Number.isFinite(Number(item.delay))) updateDelay(item.id, `${Number(item.delay)} ms`);
        else updateDelay(item.id, dash);
      }
      paintBatchStatus();
      return true;
    }

    async function pollBatch(token, id) {
      while (root.isConnected && token === batchPollSerial && state?.batch?.id === id) {
        let result;
        try {
          result = await api("batch", { id, after: batchAfter || "0" });
        } catch {
          if (token !== batchPollSerial) return;
          await wait(800);
          continue;
        }
        if (token !== batchPollSerial) return;
        if (!applyBatchResults(result, id)) {
          await wait(800);
          continue;
        }
        batchAfter = String(Number(result.revision));
        if (!result.running) {
          if (batchSettledId !== id) {
            batchSettledId = id;
            message(Number(result.done) >= Number(result.total) ? "批量测速完成" : "批量测速已停止");
          }
          batchPolling = false;
          paintBatchStatus();
          if (Number(result.done) >= Number(result.total)) applyDelayOrder();
          return;
        }
      }
      if (token === batchPollSerial && batchPollId === id) {
        batchPolling = false;
        paintBatchStatus();
      }
    }

    function syncBatchPolling() {
      if (!nodeControls()) {
        if (batchPolling) batchPollSerial++;
        batchPolling = false;
        batchPollId = "";
        batchAfter = "";
        batchSettledId = "";
        paintBatchStatus();
        return;
      }
      const current = state.batch;
      const currentId = current?.id || "";
      if (!currentId) {
        if (batchPolling) batchPollSerial++;
        batchPolling = false;
        batchPollId = "";
        batchAfter = "";
        batchSettledId = "";
        paintBatchStatus();
        return;
      }
      if (batchPolling && batchPollId === currentId) return;
      if (batchPolling) batchPollSerial++;
      const sameJob = batchPollId === currentId;
      if (!sameJob) {
        batchPollId = currentId;
        batchAfter = "0";
        batchSettledId = "";
      }
      const revision = Math.max(0, Number(current.revision) || 0);
      if (!current.running && batchSettledId === currentId && Number(batchAfter || 0) >= revision) {
        paintBatchStatus();
        return;
      }
      batchPollSerial++;
      const token = batchPollSerial;
      batchPolling = true;
      void pollBatch(token, currentId);
    }

    function paintBatchStatus() {
      if (modalOpen()) return;
      const status = root.querySelector("[data-batch-status]");
      const current = nodeControls() ? state.batch : localBatch;
      if (status) {
        if (current?.total) {
          status.textContent = current.running
            ? `测速 ${current.done || 0}/${current.total}`
            : `${current.done >= current.total ? "完成" : "已停止"} ${current.done || 0}/${current.total}`;
        } else {
          status.textContent = "";
        }
      }
      const batchButton = root.querySelector("[data-action='batch']");
      if (batchButton) {
        batchButton.textContent = batchButtonLabel();
        batchButton.disabled = batchButtonDisabled();
      }
    }

    function validNumber(value) {
      return typeof value === "number" && Number.isFinite(value);
    }

    function formatBytes(value, suffix = "") {
      if (!validNumber(value)) return { value: dash, unit: "" };
      const units = ["B", "KB", "MB", "GB", "TB"];
      let amount = Math.max(0, value);
      let index = 0;
      while (amount >= 1024 && index < units.length - 1) {
        amount /= 1024;
        index++;
      }
      const digits = amount >= 100 || index === 0 ? 0 : amount >= 10 ? 1 : 2;
      return {
        value: amount.toLocaleString("zh-CN", { maximumFractionDigits: digits }),
        unit: units[index] + suffix
      };
    }

    function setMetric(name, text, unit = "") {
      const value = root.querySelector(`[data-metric='${name}']`);
      if (value) value.textContent = text;
      const unitElement = root.querySelector(`[data-unit='${name}']`);
      if (unitElement) unitElement.textContent = unit;
    }

    function connectionRows() {
      if (!state?.running || (telemetry && telemetry.traffic?.available === false)) return [];
      const rows = Array.isArray(telemetry?.connections) ? telemetry.connections : [];
      return rows.slice(0, 100);
    }

    function exitLabel(value) {
      if (!value) return dash;
      if (value === "DIRECT") return "直连";
      if (value === "REJECT") return "拒绝";
      return state.nodes?.find(node => node.id === value)?.name || value;
    }

    function applyConnectionWindow() {
      const view = root.querySelector("[data-connection-view]");
      const rows = Array.from(root.querySelectorAll("[data-connection-rows] tr"));
      if (!view || !rows.length) {
        view?.style.removeProperty("--ten-rows");
        return;
      }
      const tenth = rows[Math.min(9, rows.length - 1)];
      const height = tenth.getBoundingClientRect().bottom - view.getBoundingClientRect().top + view.scrollTop + 1;
      if (height > 0) view.style.setProperty("--ten-rows", `${Math.ceil(height)}px`);
    }

    function paintConnectionRows(rows, total) {
      const tbody = root.querySelector("[data-connection-rows]");
      const view = root.querySelector("[data-connection-view]");
      const empty = root.querySelector("[data-connection-empty]");
      const emptyCopy = root.querySelector("[data-connection-empty-copy]");
      const retry = root.querySelector("[data-activity-action]");
      const noteElement = root.querySelector("[data-connection-note]");
      const truncation = root.querySelector("[data-truncation]");
      const telemetryUnavailable = Boolean(state?.running && telemetry && telemetry.traffic?.available === false);
      const truncated = Boolean(telemetry?.connections_truncated) ||
        (Array.isArray(telemetry?.connections) && telemetry.connections.length > rows.length);
      const frozen = Boolean(connectionSnapshot && view && view.scrollTop > 1);
      if (!frozen && (!view || view.scrollTop <= 1)) connectionSnapshot = null;

      if (tbody && !frozen) {
        tbody.innerHTML = rows.map(row => {
          const exit = exitLabel(row.exit);
          return `<tr data-connection-id="${escape(row.id || dash)}">
            <td data-label="来源"><code>${escape(row.source || dash)}</code></td>
            <td data-label="目标"><code>${escape(row.destination || dash)}</code></td>
            <td data-label="规则 / 分组"><span class="connection-rule"><strong>${escape(row.rule || dash)}</strong>
              <span>${escape(row.group || dash)}</span></span></td>
            <td data-label="实际出口"><span class="connection-exit ${row.exit === "DIRECT" ? "connection-exit--direct" : ""}">${escape(exit)}</span></td>
          </tr>`;
        }).join("");
        window.requestAnimationFrame(applyConnectionWindow);
      }
      if (view && !frozen) view.hidden = rows.length === 0;
      if (empty && !frozen) empty.hidden = rows.length > 0;
      if (retry) retry.hidden = true;
      if (emptyCopy && !frozen) {
        if (!state?.running) {
          emptyCopy.textContent = "代理已停止，启动后可查看活动连接。";
          if (retry) {
            retry.hidden = false;
            retry.dataset.action = "start";
            retry.textContent = "启动代理";
          }
        } else if (telemetryError || telemetryUnavailable) {
          emptyCopy.textContent = "实时统计暂不可用。";
          if (retry) {
            retry.hidden = false;
            retry.dataset.action = "telemetry-retry";
            retry.textContent = "重试统计";
          }
        } else if (!telemetry) {
          emptyCopy.textContent = "正在读取实时连接…";
        } else {
          emptyCopy.textContent = "当前没有活动连接。";
        }
      }
      if (truncation) {
        truncation.hidden = !truncated;
        truncation.textContent = truncated ? "活动连接已截断" : "已截断";
      }
      if (noteElement) {
        if (frozen) {
          noteElement.hidden = false;
          noteElement.textContent = "列表暂停刷新，滑回顶部查看最新连接。";
        } else {
          noteElement.hidden = !truncated;
          noteElement.textContent = truncated ? `共 ${total ?? dash} 个活动连接，当前显示前 ${rows.length} 个。` : "";
        }
      }
    }

    function paintTelemetry() {
      if (modalOpen()) return;
      if (!state || !root.querySelector("[data-summary='upload']")) return;
      const running = Boolean(state.running);
      const traffic = telemetry?.traffic;
      const available = Boolean(traffic?.available);
      const uploadRate = running
        ? (available ? formatBytes(traffic.upload_rate, "/s") : { value: dash, unit: "" })
        : formatBytes(0, "/s");
      const downloadRate = running
        ? (available ? formatBytes(traffic.download_rate, "/s") : { value: dash, unit: "" })
        : formatBytes(0, "/s");
      const uploadTotal = validNumber(traffic?.upload_total)
        ? formatBytes(traffic.upload_total)
        : { value: dash, unit: "" };
      const downloadTotal = validNumber(traffic?.download_total)
        ? formatBytes(traffic.download_total)
        : { value: dash, unit: "" };
      setMetric("upload-rate", uploadRate.value, uploadRate.unit);
      setMetric("download-rate", downloadRate.value, downloadRate.unit);
      setMetric("upload-total", uploadTotal.value ? `${uploadTotal.value} ${uploadTotal.unit}`.trim() : dash);
      setMetric("download-total", downloadTotal.value ? `${downloadTotal.value} ${downloadTotal.unit}`.trim() : dash);
      const total = !running ? 0
        : available && validNumber(traffic?.active_connections)
          ? traffic.active_connections
          : null;
      setMetric("connections", total === null ? dash : String(total), total === null ? "" : "个");
      root.querySelectorAll(".traffic-summary").forEach(item => item.classList.toggle("is-stopped", !running));

      const rows = connectionRows();
      paintConnectionRows(rows, total);

      const resources = telemetry?.resources || {};
      const memory = formatBytes(resources.memory_bytes);
      const cpuValue = validNumber(resources.cpu_percent)
        ? resources.cpu_percent.toLocaleString("zh-CN", { maximumFractionDigits: 1 })
        : dash;
      const temperatureValue = validNumber(resources.cpu_temperature_c)
        ? resources.cpu_temperature_c.toLocaleString("zh-CN", {
          minimumFractionDigits: 1, maximumFractionDigits: 1
        })
        : dash;
      const loadValue = validNumber(resources.load_average)
        ? resources.load_average.toLocaleString("zh-CN", { maximumFractionDigits: 2 })
        : dash;
      const memoryElement = root.querySelector("[data-resource='memory']");
      const memoryUnit = root.querySelector("[data-resource-unit='memory']");
      const cpuElement = root.querySelector("[data-resource='cpu']");
      const cpuUnit = root.querySelector("[data-resource-unit='cpu']");
      const temperatureElement = root.querySelector("[data-resource='temperature']");
      const temperatureUnit = root.querySelector("[data-resource-unit='temperature']");
      const loadElement = root.querySelector("[data-resource='load']");
      if (memoryElement) memoryElement.textContent = memory.value;
      if (memoryUnit) memoryUnit.textContent = memory.unit;
      if (cpuElement) cpuElement.textContent = cpuValue;
      if (cpuUnit) cpuUnit.textContent = cpuValue === dash ? "" : "%";
      if (temperatureElement) temperatureElement.textContent = temperatureValue;
      if (temperatureUnit) temperatureUnit.textContent = temperatureValue === dash ? "" : "°C";
      if (loadElement) loadElement.textContent = loadValue;
    }

    async function pollTelemetry() {
      if (!fullDashboard()) {
        telemetry = null;
        telemetryError = false;
        return;
      }
      if (telemetryInFlight || modalOpen()) return;
      const serial = telemetrySerial;
      telemetryInFlight = true;
      try {
        const result = await api("telemetry");
        if (serial !== telemetrySerial) return;
        telemetry = result;
        telemetryError = false;
        paintTelemetry();
      } catch {
        if (serial !== telemetrySerial) return;
        telemetry = null;
        telemetryError = true;
        paintTelemetry();
      } finally {
        telemetryInFlight = false;
      }
    }

    root.addEventListener("scroll", event => {
      if (event.target.matches?.("[data-log-viewport]")) {
        if (event.target.scrollTop <= 1) paintLogs();
        return;
      }
      const view = event.target.closest?.("[data-connection-view]");
      if (!view) return;
      if (view.scrollTop > 1) {
        captureConnectionSnapshot();
        const noteElement = root.querySelector("[data-connection-note]");
        if (noteElement) {
          noteElement.hidden = false;
          noteElement.textContent = "列表暂停刷新，滑回顶部查看最新连接。";
        }
        return;
      }
      if (connectionSnapshot) {
        connectionSnapshot = null;
        paintTelemetry();
      }
    }, true);
    window.addEventListener("resize", applyConnectionWindow);

    root.addEventListener("click", event => {
      const scroll = event.target.closest("[data-scroll]");
      if (scroll) {
        event.preventDefault();
        document.getElementById(scroll.dataset.scroll)?.scrollIntoView({ block: "start", inline: "nearest" });
        return;
      }
      const target = event.target.closest("[data-action]");
      if (!target || (event.target.closest("form") && target.type === "submit")) return;
      const action = target.dataset.action;
      if (action === "retry") {
        void refresh();
        return;
      }
      if (!state) return;
      if (action === "log-level" && Object.hasOwn(logLevels, target.dataset.level)) {
        logLevel = target.dataset.level;
        root.querySelectorAll("[data-action='log-level']").forEach(item =>
          item.setAttribute("aria-pressed", String(item === target)));
        paintLogs(true);
        return;
      }
      if (action === "log-latest") {
        paintLogs(true);
        return;
      }
      if (action === "clear-logs") {
        void mutate({ action }, () => paintLogs(true));
        return;
      }
      if (action === "telemetry-retry") {
        void pollTelemetry();
        return;
      }
      if (action === "group") {
        const list = root.querySelector(".node-list");
        groupScrolls.set(group, list?.scrollTop || 0);
        group = target.dataset.group;
        message("");
        render({ nodeScrollTop: groupScrolls.get(group) || 0 });
        return;
      }
      if (action === "lan-scope") {
        lanScopeDraft = target.dataset.scope === "all" ? "all" : "specific";
        paintLanScope();
        return;
      }
      if (action === "delay") {
        void test(target.dataset.id);
        return;
      }
      if (action === "site-test") {
        void testSite(target.dataset.siteId);
        return;
      }
      if (action === "batch") {
        batchTest();
        return;
      }
      if (action === "core-updates-open") {
        if (busy || modalOpen() || !state.core_updates_enabled) return;
        coreUpdatesOpen = true;
        openDialog(coreUpdateDialog(), "[data-action='core-updates-close']");
        const openingSerial = coreUpdateSerial + 1;
        void readCoreUpdates().then(() => {
          if (coreUpdatesOpen && coreUpdateSerial === openingSerial && !coreUpdateView?.phase) {
            return runCoreOperation("core-check");
          }
        });
        return;
      }
      if (action === "core-updates-close") {
        target.closest("dialog")?.close();
        return;
      }
      if (action === "core-update") {
        if (target.dataset.install === "true") android?.installUpdate();
        else void runCoreOperation(action, target.dataset.engine);
        return;
      }
      if (action === "rules-open") {
        if (busy || modalOpen()) return;
        rulesOpen = true;
        edit = null;
        openDialog(ruleDialog(), "[data-field='rule-query']");
        return;
      }
      if (action === "rules-close") {
        target.closest("dialog")?.close();
        return;
      }
      if (action === "failover-open") {
        if (busy || modalOpen()) return;
        const settings = failoverSettings();
        failoverOpen = true;
        failoverEnabledDraft = settings.enabled;
        failoverScopeDraft = settings.scope;
        failoverNodeDraft = new Set(settings.nodeIds);
        periodicEnabledDraft = settings.periodicEnabled;
        periodicMinutesDraft = String(settings.periodicMinutes);
        failoverQuery = "";
        openDialog(failoverDialog());
        return;
      }
      if (action === "failover-close") {
        target.closest("dialog")?.close();
        return;
      }
      if (action === "edit" || action === "cancel-edit") {
        if (busy) return;
        edit = action === "edit" ? Number(target.dataset.index) : null;
        paintRuleForm();
        return;
      }
      if (busy) return;
      if (action === "subscription-form-open") {
        subscriptionEdit = { mode: "add" };
        subscriptionNameDraft = "";
        subscriptionURLDraft = "";
        render();
        window.requestAnimationFrame(() => root.querySelector("[data-form='subscription-source'] [name='name']")?.focus());
        return;
      }
      if (action === "subscription-form-close") {
        subscriptionEdit = null;
        subscriptionNameDraft = "";
        subscriptionURLDraft = "";
        render();
        root.querySelector("[data-action='subscription-form-open']")?.focus();
        return;
      }
      if (action === "subscription-edit") {
        const source = state.subscription_sources?.find(item => item.id === target.dataset.id);
        if (!source) return;
        subscriptionEdit = { mode: "edit", id: source.id };
        subscriptionNameDraft = source.name || "";
        subscriptionURLDraft = "";
        render();
        window.requestAnimationFrame(() => root.querySelector("[data-form='subscription-source'] [name='name']")?.focus());
        return;
      }
      if (action === "subscription-update") {
        void mutate({ action: "subscription-update", id: target.dataset.id });
        return;
      }
      if (action === "subscription-update-all") {
        void mutate({ action: "subscription-update-all" });
        return;
      }
      if (action === "subscription-cancel") {
        void mutate({ action: "subscription-cancel" });
        return;
      }
      if (action === "subscription-delete") {
        const source = state.subscription_sources?.find(item => item.id === target.dataset.id);
        if (!source || !window.confirm(`删除「${source.name}」及它独有的节点？`)) return;
        void mutate({ action: "subscription-delete", id: source.id });
        return;
      }
      if (action === "vpn" && android) {
        android.startVPN();
        return;
      }
      if (action === "subscription") {
        root.querySelector("[data-form='subscription']")?.requestSubmit();
        return;
      }
      if (action === "delete") {
        void mutate({ action: "rule-delete", index: Number(target.dataset.index) }, () => {
          edit = null;
          paintRuleForm();
          updateRuleList(true);
        });
        return;
      }
      if (action === "select") {
        void mutate({ action, group, id: target.dataset.id });
        return;
      }
      if (action === "mode") {
        void mutate({ action, mode: target.dataset.mode });
        return;
      }
      void mutate({ action }, () => {
        if (android && action === "start") android.startVPN();
        if (android && action === "stop") android.stopVPN();
      });
    });

    root.addEventListener("input", event => {
      const subscriptionForm = event.target.closest?.("[data-form='subscription-source']");
      if (subscriptionForm && event.target.name === "name") subscriptionNameDraft = event.target.value;
      else if (subscriptionForm && event.target.name === "url") subscriptionURLDraft = event.target.value;
      else if (event.target.name === "url") draft = event.target.value;
      if (event.target.name === "clients") clientsDraft = event.target.value;
      if (event.target.closest?.("[data-form='failover']") && event.target.name === "query") {
        failoverQuery = event.target.value;
        if (!candidateSearchFrame) candidateSearchFrame = window.requestAnimationFrame(() => {
          candidateSearchFrame = 0;
          if (failoverOpen) paintFailoverDraft();
        });
      }
      if (event.target.closest?.("[data-form='failover']") && event.target.name === "periodic_minutes") {
        periodicMinutesDraft = event.target.value;
        paintFailoverDraft(false);
      }
      if (event.target.dataset.field === "rule-query") {
        query = event.target.value;
        if (!ruleSearchFrame) ruleSearchFrame = window.requestAnimationFrame(() => {
          ruleSearchFrame = 0;
          if (rulesOpen) updateRuleList();
        });
      }
    });

    root.addEventListener("change", event => {
      if (event.target.dataset.field === "node-order") {
        nodeOrder = event.target.value === "delay" ? "delay" : "default";
        sortTestPending = nodeOrder === "delay";
        if (nodeOrder === "delay" && !batchRunning()) applyDelayOrder();
        else redrawNodeOrder();
        measureForNodeOrder();
        return;
      }
      if (event.target.dataset.field === "engine") {
        void mutate({ action: "engine", engine: event.target.value });
      }
      if (event.target.dataset.field === "system") {
        void mutate({ action: "system", enabled: event.target.checked });
      }
      const failoverForm = event.target.closest?.("[data-form='failover']");
      if (failoverForm && event.target.name === "enabled") {
        failoverEnabledDraft = event.target.checked;
        paintFailoverDraft(false);
      } else if (failoverForm && event.target.name === "periodic") {
        periodicEnabledDraft = event.target.checked;
        paintFailoverDraft(false);
      } else if (failoverForm && event.target.name === "scope") {
        failoverScopeDraft = event.target.value === "specific" ? "specific" : "all";
        paintFailoverDraft();
      } else if (failoverForm && event.target.dataset.failoverNode) {
        if (event.target.checked) failoverNodeDraft.add(event.target.dataset.failoverNode);
        else failoverNodeDraft.delete(event.target.dataset.failoverNode);
        paintFailoverDraft(false);
      }
    });

    root.addEventListener("submit", event => {
      event.preventDefault();
      const data = new FormData(event.target);
      switch (event.target.dataset.form) {
        case "subscription-source": {
          const name = String(data.get("name") || "").trim();
          const url = String(data.get("url") || "").trim();
          const editing = subscriptionEdit?.mode === "edit";
          if (!editing && !url) {
            message("请填写 HTTP 或 HTTPS 订阅链接。", true);
            event.target.querySelector("[name='url']")?.focus();
            return;
          }
          if (editing && !name) {
            message("请填写订阅名称。", true);
            event.target.querySelector("[name='name']")?.focus();
            return;
          }
          const payload = editing
            ? { action: "subscription-edit", id: subscriptionEdit.id, name, url }
            : { action: "subscription-add", name, url };
          void mutate(payload, () => {
            subscriptionEdit = null;
            subscriptionNameDraft = "";
            subscriptionURLDraft = "";
          });
          break;
        }
        case "subscription":
          void mutate({ action: "subscription", url: data.get("url") || "" }, () => {
            draft = "";
            delays.clear();
            sortedDelays.clear();
          });
          break;
        case "lan": {
          const scope = lanScope();
          const clients = scope === "all"
            ? (state.clients ?? "")
            : (clientsDraft ?? state.clients ?? "");
          if (data.has("enable") && scope === "specific" && !String(clients).trim()) {
            message("指定 IP 模式需要填写至少一个设备 IPv4。", true);
            root.querySelector("input[name='clients']")?.focus();
            return;
          }
          void mutate({
            action: "lan",
            enabled: data.has("enable"),
            clients,
            lan_scope: scope
          });
          break;
        }
        case "failover":
          {
          const periodicEnabled = data.has("enabled") && periodicEnabledDraft;
          const enteredMinutes = Number(periodicMinutesDraft);
          const periodicMinutes = Number.isInteger(enteredMinutes) &&
            enteredMinutes >= 1 && enteredMinutes <= 153722867 ? enteredMinutes : 20;
          if (periodicEnabled && periodicMinutes !== enteredMinutes) {
            message("定时测速间隔必须是正整数分钟。", true);
            event.target.querySelector("[name='periodic_minutes']")?.focus();
            return;
          }
          void mutate({
            action: "failover",
            enabled: data.has("enabled"),
            scope: data.get("scope"),
            node_ids: Array.from(failoverNodeDraft),
            periodic_enabled: periodicEnabled,
            periodic_minutes: periodicMinutes
          }, () => {
            failoverQuery = "";
            root.querySelector(".failover-dialog[open]")?.close();
          });
          break;
          }
        case "rule":
          void mutate({
            action: edit === null ? "rule-add" : "rule-edit",
            index: edit ?? 0,
            rule: {
              type: data.get("type"),
              value: String(data.get("value") || "").trim(),
              outbound: data.get("outbound")
            }
          }, () => {
            edit = null;
            paintRuleForm();
            updateRuleList(true);
          });
          break;
      }
    });

    root.addEventListener("close", event => {
      const dialog = event.target;
      if (!dialog.matches?.(".rule-dialog")) return;
      if (dialog.matches(".core-update-dialog")) {
        coreUpdatesOpen = false;
        coreUpdateBusy = false;
        ++coreUpdateSerial;
        window.clearTimeout(coreUpdateTimer);
        coreUpdateView = null;
      } else if (dialog.matches(".failover-dialog")) failoverOpen = false;
      else rulesOpen = false;
      dialog.remove();
      window.setTimeout(() => {
        paintDeferred();
        void refresh();
        void pollTelemetry();
      }, 0);
    }, true);
    root.addEventListener("focusout", () => {
      window.setTimeout(paintDeferred, 0);
    });

    function occupied() {
      const active = document.activeElement;
      return modalOpen() || (active && root.contains(active) &&
        active.matches("input, select, textarea"));
    }

    function paintDeferred() {
      if (deferredRender && state && !occupied()) {
        deferredRender = false;
        render();
      }
    }

    function snapshot(value) {
      return JSON.stringify({
        running: value.running,
        engine: value.engine,
        mode: value.mode,
        nodes: value.nodes,
        selected: value.selected,
        custom: value.custom,
        rules: value.rules,
        built_in_rules: value.built_in_rules,
        updated: value.updated,
        has_url: value.has_url,
        skipped: value.skipped,
        subscription_sources: value.subscription_sources,
        subscription_task: value.subscription_task,
        lan: value.lan,
        lan_scope: value.lan_scope === "all" ? "all" : "specific",
        clients: value.clients,
        system: value.system,
        failover: value.failover,
        periodic_test: value.periodic_test,
        platform: value.platform,
        architecture: value.architecture,
        core_updates_enabled: value.core_updates_enabled,
        version: value.version,
        batch: value.batch ? [value.batch.id, value.batch.running, value.batch.total] : null
      });
    }

    async function refresh() {
      if (!root.isConnected || syncing || busy || modalOpen()) return;
      syncing = true;
      const attempt = epoch;
      try {
        const result = await api("status");
        if (busy || epoch !== attempt || modalOpen()) return;
        if (state?.batch?.id && result.batch?.id === state.batch.id &&
            Number(state.batch.revision || 0) > Number(result.batch.revision || 0)) {
          result.batch = { ...result.batch, ...state.batch };
        }
        const subscriptionTask = result.subscription_task;
        if (subscriptionTask && subscriptionTask.running && subscriptionTask.id !== subscriptionSettledTask) {
          subscriptionSettledTask = "";
        } else if (subscriptionTask && !subscriptionTask.running &&
            subscriptionTask.id && subscriptionTask.id !== subscriptionSettledTask) {
          subscriptionSettledTask = subscriptionTask.id;
          if (subscriptionTask.cancelled) message("订阅更新已取消，原节点和时间保持不变");
          else if (subscriptionTask.error) message(subscriptionTask.error, true);
          else message("订阅更新完成");
          if (Number(subscriptionTask.succeeded) > 0) {
            delays.clear();
            sortedDelays.clear();
          }
        }
        const changed = !state || renderedSnapshot !== snapshot(result);
        state = result;
        syncBatchPolling();
        if (changed) {
          if (occupied() && root.querySelector(".dashboard")) {
            deferredRender = true;
            paintLogs();
            paintLiveStatus();
            paintTelemetry();
            paintBatchStatus();
          } else {
            deferredRender = false;
            render();
          }
        } else {
          paintLogs();
          paintLiveStatus();
          paintTelemetry();
          paintBatchStatus();
        }
      } catch (failure) {
        if (!state || !root.querySelector(".dashboard")) errorView(`${failure.message}。正在重试…`);
        else message(failure.message, true);
      } finally {
        syncing = false;
        measureForNodeOrder();
      }
    }

    void refresh();
    const statusTimer = window.setInterval(() => {
      if (!root.isConnected) window.clearInterval(statusTimer);
      else if (!document.hidden) void refresh();
    }, 4000);
    const telemetryTimer = window.setInterval(() => {
      if (!root.isConnected) window.clearInterval(telemetryTimer);
      else if (!document.hidden) void pollTelemetry();
    }, 2000);
  }

  window.SIA = { mount };
  const root = document.getElementById("sia-app");
  if (root) mount(root);
})();
