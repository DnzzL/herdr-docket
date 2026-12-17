// Docket: the tasks panel. Every action goes through the docket CLI, on the
// task's machine; this mod keeps no task state of its own.
import { View, div, image } from "gpui-kit";
import { v_flex, h_flex, InputState, Input, TextareaState, Textarea, TextView } from "gpui-base";
import { exec, run, theme, machines, spaces, focused, terminals, agents, panes, readTextFile, writeTextFile, appHome, checking, window, props, settings, home, hc, shared, setShared } from "herdr";

// The app and non-interactive ssh run with a bare PATH: look for docket where it is installed.
const docket = (args, opts) => exec("/bin/sh", ["-c", 'PATH="$HOME/bin:$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; exec "${DOCKET_BIN:-docket}" "$@"', "docket", ...args], opts);

const GROUPS = [
  ["needs", "Needs you"],
  ["ready", "Ready"],
  ["running", "Working"],
  ["queued", "Queued"],
  ["todo", "To do"],
  ["done", "Done"],
];
const DONE_SHOWN = 20;

// A task's terminal as this window names it: remote ones carry their machine.
const addr = (t, term) => (term ? (t.machine ? `${t.machine}/${term}` : term) : null);
const base = (p) => (p ?? "").split("/").filter(Boolean).pop() ?? "";

// Lockfiles and generated files: listed, but nobody reads them line by line.
const GENERATED = /(^|\/)(bun\.lockb?|package-lock\.json|pnpm-lock\.yaml|yarn\.lock|Cargo\.lock|go\.sum|uv\.lock|poetry\.lock|flake\.lock)$|\.min\.(js|css)$|\.snap$/;
const DIFF_SHOWN = 300; // lines of one file's diff before "Show all"

// An error can quote a whole command: keep the panel readable.
const short = (s) => (s.length > 240 ? s.slice(0, 240) + "…" : s);

// The catalog's context window and per-MTok prices, as docket prints them.
const ctxLabel = (n) => (n > 0 ? `${Math.floor(n / 1000)}K` : "?");
const priceLabel = (v) => `$${v}/MTok`;

// Where a setting's value comes from, as each scope of the settings screen says it.
// In a repo, anything the repo doesn't set comes from Everywhere.
const SOURCE = {
  everywhere: { everywhere: "Set here", file: "From config.toml" },
  repo: { repo: "Set for this repo", "file (repo)": "This repo, in config.toml", other: "From Everywhere" },
};
const STRONGEST = ["repo", "file (repo)", "everywhere", "file", "default"];

export default class Docket extends View {
  init(_props, cx) {
    this.tasks = [];        // every machine's tasks, each with .machine set
    this.errors = {};       // machine name ("" here) → why its list failed
    this.scope = "space";   // "space" | "all"
    this.open = null;       // id of the task shown in detail, with its machine
    this.proof = {};        // proof path → its Markdown
    this.shape = {};        // proof path → the change's shape (.docket/shape.md), or null
    this.imgSize = {};      // "task/file" → [width, height] of a staged PNG
    this.proofW = 0;        // width of the proof column, to size its pictures
    this.shapeOpen = true;
    this.allFindings = false;
    this.diff = {};         // diff key → { files: [{ path, add, del }], lines: { path → lines }, all: { path → true } }
    this.since = "all";     // the diff shown: "all" since the base, or "last" since the last review
    this.folded = { done: true };
    this.busy = "";
    this.message = "";
    this.filter = InputState.new({ placeholder: "Filter tasks" });
    this.filter.on("change", (_e, cx) => cx.notify());
    this.feedback = InputState.new({ placeholder: "What should change?" });
    this.form = null;
    this.pilot = null;      // the focused space's autopilot and captain, from docket
    this.pilotWhy = "";     // why this.pilot is null
    this.live = null;       // {space, dir}: where the focused space's first terminal is now
    this.pilotEdit = false; // the interval and direction fields are open
    this.captainWhy = "";   // why the last Captain click could not start one
    this.prefs = null;      // the settings view, when open
    this.agents = [];       // docket agents --json: {agents: [{name, models, model (takes {model}), efforts, tiers: model → label incl. price, provider}], roles: {role → {agent, model, effort, keys}}}
    this.catalogs = {};     // "machine:agent" → null (loading) | {doc} | {error}: docket models --agent A --json, cache-first
    this.modelsOpen = {};   // role → its Models disclosure in the settings screen is open
    this.dropdown = null;   // id of the open dropdown
    this.direction = InputState.new({ placeholder: "Direction: what it works toward" });
    this.every = InputState.new({ placeholder: "Every: 60m" });
    if (checking()) return;
    this.refresh(cx);
    cx.timer.every(3000, (cx) => { if (window()?.visible !== false) this.refresh(cx); });
    // tick: recover from ended agents and fill free slots, on every machine,
    // while herdr-app runs. Several copies ticking at once is harmless.
    cx.timer.every(60000, () => this.tick());
  }

  refresh(cx) {
    cx.spawn(async (cx) => {
      const where = [null, ...machines().filter((m) => m.name && m.layout === "ready").map((m) => m.name)];
      const lists = await Promise.all(where.map(async (on) => {
        try {
          const r = await docket(["ls", "--all", "--json"], { on, timeout: 10000 });
          if (r.code !== 0) throw new Error((r.stderr || r.stdout).trim() || `exit ${r.code}`);
          delete this.errors[on ?? ""];
          return JSON.parse(r.stdout).map((t) => ({ ...t, machine: on ?? "" }));
        } catch (e) {
          if (on === null) this.errors[""] = String(e.message ?? e);
          else this.errors[on] = "docket not reachable there"; // likely not installed: quiet
          return [];
        }
      }));
      this.tasks = lists.flat();
      await this.loadPilot();
      const open = this.openTask();
      if (open) this.loadProof(open, cx); // a new ready brings a new proof
      cx.notify();
    });
  }

  // The project of a space is the repo of its first terminal: the place herdr
  // names the space after, so what the sidebar says is what docket works on.
  // The space's own folder is only a fallback; it is frozen at creation.
  projectDir() {
    const sp = this.space();
    if (!sp) return "";
    if (this.live?.space === sp.id && this.live.dir) return this.live.dir;
    const cwd = (x) => terminals().find((y) => y.address === x.terminal)?.cwd; // where it started
    for (const tab of sp.tabs ?? []) {
      const dir = panes().filter((x) => x.tab === tab.id).map(cwd).find(Boolean);
      if (dir) return dir;
    }
    return sp.folder ?? "";
  }

  // Where the space's first terminal is now. `hc ls` only knows where a shell
  // started; `hc get` reports the foreground process's own folder, which a cd moves.
  async loadLiveDir() {
    const sp = this.space();
    if (!sp) { this.live = null; return; }
    let term = "";
    for (const tab of sp.tabs ?? []) {
      term = panes().filter((x) => x.tab === tab.id).map((x) => x.terminal).find(Boolean) ?? "";
      if (term) break;
    }
    if (!term) { this.live = null; return; }
    try {
      const r = await hc(["get", term, "--json"]);
      const t = JSON.parse(r.stdout);
      this.live = { space: sp.id, dir: t.foreground?.cwd || t.cwd || "" };
    } catch (e) { this.live = null; }
  }

  // A project is any folder but the home one: docket finds its repo root itself.
  hasProject(sp, dir) {
    return Boolean(dir) && !(!sp?.machine && dir === home());
  }

  async loadPilot() {
    await this.loadLiveDir();
    const sp = this.space();
    const dir = this.projectDir();
    this.pilotWhy = "";
    if (!sp || !this.hasProject(sp, dir)) { this.pilot = null; return; }
    try {
      const r = await docket(["autopilot", "--repo", dir, "--space", sp.id, "--json"], { on: sp.machine || null, timeout: 10000 });
      if (r.code !== 0) throw new Error((r.stderr || r.stdout).trim() || `exit ${r.code}`);
      const p = JSON.parse(r.stdout);
      if (p.unresolved) { this.pilot = null; return; }
      if (!this.pilot || this.pilot.repo !== p.repo || this.pilot.direction !== p.direction) this.direction.set_value(p.direction ?? "");
      if (!this.pilot || this.pilot.repo !== p.repo || this.pilot.every !== p.every) this.every.set_value(p.every ?? "");
      this.pilot = { ...p, machine: sp.machine ?? "" };
    } catch (e) { this.pilot = null; this.pilotWhy = `Autopilot unavailable: ${String(e.message ?? e)}`; }
  }

  // The head of the panel, for the focused space: its project, its captain
  // (Focus, Start or Retry, plus Fresh when it runs) and its autopilot (a switch, one line, and the
  // interval and direction behind "edit").
  projectBar(t) {
    const sp = this.space();
    if (!sp) return div();
    const dir = this.projectDir();
    if (!this.hasProject(sp, dir)) {
      return div().text_size(11.5).text_color(t.dim).child("This space is not a project yet: cd into a repo, or open a space on a folder.");
    }
    const p = this.pilot;
    const here = sp.machine ?? "";
    const term = p?.captain ? (here ? `${here}/${p.captain}` : p.captain) : "";
    const live = Boolean(term) && terminals().some((x) => x.address === term);
    const label = this.captainWhy ? "Retry" : live ? "Focus" : "Start";
    const pilotArgs = (...rest) => ["autopilot", ...rest, "--repo", dir, "--space", sp.id];
    const summary = !p ? short(this.pilotWhy || "Autopilot: loading…")
      : p.on ? `Autopilot wakes the captain every ${p.every}${p.direction ? ` toward: ${p.direction}` : ""}`
        : "Autopilot is off: the captain only works when you talk to it";
    return v_flex().gap(6)
      .child(h_flex().gap(8).items_center()
        .child(div().flex_1().min_w_0().truncate().text_size(13).font_semibold().child(dir.split("/").pop()))
        .child(this.button("dk-captain", label, false, (_e, cx) => this.openCaptain(cx), t))
        .when(live && !this.captainWhy, (el) => el.child(this.button("dk-captain-fresh", "Fresh", false, (_e, cx) => this.openCaptain(cx, true), t)))
        .when(Boolean(p), (el) => el.child(h_flex().id("dk-pilot").gap(6).items_center().cursor_pointer()
          .on_click((_e, cx) => this.act(cx, here, pilotArgs(p.on ? "off" : "on")))
          .child(div().text_size(11.5).text_color(p.on ? t.ansi2 : t.dim).child("Autopilot"))
          .child(h_flex().w(30).h(16).p(2).rounded(8).items_center().border_1()
            .border_color(p.on ? t.ansi2 : t.input).bg(p.on ? t.ansi2 : t.surface).when(p.on, (el2) => el2.justify_end())
            .child(div().w(10).h(10).rounded(5).bg(p.on ? t.background : t.muted))))))
      .child(h_flex().id("dk-pilot-sum").gap(6).items_center().cursor_pointer()
        .on_click((_e, cx) => { this.pilotEdit = !this.pilotEdit; cx.notify(); })
        .child(div().flex_1().min_w_0().truncate().text_size(11.5).text_color(t.dim).child(summary))
        .when(Boolean(p), (el) => el.child(div().text_size(11.5).text_color(t.accent).child(this.pilotEdit ? "close" : "edit"))))
      .when(Boolean(p) && this.pilotEdit, (el) => el.child(h_flex().gap(6)
        .child(Input.new(this.every).w(80).h(28).px(8).rounded(7).border_1().border_color(t.input).bg(t.background).text_size(12))
        .child(Input.new(this.direction).flex_1().h(28).px(8).rounded(7).border_1().border_color(t.input).bg(t.background).text_size(12))
        .child(this.button("dk-pilot-set", "Set", false, (_e, cx) => this.act(cx, here,
          pilotArgs(...(this.every.value().trim() ? ["--every", this.every.value().trim()] : []), "--direction", this.direction.value().trim() || " ")), t))))
      .when(Boolean(this.captainWhy), (el) => el.child(div().text_size(11.5).text_color(t.blocked).child(this.captainWhy)));
  }

  // The space's own captain, in a tab here: focused if it already runs (the
  // one its repo had is adopted), else docket starts it. A failure stays on
  // screen, with Retry. fresh: a new captain replaces the live one (its chat
  // is gone, its brief and autopilot stay), when its context grew too long.
  openCaptain(cx, fresh = false) {
    const sp = this.space();
    const dir = this.projectDir();
    if (!sp || !this.hasProject(sp, dir)) return;
    const machine = sp.machine ?? "";
    cx.spawn(async (cx) => {
      const r = await docket(["captain", "--repo", dir, "--space", sp.id, ...(fresh ? ["--fresh"] : [])], { on: machine || null, timeout: 60000 })
        .catch((e) => ({ code: 1, stderr: String(e) }));
      if (r.code !== 0) { this.captainWhy = short((r.stderr || r.stdout).trim().replace(/^docket: /, "")); cx.notify(); return; }
      this.captainWhy = "";
      const term = machine ? `${machine}/${r.stdout.trim()}` : r.stdout.trim();
      if (panes().some((x) => x.terminal === term)) { run("pane.focus", { terminal: term }); this.refresh(cx); return; }
      run("terminal.keep", { terminal: term, place: "tab" });
      const settle = (cx, tries) => cx.timer.after(250, (cx) => {
        const pane = panes().find((x) => x.terminal === term);
        if (!pane) { if (tries > 0) settle(cx, tries - 1); return; }
        run("tab.rename", { id: pane.tab, name: "Captain" });
        run("tab.move", { id: pane.tab, index: 1 });
      });
      settle(cx, 12);
      this.refresh(cx);
    });
  }

  // A dropdown: the value on a button; a click lists the options under it.
  select(id, value, options, pick, t) {
    const open = this.dropdown === id;
    const label = options.find(([v]) => v === value)?.[1] ?? (value || "default");
    return v_flex().gap(2)
      .child(h_flex().id(id).h(28).px(9).items_center().justify_between().rounded(7).border_1().cursor_pointer()
        .border_color(open ? t.accent : t.input).bg(t.background).text_size(12.5)
        .on_click((_e, cx) => { this.dropdown = open ? null : id; cx.notify(); })
        .child(div().truncate().child(label)).child(div().text_color(t.dim).child(open ? "▴" : "▾")))
      .when(open, (el) => el.child(v_flex().p(3).rounded(7).border_1().border_color(t.border).bg(t.popover)
        .children(options.map(([v, l]) => h_flex().id(`${id}-${v || "default"}`).px(8).py(5).rounded(5).cursor_pointer()
          .bg(v === value ? t.selected : t.popover).hover((s) => s.bg(t.hover)).text_size(12.5)
          .on_click((_e, cx) => { this.dropdown = null; pick(v, cx); cx.notify(); })
          .child(div().flex_1().child(l)).when(v === value, (r) => r.child("✓"))))));
  }

  loadAgents(cx, machine) {
    cx.spawn(async (cx) => {
      try {
        const r = await docket(["agents", "--json"], { on: machine || null, timeout: 10000 });
        if (r.code === 0) {
          const p = JSON.parse(r.stdout);
          this.agents = Array.isArray(p) ? p : (p.agents ?? []); // older docket: a bare array
        }
      } catch {}
      cx.notify();
    });
  }

  agent(name) { return this.agents.find((a) => a.name === name); }

  catKey(agent) { return `${this.prefs?.machine ?? ""}:${agent}`; }

  // The agent's cached models.dev catalog: docket models --agent A --json,
  // cache-first (a stale or missing cache is fetched once; offline, the cache
  // of any age is used). Keyed by machine:agent, loaded once per settings view.
  loadCatalog(cx, agent) {
    const key = this.catKey(agent);
    if (this.catalogs[key] !== undefined) return; // loading, or loaded
    this.catalogs[key] = null;
    cx.spawn(async (cx) => {
      try {
        const r = await docket(["models", "--agent", agent, "--json"], { on: this.prefs?.machine || null, timeout: 45000 });
        if (r.code !== 0) throw new Error((r.stderr || r.stdout).trim().replace(/^docket: /, ""));
        this.catalogs[key] = { doc: JSON.parse(r.stdout) };
      } catch (e) {
        this.catalogs[key] = { error: String(e.message ?? e) };
      }
      cx.notify();
    });
  }

  modelOptions(agentName, current) {
    const a = this.agent(agentName);
    if (a && !a.model) return [["", "Set in the agent's own config"]];
    // a model's tier, when the agent's `tiers` names one: "opus (premium)"
    const tier = (m) => (typeof a?.tiers === "string" ? a.tiers : a?.tiers?.[m]) || null;
    const label = (m) => { const tr = tier(m); return tr ? `${m} (${tr})` : m; };
    const opts = [["", "Agent's default"], ...(a?.models ?? []).map((m) => [m, label(m)])];
    if (current && !opts.some(([v]) => v === current)) opts.push([current, label(current)]);
    return opts;
  }

  effortOptions(agentName) {
    return (this.agent(agentName)?.efforts ?? []).map((e) => [e, e[0].toUpperCase() + e.slice(1)]);
  }

  // ---- settings: docket settings, per repo or everywhere ----

  openPrefs(cx, scope) {
    const sp = this.space();
    this.prefs = { scope, repo: this.hasProject(sp, this.projectDir()) ? this.projectDir() : "", machine: sp?.machine ?? "", rows: null, inputs: {} };
    this.message = "";
    this.loadAgents(cx, this.prefs.machine);
    this.loadPrefs(cx);
    cx.notify();
  }

  scopeArgs() {
    const p = this.prefs;
    return p.scope === "repo" ? ["--repo", p.repo] : ["--everywhere"];
  }

  loadPrefs(cx) {
    const p = this.prefs;
    cx.spawn(async (cx) => {
      try {
        const r = await docket(["settings", "--json", ...this.scopeArgs()], { on: p.machine || null, timeout: 10000 });
        if (r.code !== 0) throw new Error((r.stderr || r.stdout).trim());
        p.rows = JSON.parse(r.stdout).settings;
        for (const row of p.rows) {
          const input = p.inputs[row.key] ?? this.makeInput(row.key, row.value);
          if (input && !input.focused) input.set_value(row.value);
        }
      } catch (e) { this.message = String(e.message ?? e); }
      cx.notify();
    });
  }

  setPref(cx, key, value) {
    const p = this.prefs;
    this.act(cx, p.machine, ["settings", "set", key, String(value), ...this.scopeArgs()], (cx) => this.loadPrefs(cx));
  }

  // "After checks" merges the task's pull request, which the daemon rejects
  // without pr = true: turn that on first, then set merge.
  setMergeOnChecks(cx) {
    this.act(cx, this.prefs.machine, ["settings", "set", "pr", "true", ...this.scopeArgs()], (cx) => this.setPref(cx, "merge", "checks"));
  }

  resetPref(cx, key) {
    const p = this.prefs;
    this.act(cx, p.machine, ["settings", "unset", key, ...this.scopeArgs()], (cx) => this.loadPrefs(cx));
  }

  // Text fields, made when the settings load (never during render).
  makeInput(key, value) {
    const TEXT = ["autopilot.every", "accept.check", "accept.check_timeout"];
    const multi = ["autopilot.rules", "review.rules", "task.setup", "task.finish"].includes(key);
    if (!multi && !TEXT.includes(key)) return null;
    const HINTS = {
      "task.setup": "e.g. devenv shell if present, else install packages; copy .env from the main folder",
      "task.finish": "e.g. run the linter and the tests; fix what they report",
      "review.rules": "e.g. a UI change has before and after screenshots, taken off production",
      "autopilot.every": "60m",
      "accept.check": "e.g. go test ./...",
      "accept.check_timeout": "10m",
    };
    const st = multi ? TextareaState.new({ value, placeholder: HINTS[key] ?? "" }) : InputState.new({ value, placeholder: HINTS[key] ?? "" });
    st.focused = false;
    st.on("focus", () => { st.focused = true; });
    st.on("blur", () => { st.focused = false; });
    if (!multi) st.on("submit", (_e, cx) => this.setPref(cx, key, st.value().trim()));
    this.prefs.inputs[key] = st;
    return st;
  }

  prefsView(t) {
    const p = this.prefs;
    const rowOf = (k) => (p.rows ?? []).find((x) => x.key === k);
    const value = (k) => rowOf(k)?.value ?? "";
    const scopeSource = p.scope === "repo" ? "repo" : "everywhere";

    const chips = (k, opts, pick = (cx, val) => this.setPref(cx, k, val)) => h_flex().gap(4).flex_wrap().children(opts.map(([val, label]) =>
      this.chip(`dk-p-${k}-${val}`, label, value(k) === val, (_e, cx) => pick(cx, val), t)));
    const stepper = (k, min) => {
      const n = parseInt(value(k), 10) || 0;
      return h_flex().gap(6).items_center()
        .child(this.button(`dk-p-${k}-dec`, "−", false, (_e, cx) => n > min && this.setPref(cx, k, n - 1), t))
        .child(div().w(24).text_center().child(String(n)))
        .child(this.button(`dk-p-${k}-inc`, "+", false, (_e, cx) => this.setPref(cx, k, n + 1), t));
    };
    const textarea = (k, h) => {
      const st = p.inputs[k];
      if (!st) return div();
      return v_flex().gap(6)
        .child(div().h(h).p(8).rounded(8).border_1().border_color(t.input).bg(t.background)
          .child(Textarea.new(st).w_full().h_full().text_size(12)))
        .child(h_flex().justify_end().child(this.button(`dk-p-save-${k}`, "Save", false, (_e, cx) => this.setPref(cx, k, st.value().trim()), t)));
    };
    // the cached models.dev catalog of a role's agent: one row per model with
    // its context, prices, reasoning flag and price-derived tier badge; a model
    // in the agent's `models` list carries a *. Clicking a row (an agent that
    // takes {model}) sets the role's model, the same act() path as the dropdown.
    const catalogView = (r, agent) => {
      const a = this.agent(agent);
      if (!agent) return div();
      if (!a?.provider) return div().pl(16).text_size(11.5).text_color(t.dim)
        .child(`set [agents.${agent}] provider to browse its catalog`);
      const cat = this.catalogs[this.catKey(agent)];
      if (!cat) return div().pl(16).text_size(11.5).text_color(t.dim).child("Loading…");
      if (cat.error) return div().pl(16).text_size(11.5).text_color(t.blocked).child(short(cat.error));
      const doc = cat.doc;
      const cur = value(`${r}.model`);
      const rows = [];
      for (const pr of doc.providers ?? []) for (const m of pr.models ?? []) rows.push(m);
      return v_flex().pl(16).gap(2)
        .child(div().pb(2).text_size(11).text_color(t.dim)
          .child(`catalog ${doc.source} · cached ${doc.fetched_at} · TTL ${doc.ttl}`))
        .children(rows.map((m) => {
          const canPick = Boolean(a?.model);
          const isCur = cur === m.id;
          return h_flex().id(`dk-cm-${r}-${m.id}`).gap(8).px(6).py(4).rounded(6).items_center().flex_wrap()
            .bg(isCur ? t.selected : t.popover)
            .when(canPick, (el) => el.cursor_pointer().hover((s) => s.bg(t.hover))
              .on_click((_e, cx) => this.setPref(cx, `${r}.model`, m.id)))
            .child(div().w(10).flex_none().text_color(t.accent).child(m.in_agent_models ? "*" : ""))
            .child(div().flex_1().min_w_0().truncate().text_size(12).child(m.name))
            .child(div().flex_none().text_size(10.5).text_color(t.dim).truncate().child(m.id))
            .child(div().flex_none().text_size(10.5).text_color(t.dim).child(ctxLabel(m.context)))
            .when(m.input_per_mtok != null || m.output_per_mtok != null, (el) => el.child(div().flex_none().text_size(10.5).text_color(t.dim)
              .child(`in ${m.input_per_mtok != null ? priceLabel(m.input_per_mtok) : "?"} · out ${m.output_per_mtok != null ? priceLabel(m.output_per_mtok) : "?"}`)))
            .when(Boolean(m.reasoning), (el) => el.child(div().flex_none().text_size(10.5).text_color(t.dim).child("reasoning")))
            .when(Boolean(m.tier_label), (el) => el.child(this.badge(m.tier_label, t)))
            .when(isCur, (el) => el.child(div().flex_none().text_color(t.accent).child("✓")));
        }));
    };
    // an agent, its model and its reasoning: one block per role
    const role = (r) => {
      const agent = value(`${r}.agent`);
      const a = this.agent(agent);
      const prov = a?.provider ?? ""; // dim label next to the agent select; none: no label
      const efforts = this.effortOptions(agent);
      const mOpen = Boolean(this.modelsOpen[r]);
      const cat = this.catalogs[this.catKey(agent)];
      const nModels = cat?.doc ? (cat.doc.providers ?? []).reduce((s, pr) => s + (pr.models ?? []).length, 0) : 0;
      return v_flex().gap(6)
        .child(h_flex().gap(8)
          .child(h_flex().flex_1().gap(6).items_center()
            .child(v_flex().flex_1().gap(4).child(this.small("Agent", t)).child(this.select(`dk-sel-${r}.agent`, agent,
              this.agents.map((x) => [x.name, x.name]), (val, cx) =>
                // another agent: its own default model, never the old agent's
                this.act(cx, p.machine, ["settings", "set", `${r}.agent`, val, ...this.scopeArgs()], (cx) =>
                  this.act(cx, p.machine, ["settings", "set", `${r}.model`, "", ...this.scopeArgs()], (cx) => {
                    if (this.modelsOpen[r]) this.loadCatalog(cx, val);
                    this.loadPrefs(cx);
                  })), t)))
            .when(Boolean(prov), (el) => el.child(div().flex_none().text_size(11.5).text_color(t.dim).child(prov))))
          .child(v_flex().flex_1().gap(4).child(this.small("Model", t)).child(this.select(`dk-sel-${r}.model`, value(`${r}.model`),
            this.modelOptions(agent, value(`${r}.model`)), (val, cx) => this.setPref(cx, `${r}.model`, val), t))))
        .child(efforts.length
          ? v_flex().gap(4).child(this.small("Reasoning", t)).child(chips(`${r}.effort`, efforts))
          : this.small("This agent has no reasoning setting.", t))
        .child(v_flex().gap(4)
          .child(h_flex().id(`dk-models-${r}`).gap(6).items_center().cursor_pointer()
            .on_click((_e, cx) => {
              this.modelsOpen[r] = !mOpen;
              if (this.modelsOpen[r] && a?.provider) this.loadCatalog(cx, agent);
              cx.notify();
            })
            .child(div().w(10).text_color(t.dim).child(mOpen ? "⌄" : "›"))
            .child(this.small(`Models${nModels ? ` (${nModels})` : ""}`, t)))
          .when(mOpen, (el) => el.child(catalogView(r, agent))));
    };
    // one setting: name, what it does, where its value comes from, its control
    const setting = (keys, label, about, control, inline) => {
      const ks = [].concat(keys);
      const mine = ks.filter((k) => rowOf(k)?.source === scopeSource);
      const src = STRONGEST.find((x) => ks.some((k) => rowOf(k)?.source === x)) ?? "default";
      const head = v_flex().flex_1().min_w_0().gap(2)
        .child(h_flex().gap(8).items_center()
          .child(div().text_size(13).font_medium().child(label))
          .child(div().text_size(11).text_color(mine.length ? t.accent : t.dim).child(SOURCE[p.scope][src] ?? SOURCE[p.scope].other ?? ""))
          .when(mine.length > 0, (el) => el.child(div().id(`dk-p-reset-${ks[0]}`).text_size(11).text_color(t.accent).cursor_pointer()
            .on_click((_e, cx) => mine.forEach((k) => this.resetPref(cx, k))).child("Reset"))))
        .when(Boolean(about), (el) => el.child(div().text_size(11.5).text_color(t.dim).child(about)));
      return inline
        ? h_flex().id(`dk-p-${ks[0]}`).py(10).gap(12).items_center().border_b_1().border_color(t.border).child(head).child(control)
        : v_flex().id(`dk-p-${ks[0]}`).py(10).gap(8).border_b_1().border_color(t.border).child(head).child(control);
    };
    const section = (title, ...rows) => v_flex().pt(18)
      .child(div().pb(2).text_size(11.5).font_semibold().text_color(t.muted).child(title.toUpperCase()))
      .children(rows);

    const body = v_flex().id("dk-prefs-view").size_full().overflow_y_scrollbar().px(14).pb(20)
      .child(h_flex().id("dk-prefs-back").pt(12).pb(6).cursor_pointer().text_color(t.muted)
        .on_click((_e, cx) => { this.prefs = null; cx.notify(); }).child("‹ Tasks"))
      .child(div().text_size(15).font_semibold().child("Settings"))
      .child(h_flex().gap(6).pt(8).items_center()
        .child(this.small("Applies to", t))
        .child(this.chip("dk-ps-all", "Everywhere", p.scope === "everywhere", (_e, cx) => this.openPrefs(cx, "everywhere"), t))
        .when(Boolean(p.repo), (el) => el.child(this.chip("dk-ps-repo", `This space (${p.repo.split("/").pop()})`, p.scope === "repo", (_e, cx) => this.openPrefs(cx, "repo"), t))))
      .child(div().pt(6).text_size(11.5).text_color(t.dim).child(p.scope === "repo"
        ? `What you set here wins over Everywhere, for ${p.repo} only.`
        : "Every repo, unless a repo sets its own. Agent commands and notifications stay in ~/.config/docket/config.toml."))
      .when(Boolean(this.message), (el) => el.child(div().pt(8).text_size(12).text_color(t.blocked).child(short(this.message))));
    if (!p.rows) return body.child(div().pt(12).text_color(t.dim).child("Loading…"));
    return body
      .child(section("Workers",
        setting(["worker.agent", "worker.model", "worker.effort"], "Worker", "Who does each task. A cheaper model fits most tasks.", role("worker")),
        setting("max_running", "Tasks at once", "Per repo. More wait their turn and start by themselves.", stepper("max_running", 1), true),
        setting("task.setup", "Before the work", "Steps its worker does before the work.", textarea("task.setup", 64)),
        setting("task.finish", "Before it says ready", "Steps its worker runs before review, e.g. the checks.", textarea("task.finish", 64))))
      .child(section("Review",
        setting("review.on", "Review", "A second agent reviews each task before it reaches you.", chips("review.on", [["true", "On"], ["false", "Off"]]), true),
        setting("review.rounds", "Fix rounds", "Cap on review → fix loops; past it the task waits on you.", stepper("review.rounds", 0), true),
        setting("review.must_fix", "Must fix", "Findings at these levels go back to the worker.", (() => {
          const set = value("review.must_fix").split(",").filter(Boolean);
          return h_flex().gap(4).children(["blocker", "major", "minor"].map((l) =>
            this.chip(`dk-p-mf-${l}`, l, set.includes(l), (_e, cx) =>
              this.setPref(cx, "review.must_fix", (set.includes(l) ? set.filter((x) => x !== l) : [...set, l]).join(",")), t)));
        })(), true),
        setting(["review.agent", "review.model", "review.effort"], "Reviewer", "A stronger model here catches more.", role("review")),
        setting("review.rules", "Every review also checks", "Added to every reviewer's brief. Repo rules belong in its AGENTS.md or CLAUDE.md.", textarea("review.rules", 64))))
      .child(section("Merge",
        setting("merge", "Merge", "What happens when a task is ready.", chips("merge", [["ask", "Ask me"], ["checks", "After checks"], ["auto", "On its own"]], (cx, val) => val === "checks" && value("pr") !== "true" ? this.setMergeOnChecks(cx) : this.setPref(cx, "merge", val))),
        setting("pr", "Pull request per task", "Pushed and opened at ready; Accept squash-merges it.", chips("pr", [["true", "On"], ["false", "Off"]]), true)))
      .child(section("Accept",
        setting("accept.check", "Check before merging", "Runs on the rebased tip before Accept merges. A failure blocks the accept. Empty: none. Not run when pull requests are on.",
          p.inputs["accept.check"] ? Input.new(p.inputs["accept.check"]).h(28).px(8).rounded(7).border_1().border_color(t.input).bg(t.background).text_size(12.5) : div()),
        setting("accept.check_timeout", "Check time limit", "The check is stopped after this long. Like 10m.",
          p.inputs["accept.check_timeout"] ? Input.new(p.inputs["accept.check_timeout"]).w(90).h(28).px(8).rounded(7).border_1().border_color(t.input).bg(t.background).text_size(12.5) : div(), true)))
      .child(section("Captain & autopilot",
        setting(["captain.agent", "captain.model", "captain.effort"], "Captain", "Turns requests into tasks; wakes on autopilot.", role("captain")),
        setting("autopilot.every", "Wake every", "Besides each ready, done or failed task. Like 30m or 2h.",
          p.inputs["autopilot.every"] ? Input.new(p.inputs["autopilot.every"]).w(90).h(28).px(8).rounded(7).border_1().border_color(t.input).bg(t.background).text_size(12.5) : div(), true),
        setting("autopilot.rules", "Rules", "What the captain keeps to on every wake.", textarea("autopilot.rules", 200))));
  }

  small(text, t) { return div().text_size(11.5).text_color(t.dim).child(text); }

  tick() {
    const where = [null, ...machines().filter((m) => m.name && m.layout === "ready").map((m) => m.name)];
    for (const on of where) docket(["tick"], { on, timeout: 60000 }).catch(() => {});
  }

  // docket <args> on the task's machine, then refresh.
  act(cx, machine, args, done) {
    this.busy = args[0];
    this.message = "";
    cx.notify();
    cx.spawn(async (cx) => {
      try {
        const r = await docket(args, { on: machine || null, timeout: 60000 });
        if (r.code !== 0) this.message = (r.stderr || r.stdout).trim().replace(/^docket: /, "");
        else if (done) done(cx); // its own cx: never one from an earlier call
      } catch (e) {
        this.message = String(e.message ?? e);
      }
      this.busy = "";
      this.refresh(cx);
    });
  }

  // Why the person must act, or null: docket's own reason, else the agent
  // waits for a reply in its terminal.
  needs(t) {
    if (t.needs_you) return t.needs_you;
    if (t.state !== "running" && t.state !== "review") return null;
    const a = addr(t, t.state === "review" ? t.reviewer : t.terminal);
    const ag = agents().find((x) => x.address === a);
    if (ag?.status === "blocked") return "reply";
    const term = terminals().find((x) => x.address === a);
    const st = term?.status?.state ?? term?.status;
    return st === "blocked" || st === "error" ? "reply" : null;
  }

  // Red means broken or blocked; a task to accept is good news.
  alarm(t) { const n = this.needs(t); return n === "failed" || n === "reply" || n === "idle" || n === "closed" || n === "newer"; }

  group(t) {
    if (t.state === "ready") return "ready";
    if (this.needs(t)) return "needs";
    if (t.state === "running" || t.state === "review") return "running";
    if (t.state === "queued") return "queued";
    if (t.state === "todo") return "todo";
    if (t.state === "done") return "done";
    return null; // cancelled
  }

  space() {
    const f = focused();
    return f ? spaces().find((s) => s.id === f.space) : null;
  }

  shown() {
    const q = this.filter.value().trim().toLowerCase();
    const sp = this.scope === "space" ? this.space() : null;
    const dir = sp ? this.projectDir() : "";
    return this.tasks.filter((t) => {
      if (sp && ((sp.machine ?? "") !== t.machine || !dir || !(dir === t.repo || dir.startsWith(t.repo + "/")))) return false;
      return !q || `${t.id} ${t.title} ${t.status}`.toLowerCase().includes(q);
    });
  }

  render(cx) {
    const t = theme();
    const overlay = props()?.overlay;
    const want = shared("docket.open"); // the Graph panel asks for a task's detail
    if (want) {
      setShared("docket.open", null);
      this.open = want; this.message = "";
      const task = this.openTask();
      if (task) this.loadProof(task, cx);
    }
    const root = v_flex().id("docket").size_full().bg(t.surface).text_color(t.foreground).text_size(13)
      .when(Boolean(overlay), (el) => el.w(420).h(620)); // an overlay sizes to its content: give the list room
    const open = this.openTask();
    if (open) return root.child(this.detail(open, t, cx));
    if (this.form) return root.child(this.addForm(t, cx));
    if (this.prefs) return root.child(this.prefsView(t));
    return root.child(this.header(t)).child(this.list(t));
  }

  chip(id, label, on, click, t) {
    return div().id(id).px(10).py(4).rounded(7).cursor_pointer().text_size(12.5)
      .bg(on ? t.selected : t.surface).text_color(on ? t.foreground : t.muted)
      .hover((s) => s.bg(t.hover)).on_click(click).child(label);
  }

  button(id, label, primary, click, t) {
    return h_flex().id(id).h(28).px(12).items_center().rounded(7).border_1().cursor_pointer()
      .border_color(primary ? t.solid : t.input).bg(primary ? t.solid : t.raised)
      .text_color(primary ? t.solid_foreground : t.foreground).text_size(12.5)
      .opacity(this.busy ? 0.5 : 1).hover((s) => s.opacity(0.85)).on_click(click).child(label);
  }

  header(t) {
    const needs = this.tasks.filter((x) => this.alarm(x)).length;
    const ready = this.tasks.filter((x) => x.state === "ready").length;
    return v_flex().px(12).pt(12).pb(8).gap(8).border_b_1().border_color(t.border)
      .child(h_flex().items_center().justify_between()
        .child(h_flex().gap(8).items_center()
          .child(div().text_size(15).font_semibold().child("Tasks"))
          .when(needs > 0, (el) => el.child(div().px(7).rounded(9).bg(t.blocked).text_color(t.background).text_size(11.5).child(String(needs))))
          .when(ready > 0, (el) => el.child(div().px(7).rounded(9).bg(t.ansi2).text_color(t.background).text_size(11.5).child(`${ready} ready`))))
        .child(h_flex().gap(6)
          .child(this.button("dk-prefs", "⚙", false, (_e, cx) => this.openPrefs(cx, "everywhere"), t))
          .child(this.button("dk-add", "+ Add", false, (_e, cx) => this.startForm(cx), t))))
      .child(Input.new(this.filter).h(30).px(9).rounded(8).border_1().border_color(t.input).bg(t.background).text_size(12.5))
      .child(h_flex().gap(4)
        .child(this.chip("dk-space", "This space", this.scope === "space", (_e, cx) => { this.scope = "space"; cx.notify(); }, t))
        .child(this.chip("dk-all", "All spaces", this.scope === "all", (_e, cx) => { this.scope = "all"; cx.notify(); }, t)))
      .child(this.projectBar(t))
      .when(Boolean(this.message) && !this.open && !this.form, (el) => el.child(div().text_size(12).text_color(t.blocked).child(short(this.message))))
      .when(Boolean(this.errors[""]), (el) => el.child(div().text_size(11.5).text_color(t.blocked).child(`docket: ${this.errors[""]}`)));
  }

  list(t) {
    const tasks = this.shown();
    const body = v_flex().id("dk-list").flex_1().min_h(0).overflow_y_scrollbar().px(6).pb(12);
    if (!tasks.length) {
      return body.child(div().p(16).text_color(t.dim).child(this.scope === "space"
        ? "No tasks in this space. + Add one, or ask the captain." : "No tasks yet."));
    }
    for (const [key, label] of GROUPS) {
      let items = tasks.filter((x) => this.group(x) === key);
      if (!items.length) continue;
      if (key === "done") items = items.slice(-DONE_SHOWN).reverse();
      const folded = this.folded[key];
      body.child(h_flex().id(`dk-g-${key}`).px(6).pt(14).pb(4).gap(6).cursor_pointer().text_color(t.muted)
        .on_click((_e, cx) => { this.folded[key] = !folded; cx.notify(); })
        .child(div().w(10).child(folded ? "›" : "⌄")).child(label)
        .child(div().text_color(t.dim).child(String(items.length))));
      if (!folded) body.children(items.map((x) => this.row(x, t)));
    }
    return body;
  }

  dot(task, t) {
    const color = task.state === "ready" ? t.ansi2 : this.alarm(task) ? t.blocked : task.state === "done" ? t.done : task.state === "running" || task.state === "review" ? t.working : t.dim;
    return div().w(9).h(9).mt(5).rounded(5).flex_none().bg(color);
  }

  // A task's own metadata as small dim badges, only for the fields its JSON
  // actually carries (old tasks lack them): an automation's inbound task, a
  // replay of another task, and the agent·model that worked it.
  badges(task, t) {
    const out = [];
    const src = task.source ? String(task.source).replace(/^automation:/, "") : "";
    if (src) out.push(this.badge(`auto:${src}`, t));
    if (task.bench_of) out.push(this.badge(`replay of ${task.bench_of}`, t));
    const am = [task.agent, task.model].filter(Boolean).join("·");
    if (am) out.push(div().pt(1).text_size(10.5).text_color(t.dim).child(am));
    return out;
  }

  badge(label, t) {
    return div().px(6).py(1).rounded(4).bg(t.raised).text_color(t.dim).text_size(10.5).child(label);
  }

  row(task, t) {
    const n = this.needs(task);
    const sub = [task.id, n ? { accept: "Ready to accept", failed: "Failed", reply: task.status?.startsWith("needs you:") ? task.status : "Waits for your reply", idle: "Worker idle", closed: "PR closed", newer: "Merged PR has newer commits" }[n] : task.state === "review" ? "In review" : task.status, base(task.repo), task.machine]
      .filter(Boolean).join(" · ");
    const badges = this.badges(task, t);
    return h_flex().id(`dk-r-${task.machine}-${task.id}`).px(8).py(7).gap(10).rounded(8).items_start().cursor_pointer()
      .hover((s) => s.bg(t.hover))
      .on_click((_e, cx) => { this.open = { id: task.id, machine: task.machine }; this.message = ""; this.loadProof(task, cx); cx.notify(); })
      .child(this.dot(task, t))
      .child(v_flex().flex_1().min_w_0().gap(2)
        .child(div().truncate().child(task.title))
        .child(div().truncate().text_size(11.5).text_color(t.dim).child(sub))
        .when(badges.length > 0, (el) => el.child(h_flex().gap(4).flex_wrap().children(badges))));
  }

  openTask() {
    return this.open && this.tasks.find((x) => x.id === this.open.id && x.machine === this.open.machine);
  }

  proofKey(task) { return `${task.machine}:${task.proof}@${task.updated}`; }

  loadProof(task, cx) {
    const key = this.proofKey(task);
    if (!task.proof || key in this.proof) return;
    this.proof[key] = null;
    cx.spawn(async (cx) => {
      const on = { on: task.machine || null };
      const [text, shape] = await Promise.all([readTextFile(task.proof, on).catch(() => null),
        readTextFile(task.proof.replace(/[^/]*$/, "shape.md"), on).catch(() => null)]);
      if (text) await this.stageImages(task, text);
      this.proof[key] = text ?? "_The proof file is gone._";
      this.shape[key] = shape;
      cx.notify();
    });
  }

  // image() reads from the app home only (~/.config/herdr-app), not from any
  // path on disk: the proof's pictures are copied there, per task, when it loads.
  // A remote task's pictures come over `exec --on` as base64 (exec has no stdin
  // and returns text), are written next to their final place, then decoded.
  imgDir(task) { return `data/docket-proofs/${task.machine ? task.machine + "/" : ""}${task.id}`; }
  imageRefs(text) {
    return [...text.matchAll(/!\[([^\]]*)\]\(([^)\s]+)\)/g)]
      .filter((m) => !/^[a-z][a-z0-9+.-]*:|^\//i.test(m[2]) && !m[2].includes("..")); // relative, inside the proof folder
  }

  stageImages(task, text, cx) {
    const files = this.imageRefs(text).map((m) => m[2]);
    if (!files.length) return Promise.resolve();
    const dir = task.proof.replace(/[^/]*$/, "");
    const D = `${appHome()}/${this.imgDir(task)}`;
    // remote: each picture's base64 into "$D/f.b64" (mode b64), else copied from dir
    // (mode cp); then print "file<TAB>width<TAB>height" for the PNGs (their IHDR, via od)
    const sh = 'D=$1; mode=$2; src=$3; shift 3; for f; do mkdir -p "$D/$(dirname "$f")" || continue; if [ "$mode" = b64 ]; then base64 -d < "$D/$f.b64" > "$D/$f"; ok=$?; rm -f "$D/$f.b64"; [ $ok = 0 ] || continue; else cp -f "$src$f" "$D/$f" || continue; fi; set -- $(od -An -tu1 -N24 "$D/$f"); [ "$1 $2 $3 $4" = "137 80 78 71" ] && printf "%s\t%s\t%s\n" "$f" $((${17}*16777216+${18}*65536+${19}*256+${20})) $((${21}*16777216+${22}*65536+${23}*256+${24})); done';
    const fetched = task.machine ? this.fetchImages(task, dir, D, files) : Promise.resolve(files);
    return fetched.then((got) => got.length ? exec("/bin/sh", ["-c", sh, "sh", D, task.machine ? "b64" : "cp", dir, ...got], { timeout: 10000 }) : { stdout: "" })
      .then((r) => {
        for (const line of (r.stdout ?? "").split("\n")) {
          const [f, w, h] = line.split("\t");
          if (f && +w > 0 && +h > 0) this.imgSize[`${this.imgDir(task)}/${f}`] = [+w, +h];
        }
      }).catch(() => null);
  }

  // Reads the pictures on the task's machine as "file\nbase64\n" pairs and writes
  // each base64 to "$D/f.b64" here; resolves with the files written.
  async fetchImages(task, dir, D, files) {
    const sh = 'cd "$1" || exit 1; shift; for f; do [ -f "$f" ] || continue; printf "%s\n" "$f"; base64 < "$f" | tr -d "\n"; echo; done';
    const r = await exec("/bin/sh", ["-c", sh, "sh", dir, ...files], { on: task.machine, timeout: 30000 });
    const lines = (r.stdout ?? "").split("\n"), got = [];
    for (let i = 0; i + 1 < lines.length; i += 2) {
      const f = lines[i], b64 = lines[i + 1];
      if (!files.includes(f) || !b64) continue;
      const tmp = `${D}/${f}.b64`;
      await exec("/bin/sh", ["-c", 'mkdir -p "$(dirname "$1")" && rm -f "$1"', "sh", tmp]);
      if (await writeTextFile(tmp, b64, null).then(() => true, () => false)) got.push(f);
    }
    return got;
  }

  // The proof's Markdown, its images shown: TextView draws no image, so each
  // `![alt](file)` becomes a picture between the text around it. A before
  // picture followed by an after one (by their alt text, only a label between)
  // sit side by side, captioned. A remote task's pictures are fetched first.
  // A picture's box is its natural height, so it is sized from the PNG's own
  // dimensions and the measured column width: no empty bands around it.
  proofView(task, text, t) {
    const md = (id, x) => TextView.markdown(id, x).selectable(true);
    const refs = this.imageRefs(text);
    if (!refs.length) return md(`dk-proof-${task.id}`, text);
    const pic = (m, width) => {
      const el = image(`${this.imgDir(task)}/${m[2]}`).rounded(6);
      const size = this.imgSize[`${this.imgDir(task)}/${m[2]}`];
      if (!size || width < 40) return el.w_full();
      const w = Math.min(width, size[0]);
      return el.w(w).h(Math.round((w * size[1]) / size[0]));
    };
    const isBefore = (m) => /^\s*(before|avant)/i.test(m[1]);
    const isAfter = (m) => /^\s*(after|apr[èe]s)/i.test(m[1]);
    const LABEL = /\*{0,2}\s*(before|avant|after|apr[èe]s)[^\n]{0,30}$/i; // a label line right above a picture
    const full = Math.floor(this.proofW), half = Math.floor((this.proofW - 10) / 2);
    const col = v_flex().w_full().gap(8).on_size_change((s, cx) => {
      if (Math.abs(s.width - this.proofW) > 1) { this.proofW = s.width; cx.notify(); }
    });
    let last = 0, n = 0;
    for (let i = 0; i < refs.length; i++) {
      const m = refs[i], nx = refs[i + 1];
      let before = text.slice(last, m.index);
      const between = nx ? text.slice(m.index + m[0].length, nx.index) : "";
      const pair = nx && isBefore(m) && isAfter(nx) && between.trim().length <= 60;
      if (pair) before = before.trimEnd().replace(LABEL, "");
      if (before.trim()) col.child(md(`dk-proof-${task.id}-${n++}`, before));
      if (pair) {
        const side = (x) => v_flex().flex_1().min_w_0().gap(4)
          .child(div().text_size(11.5).text_color(t.dim).child(x[1] || "")).child(pic(x, half));
        col.child(h_flex().w_full().gap(10).items_start().child(side(m)).child(side(nx)));
        last = nx.index + nx[0].length;
        i++;
      } else {
        col.child(pic(m, full));
        last = m.index + m[0].length;
      }
    }
    return col.child(md(`dk-proof-${task.id}-${n}`, text.slice(last)));
  }

  // ---- changes: the task's branch against its base, or since its last review ----

  range(task) {
    const h = task.heads ?? [];
    return this.since === "last" && h.length > 1 ? `${h[h.length - 2]}..${task.branch}` : `${task.base}...${task.branch}`;
  }

  diffKey(task) { return `${task.machine}:${task.id}:${this.range(task)}@${task.updated}`; }

  loadDiff(task, cx) {
    const key = this.diffKey(task);
    if (key in this.diff) return;
    const d = this.diff[key] = { files: null, lines: {}, all: {} };
    cx.spawn(async (cx) => {
      try {
        const r = await exec("git", ["diff", "--numstat", "--no-renames", this.range(task)], { cwd: task.repo, on: task.machine || null, timeout: 10000 });
        if (r.code !== 0) throw new Error(r.stderr.trim());
        d.files = r.stdout.split("\n").filter(Boolean).map((l) => {
          const [add, del, path] = l.split("\t");
          return { path, add: add === "-" ? 0 : +add, del: del === "-" ? 0 : +del, binary: add === "-" };
        });
      } catch (e) { d.error = String(e.message ?? e); d.files = []; }
      cx.notify();
    });
  }

  loadFile(task, path, cx) {
    const d = this.diff[this.diffKey(task)];
    if (!d || path in d.lines) return;
    d.lines[path] = null;
    cx.spawn(async (cx) => {
      const r = await exec("git", ["diff", "--no-color", "--no-ext-diff", this.range(task), "--", path], { cwd: task.repo, on: task.machine || null, timeout: 10000 }).catch(() => null);
      const all = (r?.stdout ?? "").split("\n");
      const first = all.findIndex((l) => l.startsWith("@@"));
      d.lines[path] = first < 0 ? ["No text diff"] : all.slice(first);
      cx.notify();
    });
  }

  // Diff lines, colored like herdr's Changes.
  diffLines(lines, t) {
    return lines.map((l, i) => {
      const k = l[0];
      return div().id(`dk-dln-${i}`).px(8).whitespace_nowrap()
        .font_family(settings().font_family ?? "JetBrains Mono").text_size(11)
        .when(k === "+", (e) => e.bg(t.ansi2 + "18")).when(k === "-", (e) => e.bg(t.ansi1 + "18"))
        .when(k === "@", (e) => e.text_color(t.dim)).child(l || " ");
    });
  }

  // Markdown whose ```diff blocks are drawn as colored diffs.
  markdownWithDiffs(id, text, t) {
    const parts = text.split(/^```diff[^\n]*\n([\s\S]*?)^```[ \t]*$/m);
    return v_flex().gap(6).children(parts.map((p, i) => i % 2
      ? v_flex().id(`${id}-d${i}`).rounded(6).bg(t.surface).py(4).overflow_x_scrollbar().children(this.diffLines(p.replace(/\n$/, "").split("\n"), t))
      : p.trim() ? TextView.markdown(`${id}-m${i}`, p).selectable(true) : div()));
  }

  changes(task, t, cx) {
    this.loadDiff(task, cx);
    const d = this.diff[this.diffKey(task)];
    const reviewed = (task.heads ?? []).length > 1;
    const view = v_flex().gap(4)
      .when(reviewed, (el) => el.child(h_flex().gap(4).pb(4)
        .child(this.chip("dk-since-all", "Everything", this.since === "all", (_e, cx) => { this.since = "all"; cx.notify(); }, t))
        .child(this.chip("dk-since-last", "Since last review", this.since === "last", (_e, cx) => { this.since = "last"; cx.notify(); }, t))));
    if (!d?.files) return view.child(div().text_color(t.dim).child("Loading…"));
    if (d.error) return view.child(div().text_size(12).text_color(t.blocked).child(short(d.error)));
    if (!d.files.length) return view.child(div().text_color(t.dim).child("No changes yet."));
    const add = d.files.reduce((s, f) => s + f.add, 0), del = d.files.reduce((s, f) => s + f.del, 0);
    view.child(div().text_size(11.5).text_color(t.dim).child(`${d.files.length} files · +${add} −${del}`));
    for (const f of d.files) {
      const key = `${this.diffKey(task)}:${f.path}`;
      const open = this.unfolded?.[key];
      const lockfile = GENERATED.test(f.path);
      view.child(h_flex().id(`dk-df-${f.path}`).gap(8).py(3).px(6).rounded(6).cursor_pointer().hover((s) => s.bg(t.hover))
        .on_click((_e, cx) => { (this.unfolded ??= {})[key] = !open; if (!open) this.loadFile(task, f.path, cx); cx.notify(); })
        .child(div().w(10).text_color(t.dim).child(open ? "⌄" : "›"))
        .child(div().flex_1().min_w_0().truncate().text_size(12).child(f.path))
        .when(lockfile, (el) => el.child(div().text_size(11).text_color(t.dim).child("generated")))
        .when(f.binary, (el) => el.child(div().text_size(11).text_color(t.dim).child("binary")))
        .when(f.add > 0, (el) => el.child(div().text_size(11).text_color(t.ansi2).child(`+${f.add}`)))
        .when(f.del > 0, (el) => el.child(div().text_size(11).text_color(t.ansi1).child(`−${f.del}`))));
      if (!open) continue;
      const lines = d.lines[f.path];
      if (!lines) { view.child(div().pl(24).text_color(t.dim).child("Loading…")); continue; }
      const cut = !d.all[f.path] && lines.length > DIFF_SHOWN;
      view.child(v_flex().id(`dk-dl-${f.path}`).rounded(6).bg(t.background).py(4).overflow_x_scrollbar()
        .children(this.diffLines(cut ? lines.slice(0, DIFF_SHOWN) : lines, t))
        .when(cut, (el) => el.child(div().id(`dk-dall-${f.path}`).px(8).pt(4).text_color(t.accent).cursor_pointer()
          .on_click((_e, cx) => { d.all[f.path] = true; cx.notify(); }).child(`Show all ${lines.length} lines`))));
    }
    return view;
  }

  detail(task, t, cx) {
    const m = task.machine;
    const term = addr(task, task.terminal);
    const n = this.needs(task);
    const section = (title) => div().pt(14).pb(4).text_size(11.5).text_color(t.dim).child(title);
    const actions = h_flex().gap(6).flex_wrap();
    if ((task.state === "ready" && task.pr_state !== "closed" && task.pr_state !== "newer") || (task.state === "running" && task.pr_state === "merged")) {
      actions.child(this.button("dk-accept", "Accept", true, (_e, cx) => this.act(cx, m, ["accept", task.id]), t));
    }
    if (task.state === "todo" || task.state === "failed") {
      actions.child(this.button("dk-start", task.state === "failed" ? "Retry" : "Start", true, (_e, cx) => this.act(cx, m, ["start", task.id]), t));
      actions.child(this.button("dk-next", "Start next", false, (_e, cx) => this.act(cx, m, ["start", task.id, "--next"]), t));
    }
    if (term) {
      actions.child(this.button("dk-open", "Open conversation", false, () => run("terminal.keep", { terminal: term }), t));
      actions.child(this.button("dk-park", "Hide", false, () => run("terminal.park", { terminal: term }), t));
    }
    if (!["done", "cancelled"].includes(task.state)) {
      actions.child(this.button("dk-cancel", "Cancel", false, (_e, cx) => this.act(cx, m, ["cancel", task.id]), t));
    }

    const all = task.findings || [];
    const open = all.filter((f) => f.state === "open");
    const hot = open.filter((f) => f.level === "blocker" || f.level === "major");
    const closed = all.length - open.length;
    const levels = ["blocker", "major", "minor"].map((l) => [l, open.filter((f) => f.level === l).length]).filter(([, c]) => c);
    const dkey = this.diffKey(task);
    const stat = this.diff[dkey]?.files;
    const fold = (id, title, isOpen, toggle) => h_flex().id(id).pt(14).pb(4).gap(6).cursor_pointer().text_size(11.5).text_color(t.dim)
      .on_click((_e, cx) => { toggle(); cx.notify(); })
      .child(div().w(10).child(isOpen ? "⌄" : "›")).child(title);
    const folds = ((this.folds ??= {})[task.machine + ":" + task.id] ??= {});
    const flip = (k) => () => { folds[k] = !folds[k]; };
    const summary = [];
    if (task.status && !n) summary.push([task.status, t.foreground]);
    if (all.length) summary.push([open.length ? `${open.length} open: ${levels.map(([l, c]) => `${c} ${l}`).join(", ")}` : "No open findings", hot.length ? t.blocked : t.foreground]);
    if (stat?.length) summary.push([`${stat.length} files · +${stat.reduce((x, f) => x + f.add, 0)} −${stat.reduce((x, f) => x + f.del, 0)}`, t.foreground]);

    const body = v_flex().id("dk-detail").flex_1().min_h(0).overflow_y_scrollbar().px(14).pb(16)
      .child(h_flex().id("dk-back").pt(12).pb(6).gap(6).cursor_pointer().text_color(t.muted)
        .on_click((_e, cx) => { this.open = null; cx.notify(); }).child("‹ Tasks"))
      .child(div().text_size(15).font_semibold().child(task.title))
      .child(div().pt(2).text_size(11.5).text_color(t.dim)
        .child([task.id, task.state, base(task.repo), task.branch, task.machine].filter(Boolean).join(" · ")))
      .when(Boolean(task.pr), (el) => el.child(div().id("dk-pr").pt(6).text_color(t.accent).cursor_pointer()
        .on_click(() => exec("open", [task.pr]).catch(() => {})).child("Pull request ↗")))
      .when(Boolean(n), (el) => el.child(div().mt(8).px(9).py(6).rounded(7).bg(t.raised).text_color(n === "accept" ? t.foreground : t.blocked)
        .child({ accept: task.state === "running" ? "Its pull request is merged: accept to finish, or open the conversation." : "Ready: read the proof, then accept or send it back.", failed: `Failed: ${short(task.status)}`, reply: task.status?.startsWith("needs you:") ? short(task.status) : "The agent waits for your reply: open the conversation.", idle: "The worker stopped while the task runs: open the conversation.", closed: "Its pull request was closed: cancel the task, or open the conversation.", newer: "Merged PR has newer commits: open the conversation or cancel." }[n])))
      .child(div().pt(10).child(actions))
      .when(Boolean(this.message), (el) => el.child(div().pt(8).text_size(12).text_color(t.blocked).child(short(this.message))))
      .when(summary.length > 0, (el) => el.child(v_flex().id("dk-summary").pt(10).gap(2).text_size(12)
        .children(summary.map(([x, c]) => div().text_color(c).child(x)))));

    // the shape first, open: the change at a glance, before its proof
    const shape = this.shape[this.proofKey(task)];
    if (shape) {
      body.child(h_flex().id("dk-shape").pt(14).pb(4).gap(6).cursor_pointer().text_size(11.5).text_color(t.dim)
        .on_click((_e, cx) => { this.shapeOpen = !this.shapeOpen; cx.notify(); })
        .child(div().w(10).child(this.shapeOpen ? "⌄" : "›")).child("Shape"));
      if (this.shapeOpen) body.child(div().p(10).rounded(8).bg(t.background)
        .child(this.markdownWithDiffs(`dk-shape-${task.id}`, shape, t)));
    }
    if (task.proof) {
      body.child(section("Proof"))
        .child(div().p(10).rounded(8).bg(t.background)
          .child(this.proofView(task, this.proof[this.proofKey(task)] ?? "Loading…", t)));
    }
    if (task.branch && task.base) body.child(section("Changes")).child(this.changes(task, t, cx));

    if (all.length) {
      // collapsed, but open blocker/major findings are never hidden
      const fOpen = Boolean(folds.findings) || hot.length > 0;
      const row = (f, i) => h_flex().id(`dk-f-${i}`).gap(8).py(3).items_start()
        .child(div().flex_none().w(56).text_size(11.5).text_color(f.state !== "open" ? t.dim : f.level === "minor" ? t.dim : t.blocked).child(`F${f.id} ${f.level}`))
        .child(v_flex().flex_1().min_w_0()
          .child(div().child(f.state === "open" ? f.text : `[${f.state}] ${f.text}`))
          .when(Boolean(f.evidence) && f.state !== "open", (el) => el.child(div().text_size(11.5).text_color(t.dim).child(f.evidence))));
      body.child(fold("dk-findings", `Review findings (${all.length})`, fOpen, flip("findings")));
      if (fOpen) {
        if (closed > 0) {
          body.child(div().id("dk-f-all").pb(4).text_size(11.5).text_color(t.dim).cursor_pointer()
            .on_click((_e, cx) => { this.allFindings = !this.allFindings; cx.notify(); })
            .child(this.allFindings ? "Show open only" : `Show ${closed} fixed or wontfix`));
        }
        body.children((this.allFindings ? all : open).map(row));
      }
    }

    if (task.feedback?.length) {
      const o = Boolean(folds.sent);
      body.child(fold("dk-sent", `Sent back (${task.feedback.length})`, o, flip("sent")));
      if (o) body.children(task.feedback.map((f, i) => div().id(`dk-fb-${i}`).py(2).child(`• ${f}`)));
    }
    if (task.prompt) {
      const lines = task.prompt.split("\n");
      const long = lines.length > 3;
      const all3 = Boolean(folds.asked);
      body.child(section("Asked"))
        .child(long && !all3
          ? div().text_size(12).child(lines.slice(0, 3).join("\n") + "\n…")
          : TextView.markdown(`dk-prompt-${task.id}`, task.prompt).selectable(true));
      if (long) body.child(div().id("dk-asked-all").pt(4).text_size(11.5).text_color(t.accent).cursor_pointer()
        .on_click((_e, cx) => { folds.asked = !folds.asked; cx.notify(); }).child(all3 ? "Show less" : `Show all ${lines.length} lines`));
    }

    if (task.state === "ready") {
      body.child(section("Send it back"))
        .child(h_flex().gap(6)
          .child(Input.new(this.feedback).flex_1().h(30).px(9).rounded(8).border_1().border_color(t.input).bg(t.background).text_size(12.5))
          .child(this.button("dk-reject", "Send back", false, (_e, cx) => {
            const why = this.feedback.value().trim();
            if (!why) { this.message = "Say what should change first."; cx.notify(); return; }
            this.act(cx, m, ["reject", task.id, why], () => this.feedback.set_value(""));
          }, t)));
    }
    return body;
  }

  startForm(cx) {
    const sp = this.space();
    this.form = {
      title: InputState.new({ placeholder: "What should be done?" }),
      prompt: TextareaState.new({ placeholder: "Details for the agent (optional)" }),
      start: "auto",
      agent: "",
      model: "",
      effort: "",
      review: "",
      repo: sp?.folder ?? "",
      machine: sp?.machine ?? "",
    };
    this.message = "";
    this.loadAgents(cx, this.form.machine);
    this.form.title.focus();
    cx.notify();
  }

  addForm(t, cx) {
    const f = this.form;
    const label = (s) => div().pt(12).pb(5).text_size(11.5).text_color(t.dim).child(s);
    const submit = (_e, cx) => {
      const title = f.title.value().trim();
      if (!title) { this.message = "A title is needed."; cx.notify(); return; }
      if (!f.repo) { this.message = "Focus a space whose folder is the repo first."; cx.notify(); return; }
      const args = ["add", title, "--repo", f.repo, "--start", f.start];
      const prompt = f.prompt.value().trim();
      if (prompt) args.push("--prompt", prompt);
      if (f.agent) args.push("--agent", f.agent);
      if (f.model) args.push("--model", f.model);
      if (f.effort) args.push("--effort", f.effort);
      if (f.review) args.push("--review", f.review);
      this.act(cx, f.machine, args, () => { this.form = null; });
    };
    return v_flex().id("dk-form").size_full().overflow_y_scrollbar().px(14).py(12)
      .child(h_flex().justify_between().items_center()
        .child(div().text_size(15).font_semibold().child("New task"))
        .child(div().id("dk-form-close").cursor_pointer().text_color(t.muted).on_click((_e, cx) => { this.form = null; cx.notify(); }).child("Cancel")))
      .child(div().pt(4).text_size(11.5).text_color(t.dim).child(f.repo ? `In ${f.repo}${f.machine ? ` on ${f.machine}` : ""}` : "No repo: focus a space first."))
      .child(label("Title"))
      .child(Input.new(f.title).h(32).px(9).rounded(8).border_1().border_color(t.input).bg(t.background).text_size(13))
      .child(label("Details"))
      .child(div().h(140).p(8).rounded(8).border_1().border_color(t.input).bg(t.background)
        .child(Textarea.new(f.prompt).w_full().h_full().text_size(12.5)))
      .child(label("Start"))
      .child(h_flex().gap(4).children([["auto", "Now"], ["next", "Next"], ["manual", "Later (to do)"]].map(([k, s]) =>
        this.chip(`dk-s-${k}`, s, f.start === k, (_e, cx) => { f.start = k; cx.notify(); }, t))))
      .child(h_flex().gap(10).items_start()
        .child(v_flex().flex_1().child(label("Agent")).child(this.select("dk-f-agent", f.agent,
          [["", "Default"], ...this.agents.map((a) => [a.name, a.name])], (v) => { f.agent = v; f.model = ""; f.effort = ""; }, t)))
        .child(v_flex().flex_1().child(label("Model")).child(f.agent
          ? this.select("dk-f-model", f.model, this.modelOptions(f.agent, f.model), (v) => { f.model = v; }, t)
          : div().h(28).px(2).text_size(12).text_color(t.dim).child("The worker's default"))))
      .when(Boolean(f.agent) && this.effortOptions(f.agent).length > 0, (el) => el
        .child(label("Reasoning"))
        .child(h_flex().gap(4).flex_wrap().children([["", "Default"], ...this.effortOptions(f.agent)].map(([v, l]) =>
          this.chip(`dk-f-e-${v || "default"}`, l, f.effort === v, (_e, cx) => { f.effort = v; cx.notify(); }, t)))))
      .child(label("Review"))
      .child(h_flex().gap(4).children([["", "Default"], ["on", "On"], ["off", "Off"]].map(([k, s]) =>
        this.chip(`dk-rv-${k || "default"}`, s, f.review === k, (_e, cx) => { f.review = k; cx.notify(); }, t))))
      .when(Boolean(this.message), (el) => el.child(div().pt(10).text_size(12).text_color(t.blocked).child(short(this.message))))
      .child(h_flex().pt(16).justify_end().child(this.button("dk-submit", "Add task", true, submit, t)));
  }
}
