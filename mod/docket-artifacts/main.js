// Docket proofs: every task's proof, newest first, rendered as Markdown.
// Reads through the docket CLI on each machine; keeps no state of its own.
import { View, div } from "gpui-kit";
import { v_flex, h_flex, InputState, Input, TextView } from "gpui-base";
import { exec, theme, machines, readTextFile, checking, window, props } from "herdr";

// The app and non-interactive ssh run with a bare PATH: look for docket where it is installed.
const docket = (args, opts) => exec("/bin/sh", ["-c", 'PATH="$HOME/bin:$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; exec docket "$@"', "docket", ...args], opts);

const base = (p) => (p ?? "").split("/").filter(Boolean).pop() ?? "";

export default class DocketProofs extends View {
  init(_props, cx) {
    this.tasks = [];
    this.open = null; // `${machine}:${id}`
    this.text = {};   // proof key → Markdown
    this.filter = InputState.new({ placeholder: "Filter proofs" });
    this.filter.on("change", (_e, cx) => cx.notify());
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
      this.tasks = lists.flat().filter((t) => t.proof).sort((a, b) => (b.updated > a.updated ? 1 : -1));
      const open = this.current();
      if (open) this.load(open, cx);
      cx.notify();
    });
  }

  key(t) { return `${t.machine}:${t.proof}@${t.updated}`; }
  current() { return this.tasks.find((t) => `${t.machine}:${t.id}` === this.open); }

  load(t, cx) {
    const k = this.key(t);
    if (k in this.text) return;
    this.text[k] = null;
    cx.spawn(async (cx) => {
      this.text[k] = (await readTextFile(t.proof, { on: t.machine || null }).catch(() => null)) ?? "_The proof file is gone._";
      cx.notify();
    });
  }

  render(cx) {
    const t = theme();
    const root = v_flex().id("docket-proofs").size_full().bg(t.surface).text_color(t.foreground).text_size(13)
      .when(Boolean(props()?.overlay), (el) => el.w(560).h(680));
    const open = this.current();
    if (open) return root.child(this.proof(open, t));
    const q = this.filter.value().trim().toLowerCase();
    const shown = this.tasks.filter((x) => !q || `${x.id} ${x.title}`.toLowerCase().includes(q));
    return root
      .child(v_flex().px(12).pt(12).pb(8).gap(8).border_b_1().border_color(t.border)
        .child(div().text_size(15).font_semibold().child("Proofs"))
        .child(Input.new(this.filter).h(30).px(9).rounded(8).border_1().border_color(t.input).bg(t.background).text_size(12.5)))
      .child(v_flex().id("dp-list").flex_1().min_h(0).overflow_y_scrollbar().px(6).py(6)
        .when(!shown.length, (el) => el.child(div().p(16).text_color(t.dim).child("No proofs yet: a worker writes one when it says it's ready.")))
        .children(shown.map((x) => h_flex().id(`dp-${x.machine}-${x.id}`).px(8).py(7).gap(10).rounded(8).cursor_pointer()
          .hover((s) => s.bg(t.hover))
          .on_click((_e, cx) => { this.open = `${x.machine}:${x.id}`; this.load(x, cx); cx.notify(); })
          .child(v_flex().flex_1().min_w(0).gap(2)
            .child(div().truncate().child(x.title))
            .child(div().truncate().text_size(11.5).text_color(t.dim)
              .child([x.id, x.state, base(x.repo), x.machine, x.updated.slice(0, 16).replace("T", " ")].filter(Boolean).join(" · ")))))));
  }

  proof(x, t) {
    return v_flex().id("dp-proof").flex_1().min_h(0).overflow_y_scrollbar().px(14).pb(16)
      .child(h_flex().id("dp-back").pt(12).pb(6).cursor_pointer().text_color(t.muted)
        .on_click((_e, cx) => { this.open = null; cx.notify(); }).child("‹ Proofs"))
      .child(div().text_size(15).font_semibold().child(x.title))
      .child(div().pt(2).pb(10).text_size(11.5).text_color(t.dim).child([x.id, x.state, base(x.repo), x.machine].filter(Boolean).join(" · ")))
      .when(Boolean(x.pr), (el) => el.child(div().id("dp-pr").pb(10).text_color(t.accent).cursor_pointer()
        .on_click(() => exec("open", [x.pr]).catch(() => {})).child(`Pull request ↗`)))
      .child(div().p(12).rounded(8).bg(t.background)
        .child(TextView.markdown(`dp-md-${x.machine}-${x.id}`, this.text[this.key(x)] ?? "Loading…").selectable(true)));
  }
}
