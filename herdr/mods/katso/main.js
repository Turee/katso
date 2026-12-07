// What katso is watching, across every terminal. katso labels the hc terminal it runs in with
// one key per watched thing (katso.pr.acme/api#12, katso.issue.…, katso.commit.acme/api@3f2c1ab,
// katso.notifications.all | .acme/api), the value {"watchers":[{pid, since, user, host?, events?}]}.
// The label goes when the last katso watching it exits, so terminals() is the whole truth: no polling.
import { View, div } from "gpui-kit";
import { h_flex, v_flex, ScrollHandle } from "gpui-base";
import { theme, run, terminals, agents, panes, nextCommand, window, props, focused, settings } from "herdr";

const GROUPS = [
  { type: "pr", title: "Pull requests" },
  { type: "issue", title: "Issues" },
  { type: "commit", title: "Commits" },
  { type: "notifications", title: "Notifications" },
];
const KEY = /^katso\.(pr|issue|commit|notifications)\.(.+)$/;

/** "3 min", "2 h 5 min", "4 d 3 h": how long since an ISO time. */
function age(ms) {
  if (!Number.isFinite(ms)) return "";
  const m = Math.max(0, Math.floor((Date.now() - ms) / 60_000));
  if (m < 1) return "just now";
  if (m < 60) return `${m} min`;
  const h = Math.floor(m / 60);
  if (h < 24) return m % 60 ? `${h} h ${m % 60} min` : `${h} h`;
  const d = Math.floor(h / 24);
  return h % 24 ? `${d} d ${h % 24} h` : `${d} d`;
}

/** The item's page on GitHub (or the host it lives on). */
function url(type, ref, host) {
  const base = `https://${host || "github.com"}`;
  let m;
  if (type === "pr" && (m = /^(.+?)#(\d+)$/.exec(ref))) return `${base}/${m[1]}/pull/${m[2]}`;
  if (type === "issue" && (m = /^(.+?)#(\d+)$/.exec(ref))) return `${base}/${m[1]}/issues/${m[2]}`;
  if (type === "commit" && (m = /^(.+?)@([0-9a-fA-F]+)$/.exec(ref))) return `${base}/${m[1]}/commit/${m[2]}`;
  if (type === "notifications") return ref === "all" ? `${base}/notifications` : `${base}/notifications?query=${encodeURIComponent(`repo:${ref}`)}`;
  return null;
}

function parse(value) {
  try {
    const v = JSON.parse(value);
    return Array.isArray(v?.watchers) ? v.watchers : [];
  } catch {
    return [];
  }
}

/** What to call a terminal: its agent's pane name or title, else its name, its `where`, its title. */
function who(t, agent) {
  return agent?.pane_name || t.name || agent?.title || t.where || t.title || t.address;
}

export default class Katso extends View {
  init(_props, cx) {
    // scope "thread": only the watches of the thread you are in (the focused terminal and its
    // helpers; while this pane itself has the keyboard, the last terminal that had it). Else all.
    // The header's toggle wins over the prop, and is remembered (localStorage is per mod and props).
    const saved = localStorage.getItem("scope");
    this.thread = (saved ?? props()?.scope) === "thread";
    this.followed = null;
    this.width = 0;
    this.handle = cx.focus_handle();
    this.scroll = ScrollHandle.new();
    this.sel = null; // selected item key
    this.rows = [];
    // The "watched for" times move on their own; nothing else needs a timer.
    cx.timer.every(30_000, (cx) => {
      if (this.rows.length && window()?.visible !== false) cx.notify();
    });
    cx.spawn(async (cx) => {
      for (;;) {
        const c = await nextCommand();
        if (c === "focus") this.handle.focus();
        // keys.json: "katso.toggle", "katso.all", "katso.active".
        else if (c === "toggle") this.setScope(!this.thread);
        else if (c === "all" || c === "active") this.setScope(c === "active");
        cx.notify();
      }
    });
  }

  /** Every watched thing, one entry per item, with each terminal waiting on it. */
  collect() {
    const byAddress = new Map(agents().map((a) => [a.address, a]));
    const items = new Map();
    const all = terminals();
    const only = this.thread ? this.threadOf(all, this.following()) : null;
    for (const t of all) {
      if (only && !only.has(t.address)) continue;
      for (const [key, value] of Object.entries(t.labels ?? {})) {
        const m = KEY.exec(key);
        if (!m) continue;
        const watchers = parse(value);
        let item = items.get(key);
        if (!item) items.set(key, (item = { key, type: m[1], ref: m[2], waits: [], host: null, events: new Set(), since: Infinity, count: 0 }));
        const since = Math.min(...watchers.map((w) => Date.parse(w.since)).filter(Number.isFinite), Infinity);
        for (const w of watchers) {
          if (w.host && !item.host) item.host = w.host;
          if (w.events) item.events.add(w.events);
        }
        item.count += watchers.length || 1;
        item.since = Math.min(item.since, since);
        const agent = byAddress.get(t.address);
        item.waits.push({ address: t.address, name: who(t, agent), live: t.state === "live", status: agent?.status ?? null, users: [...new Set(watchers.map((w) => w.user).filter(Boolean))] });
      }
    }
    const list = [...items.values()];
    list.sort((a, b) => a.since - b.since || a.ref.localeCompare(b.ref));
    return list;
  }

  /** The thread this copy follows: the focused terminal, kept while focus is on a mod. */
  following() {
    const f = focused();
    if (f?.terminal) this.followed = f.terminal;
    return this.followed;
  }

  /** A thread: its terminal and every helper started under it (hc run records the parent). */
  threadOf(all, address) {
    const set = new Set(address ? [address] : []);
    for (let grew = true; grew; ) {
      grew = false;
      for (const t of all) if (t.parent && set.has(t.parent) && !set.has(t.address)) (set.add(t.address), (grew = true));
    }
    return set;
  }

  /** The terminal comes to the front: an agent through agent.focus, a pane by its terminal, else a peek. */
  goTo(address) {
    if (agents().some((a) => a.address === address)) run("agent.focus", { terminal: address });
    else if (panes().some((p) => p.terminal === address)) run("pane.focus", { terminal: address });
    else run("terminal.peek", { terminal: address });
  }

  open(cx, item) {
    const link = url(item.type, item.ref, item.host);
    if (link) cx.open_url(link);
  }

  key(e, cx) {
    const m = e.modifiers ?? {};
    if (m.platform || m.control || m.alt) return;
    const at = Math.max(0, this.rows.findIndex((r) => r.key === this.sel));
    const cur = this.rows[at];
    const k = e.key;
    if ((k === "j" || k === "down") && this.rows.length) this.pick(this.rows[Math.min(this.rows.length - 1, at + 1)]);
    else if ((k === "k" || k === "up") && this.rows.length) this.pick(this.rows[Math.max(0, at - 1)]);
    else if (k === "enter" && cur) this.goTo(cur.waits[0].address);
    else if (k === "o" && cur) this.open(cx, cur);
    else if (k === "a") this.setScope(!this.thread);
    else return;
    cx.stop_propagation();
    cx.notify();
  }

  setScope(thread) {
    this.thread = thread;
    this.sel = null;
    try {
      localStorage.setItem("scope", thread ? "thread" : "all");
    } catch {}
  }

  /** All threads | Active terminal: a two-part switch. */
  scopeSwitch(t) {
    const part = (id, label, on, tip) =>
      div()
        .id(`scope-${id}`)
        .px(8)
        .h(22)
        .flex()
        .items_center()
        .rounded(5)
        .cursor_pointer()
        .text_size(11.5)
        .bg(on ? t.selected : "#00000000")
        .text_color(on ? t.foreground : t.muted)
        .hover((s) => s.text_color(t.foreground))
        .tooltip(tip)
        .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
        .on_click((_e, cx) => (this.setScope(id === "thread"), cx.stop_propagation(), cx.notify()))
        .child(label);
    return h_flex()
      .flex_none()
      .p(2)
      .gap(2)
      .rounded(7)
      .bg(t.raised)
      .child(part("all", "All threads", !this.thread, "Every terminal's watches (A)"))
      .child(part("thread", "Active terminal", this.thread, "The focused terminal and its helpers (A)"));
  }

  pick(item) {
    this.sel = item.key;
    const i = this.index.get(item.key);
    if (i !== undefined) this.scroll.scroll_to_item(i);
  }

  pill(text, t, color = t.muted) {
    return div().px(5).py(1).rounded(4).flex_none().bg(t.raised).text_size(10.5).text_color(color).child(text);
  }

  waiter(item, w, n, t) {
    const color = w.status === "blocked" ? t.blocked : w.status === "working" ? t.working : w.status === "done" ? t.done : t.muted;
    return h_flex()
      .id(`w-${item.key}-${n}`)
      .gap(5)
      .items_center()
      .min_w(0)
      .max_w(320)
      .px(4)
      .rounded(4)
      .cursor_pointer()
      .text_size(11.5)
      .text_color(w.live ? t.foreground : t.dim)
      .hover((s) => s.bg(t.hover))
      .tooltip(`Go to ${w.address}${w.users.length ? ` · as ${w.users.join(", ")}` : ""}${w.live ? "" : " · not live"}`)
      .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
      .on_click((_e, cx) => (this.goTo(w.address), cx.stop_propagation(), cx.notify()))
      .child(div().size(6).flex_none().rounded(3).bg(w.status ? color : t.border))
      .child(div().min_w(0).truncate().child(w.name))
      .child(div().flex_none().text_size(10.5).text_color(t.dim).child(w.address));
  }

  row(item, t) {
    const selected = this.sel === item.key;
    const link = url(item.type, item.ref, item.host);
    return h_flex()
      .id(`row-${item.key}`)
      .flex_none()
      .gap(10)
      .items_center()
      .px(10)
      .py(6)
      .rounded(7)
      .border_1()
      .border_color(selected ? t.accent : "#00000000")
      .cursor_pointer()
      .hover((s) => s.bg(t.hover))
      .on_click((_e, cx) => {
        this.sel = item.key;
        this.handle.focus();
        this.goTo(item.waits[0].address);
        cx.notify();
      })
      .child(
        v_flex()
          .flex_1()
          .min_w(0)
          .gap(3)
          .child(
            h_flex()
              .gap(6)
              .items_center()
              .min_w(0)
              .child(div().min_w(0).truncate().text_size(13).font_semibold().text_color(t.foreground).child(item.type === "notifications" && item.ref === "all" ? "All notifications" : item.ref))
              .when(!!item.host, (el) => el.child(this.pill(item.host, t)))
              .when(item.events.size > 0, (el) => el.child(this.pill(`events: ${[...item.events].join(" | ")}`, t, t.accent)))
              .when(item.count > 1, (el) => el.child(this.pill(`×${item.count}`, t, t.foreground).tooltip(`${item.count} katso processes watch this`))),
          )
          .child(h_flex().gap(4).flex_wrap().items_center().children(item.waits.map((w, n) => this.waiter(item, w, n, t)))),
      )
      .child(div().flex_none().text_size(11.5).text_color(t.muted).tooltip(Number.isFinite(item.since) ? `Watched since ${new Date(item.since).toLocaleString()}` : "Start unknown").child(age(item.since)))
      .when(!!link, (el) =>
        el.child(
          div()
            .id(`open-${item.key}`)
            .flex_none()
            .px(6)
            .py(2)
            .rounded(5)
            .text_size(12)
            .text_color(t.muted)
            .hover((s) => s.bg(t.raised).text_color(t.accent))
            .tooltip(`Open ${link} (O)`)
            .on_mouse_down("left", (_e, cx) => cx.stop_propagation())
            .on_click((_e, cx) => (cx.open_url(link), cx.stop_propagation()))
            .child("↗"),
        ),
      );
  }

  render() {
    const t = theme();
    this.rows = [];
    this.index = new Map();
    const items = this.collect();
    const list = [];
    for (const g of GROUPS) {
      const rows = items.filter((i) => i.type === g.type);
      if (!rows.length) continue;
      list.push(div().flex_none().pt(list.length ? 10 : 2).pb(2).px(10).text_size(10.5).font_semibold().text_color(t.dim).child(`${g.title.toUpperCase()} · ${rows.length}`));
      for (const r of rows) {
        this.index.set(r.key, list.length);
        this.rows.push(r);
        list.push(this.row(r, t));
      }
    }
    if (this.sel && !this.rows.some((r) => r.key === this.sel)) this.sel = null;
    if (!list.length)
      list.push(
        v_flex()
          .p(16)
          .gap(6)
          .child(div().text_size(13).text_color(t.muted).child(this.thread ? "katso watches nothing in the active terminal." : "katso is watching nothing right now."))
          .child(div().text_size(11.5).text_color(t.dim).whitespace_normal().child("Run katso inside a Herdr terminal (katso wait acme/api#12) and what it waits on shows here, with the terminal waiting on it.")),
      );
    const total = this.rows.length;
    return v_flex()
      .id("root")
      .on_size_change((size, cx) => {
        this.width = size.width / (Number(settings().zoom) || 1);
        cx.notify();
      })
      .size_full()
      .bg(t.background)
      .text_color(t.foreground)
      .track_focus(this.handle)
      .on_key_down((e, cx) => this.key(e, cx))
      .child(
        h_flex()
          .flex_none()
          .h(34)
          .px(12)
          .gap(8)
          .items_center()
          .border_b(1)
          .border_color(t.border)
          .child(div().text_size(13).font_semibold().child("Katso"))
          .child(this.scopeSwitch(t))
          .when(this.thread, (el) => el.child(this.pill(this.followed ?? "none", t)))
          .child(div().flex_1().min_w(0))
          .when(this.width > 520, (el) => el.child(div().flex_none().text_size(10.5).text_color(t.dim).child("↵ go to · O open · A all/active · J/K move")))
          .when(total > 0, (el) => el.child(div().flex_none().text_size(11.5).text_color(t.dim).tooltip(`watching ${total} ${total === 1 ? "thing" : "things"}`).child(String(total)))),
      )
      .child(v_flex().id("list").flex_1().min_h(0).p(6).gap(2).overflow_y_scrollbar().track_scroll(this.scroll).children(list));
  }
}
