// Docket graph: the --after links between tasks, one DAG per repo, left to right.
// Reads through the docket CLI on each machine; keeps no state of its own.
import { View, div } from "gpui-kit";
import { v_flex, h_flex } from "gpui-base";
import { exec, run, theme, machines, spaces, focused, terminals, panes, home, setShared, checking, window, props } from "herdr";

const docket = (args, opts) => exec("/bin/sh", ["-c", 'PATH="$HOME/bin:$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; exec "${DOCKET_BIN:-docket}" "$@"', "docket", ...args], opts);

const base = (p) => (p ?? "").split("/").filter(Boolean).pop() ?? "";
const FINISHED = (t) => t.state === "done" || t.state === "cancelled";
const W = 150, H = 40, GX = 44, GY = 12; // node size and gaps

// The graph of one repo's tasks, from their `after` lists. Tasks with no link in
// or out are left out. Unless `all`, only chains with an unfinished task stay.
// Returns { nodes: [{ t, x, y }], edges: [[fromNode, toNode]], width, height }.
export function layout(tasks, all) {
  const byId = new Map(tasks.map((t) => [t.id, t]));
  const deps = (t) => (t.after ?? []).filter((id) => byId.has(id));
  const linked = new Set();
  for (const t of tasks) for (const d of deps(t)) { linked.add(t.id); linked.add(d); }
  // Chains = connected components over the linked tasks.
  const adj = new Map([...linked].map((id) => [id, new Set()]));
  for (const t of tasks) for (const d of deps(t)) { adj.get(t.id).add(d); adj.get(d).add(t.id); }
  const keep = new Set(), seen = new Set();
  for (const id of linked) {
    if (seen.has(id)) continue;
    const comp = [], stack = [id];
    seen.add(id);
    while (stack.length) { const n = stack.pop(); comp.push(n); for (const m of adj.get(n)) if (!seen.has(m)) { seen.add(m); stack.push(m); } }
    if (all || comp.some((n) => !FINISHED(byId.get(n)))) comp.forEach((n) => keep.add(n));
  }
  // Layer = longest path from a root. A cycle cannot be added, but never loop on one.
  const depth = new Map();
  const walk = (id, trail) => {
    if (depth.has(id)) return depth.get(id);
    if (trail.has(id)) return 0;
    trail.add(id);
    const d = Math.max(-1, ...deps(byId.get(id)).filter((x) => keep.has(x)).map((x) => walk(x, trail))) + 1;
    trail.delete(id);
    depth.set(id, d);
    return d;
  };
  const rows = [];
  const nodes = new Map();
  for (const t of tasks) {
    if (!keep.has(t.id)) continue;
    const col = walk(t.id, new Set());
    const row = (rows[col] = rows[col] ?? []);
    const n = { t, x: col * (W + GX), y: row.length * (H + GY) };
    row.push(n);
    nodes.set(t.id, n);
  }
  const edges = [];
  for (const [id, n] of nodes) for (const d of deps(n.t)) if (nodes.has(d)) edges.push([nodes.get(d), n]);
  return { nodes: [...nodes.values()], edges, width: rows.length * (W + GX) - GX, height: Math.max(0, ...rows.map((r) => r.length)) * (H + GY) - GY };
}

export default class DocketGraph extends View {
  init(_props, cx) {
    this.tasks = [];
    this.all = false;
    this.scope = "space"; // "space" | "all", like the Tasks panel
    if (checking()) return;
    this.refresh(cx);
    cx.timer.every(5000, (cx) => { if (window()?.visible !== false) this.refresh(cx); });
  }

  refresh(cx) {
    cx.spawn(async (cx) => {
      const where = [null, ...machines().filter((m) => m.name && m.layout === "ready").map((m) => m.name)];
      const lists = await Promise.all(where.map(async (on) => {
        try {
          const r = await docket(["ls", "--all", "--json"], { on, timeout: 10000 });
          return r.code === 0 ? JSON.parse(r.stdout).map((t) => ({ ...t, machine: on ?? "" })) : [];
        } catch { return []; }
      }));
      this.tasks = lists.flat();
      cx.notify();
    });
  }

  chip(id, label, on, click, t) {
    return div().id(id).px(10).py(4).rounded(7).cursor_pointer().text_size(12.5)
      .bg(on ? t.selected : t.surface).text_color(on ? t.foreground : t.muted)
      .hover((s) => s.bg(t.hover)).on_click(click).child(label);
  }

  color(t, x) {
    if (x.needs_you) return t.blocked;
    if (x.state === "ready") return t.ansi2;
    if (x.state === "running" || x.state === "review") return t.working;
    return x.state === "done" || x.state === "cancelled" ? t.dim : t.muted;
  }

  // The Tasks panel shows the task's detail (proof, changes, actions, conversation).
  open(x) {
    setShared("docket.open", { id: x.id, machine: x.machine });
    run("layout.select", { stack: "panel-body", child: "docket" });
  }

  // The focused space's project: the folder of its first terminal, else the space's own.
  projectDir() {
    const f = focused(), sp = f && spaces().find((s) => s.id === f.space);
    if (!sp) return null;
    const cwd = (x) => terminals().find((y) => y.address === x.terminal)?.cwd;
    for (const tab of sp.tabs ?? []) {
      const dir = panes().filter((x) => x.tab === tab.id).map(cwd).find(Boolean);
      if (dir) return { machine: sp.machine ?? "", dir };
    }
    return { machine: sp.machine ?? "", dir: sp.folder ?? "" };
  }

  repoGraph(repo, tasks, t) {
    const g = layout(tasks, this.all);
    if (!g.nodes.length) return null;
    const line = (x, y, w, h) => div().absolute().left(x).top(y).w(w).h(h).bg(t.border);
    const canvas = div().relative().w(g.width).h(g.height);
    for (const [a, b] of g.edges) {
      const x1 = a.x + W, y1 = a.y + H / 2, x2 = b.x, y2 = b.y + H / 2, mid = x1 + GX / 2;
      canvas.child(line(x1, y1, mid - x1, 1)).child(line(mid, Math.min(y1, y2), 1, Math.abs(y2 - y1) + 1)).child(line(mid, y2, x2 - mid, 1));
    }
    for (const n of g.nodes) {
      const x = n.t, c = this.color(t, x);
      canvas.child(v_flex().id(`dg-${x.machine}-${x.id}`).absolute().left(n.x).top(n.y).w(W).h(H).px(8).py(4).rounded(7).gap(1)
        .bg(t.raised).border_1().border_color(c).text_size(11.5)
        .cursor_pointer().hover((s) => s.bg(t.hover)).on_click(() => this.open(x))
        .child(div().truncate().text_color(c).child(`${x.id} · ${x.state}`))
        .child(div().truncate().text_color(x.state === "done" ? t.dim : t.foreground).child(x.title)));
    }
    return v_flex().gap(6).pb(14)
      .child(div().text_size(12).text_color(t.dim).child(repo))
      .child(div().id(`dg-scroll-${repo}`).overflow_x_scroll().child(canvas));
  }

  render() {
    const t = theme();
    const root = v_flex().id("docket-graph").size_full().bg(t.surface).text_color(t.foreground).text_size(13)
      .when(Boolean(props()?.overlay), (el) => el.w(560).h(680));
    const repos = new Map(), here = this.scope === "space" ? this.projectDir() : null;
    for (const x of this.tasks) {
      if (here && (!here.dir || x.machine !== here.machine || !(here.dir === x.repo || here.dir.startsWith(x.repo + "/")))) continue; const k = `${x.machine}:${x.repo}`; if (!repos.has(k)) repos.set(k, []); repos.get(k).push(x); }
    const sections = [...repos].map(([k, ts]) => this.repoGraph(ts[0].machine ? `${base(ts[0].repo)} · ${ts[0].machine}` : base(ts[0].repo), ts, t)).filter(Boolean);
    return root
      .child(h_flex().px(12).pt(12).pb(8).gap(8).items_center().border_b_1().border_color(t.border)
        .child(div().flex_1().text_size(15).font_semibold().child("Graph"))
        .child(this.chip("dg-space", "This space", this.scope === "space", (_e, cx) => { this.scope = "space"; cx.notify(); }, t))
        .child(this.chip("dg-spaces", "All spaces", this.scope === "all", (_e, cx) => { this.scope = "all"; cx.notify(); }, t))
        .child(div().id("dg-all").px(8).py(3).rounded(6).cursor_pointer().text_size(12).text_color(this.all ? t.foreground : t.muted)
          .hover((s) => s.bg(t.hover)).on_click((_e, cx) => { this.all = !this.all; cx.notify(); })
          .child(this.all ? "All chains" : "Active chains")))
      .child(v_flex().id("dg-list").flex_1().min_h(0).overflow_y_scrollbar().p(12)
        .when(!sections.length, (el) => el.child(div().text_color(t.dim).child(this.all ? "No task has an --after link yet." : (this.scope === "space" ? "No active chain in this space: link tasks with docket add --after ID." : "No active chain: link tasks with docket add --after ID."))))
        .children(sections));
  }
}
