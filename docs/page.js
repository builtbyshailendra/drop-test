"use strict";
const $ = (id) => document.getElementById(id);
const settings = $("settings"), label = $("label"), chart = $("chart"), pen = chart.getContext("2d");
const number = (n) => n.toLocaleString("en-US");
const css = getComputedStyle(document.documentElement);
const ink = Object.fromEntries(["ink", "soft", "line", "sent", "late", "works", "drop", "hole", "wait"].map((c) => [c, css.getPropertyValue("--" + c).trim()]));
const still = matchMedia("(prefers-reduced-motion: reduce)");
const PLAY = 3600; // milliseconds for a whole rollout, however long it took
const GRAVITY = 2600; // pixels per second, per second

// ---- The settings. A combination is called by four digits: strategy, probe, wait, stop.

const chosen = () => $("strategy").value + ($("probe").checked ? $("path").value : 0) + ($("wait").checked ? 1 : 0) + settings.elements.stop.value;

function choose(name) {
  $("strategy").value = name[0];
  $("probe").checked = name[1] !== "0";
  if (name[1] !== "0") $("path").value = name[1];
  $("wait").checked = name[2] === "1";
  settings.elements.stop.value = name[3];
  show(name);
}

settings.addEventListener("change", (e) => {
  if (e.target.id === "path") $("probe").checked = true;
  show(chosen());
  history.replaceState(null, "", "#" + chosen());
});
settings.addEventListener("submit", (e) => e.preventDefault());
$("again").addEventListener("click", () => {
  chart.parentElement.scrollIntoView({ block: "nearest", behavior: still.matches ? "auto" : "smooth" });
  play();
});

// ---- One recorded rollout.

let rollout, boxes = [], size, began = null, played = false;

function show(name) {
  rollout = ROLLOUTS[name];
  $("probe-part").classList.toggle("off", !$("probe").checked);
  $("wait-part").classList.toggle("off", !$("wait").checked);
  for (const b of $("results").querySelectorAll("button")) b.setAttribute("aria-pressed", b.value === name);
  const n = rollout.lost.length, [waited, longest] = rollout.waited;
  $("of").textContent = `of ${number(rollout.all)} requests dropped`;
  $("says").textContent = `${number(n)} of ${number(rollout.all)} requests were dropped.`;
  const item = (count, says, more, kind = "") => {
    const li = document.createElement("li"), b = document.createElement("b"), p = document.createElement("span");
    li.className = kind;
    const tied = (t) => t.replace(/(\d) s\b/g, "$1\u00a0s"); // a number stays with its unit
    b.textContent = count;
    p.append(tied(says), ...more.map((t) => Object.assign(document.createElement("small"), { textContent: tied(t) })));
    li.append(b, p);
    return li;
  };
  const reasons = rollout.why.map(([count, says, more]) => item(number(count), says, more));
  if (waited) reasons.splice(1, 0, item(number(waited), `more got an answer, but had to wait for it for up to ${longest.toFixed(1)} s.`, [], "waits"));
  $("why").replaceChildren(...reasons,
    ...(n ? rollout.also.map((says) => item("", "", [says])) : [item("", waited ? "Nothing was dropped." : "Every request got its answer.", rollout.also)]));
  $("waiting").hidden = !waited;
  measure();
  play();
}

// measure works out where everything goes, and where each dropped request will land.
function measure() {
  const wide = chart.clientWidth, small = wide < 520;
  const s = size = { wide, small, left: small ? 50 : 66, right: wide - 4, top: 24, lane: small ? 30 : 37, box: small ? 4 : 7 };
  s.queue = rollout.waited[0] ? s.lane : 0; // a row for the requests that wait, above the pods
  s.pods = s.top + s.queue;
  s.floor = s.pods + s.lane * rollout.pods.length + (small ? 62 : 84);
  s.high = s.floor + 24;
  s.at = (t) => s.left + (t - rollout.from) / (rollout.to - rollout.from) * (s.right - s.left);
  const ratio = devicePixelRatio || 1;
  chart.width = Math.round(wide * ratio);
  chart.height = Math.round(s.high * ratio);
  chart.style.height = s.high + "px";
  pen.setTransform(ratio, 0, 0, ratio, 0, 0);

  const columns = new Array(Math.floor((s.right - s.left) / s.box)).fill(0);
  boxes = rollout.lost.map(([t, pod], i) => {
    const x = s.at(Math.min(t, rollout.to));
    let c = Math.max(0, Math.min(columns.length - 1, Math.floor((x - s.left) / s.box)));
    for (;;) { // it rolls down to a neighbour that is two lower
      const sides = [c - 1, c + 1].filter((d) => d >= 0 && d < columns.length && columns[d] < columns[c] - 1);
      if (!sides.length) break;
      c = sides.length > 1 && (columns[sides[1]] < columns[sides[0]] || columns[sides[1]] === columns[sides[0]] && i % 2) ? sides[1] : sides[0];
    }
    columns[c]++;
    return { pod, when: (Math.min(t, rollout.to) - rollout.from) / (rollout.to - rollout.from) * PLAY, x, y: pod < 0 ? s.top : s.pods + s.lane * pod + 12,
      toX: s.left + c * s.box, toY: s.floor - columns[c] * s.box };
  });
}

function play() {
  $("stamp").hidden = true;
  label.classList.remove("none");
  if (still.matches || !played) {
    began = null;
    frame(Infinity);
    return;
  }
  const first = began === null;
  began = performance.now();
  if (first) requestAnimationFrame(tick);
}

function tick(time) {
  if (began === null) return;
  const e = time - began;
  const end = Math.max(PLAY, ...boxes.slice(-60).map((b) => b.when + 700));
  if (e >= end) {
    began = null;
    frame(Infinity);
    return;
  }
  frame(Math.max(0, e));
  requestAnimationFrame(tick);
}

// frame draws everything as it is after so many milliseconds.
function frame(e) {
  const s = size, r = rollout, now = Math.min(r.to, r.from + e / PLAY * (r.to - r.from)), done = e === Infinity;
  const bar = (from, to, y, high, color) => {
    if (from >= now) return;
    pen.fillStyle = color;
    pen.fillRect(s.at(from), y, Math.max(1, s.at(Math.min(to, now)) - s.at(from)), high);
  };
  pen.clearRect(0, 0, s.wide, s.high);
  pen.textBaseline = "alphabetic";
  const text = (t, x, y, color, align = "left", weight = 400) => {
    pen.font = `${weight} ${s.small ? 12.5 : 14}px Barlow, sans-serif`;
    pen.fillStyle = color;
    pen.textAlign = align;
    pen.fillText(t, x, y);
  };

  // The moment of the change.
  pen.strokeStyle = ink.soft;
  pen.lineWidth = 1;
  pen.setLineDash([3, 3]);
  pen.beginPath();
  pen.moveTo(s.at(0), 16);
  pen.lineTo(s.at(0), s.floor);
  pen.stroke();
  pen.setLineDash([]);
  text("new version", s.at(0) + 5, 14, ink.soft);

  // How many are waiting at each moment.
  const [waited, , queue] = r.waited;
  if (waited) {
    const most = Math.max(...queue), high = s.queue - 10;
    pen.fillStyle = ink.wait;
    queue.forEach((n, i) => {
      const from = r.from + i * 10;
      if (n && from < now) pen.fillRect(s.at(from), s.top + high - n / most * high, s.at(Math.min(from + 10, now)) - s.at(from) + 0.3, n / most * high);
    });
    text("wait", 0, s.top + 20, ink.ink);
  }

  const dropped = boxes.filter((b) => b.when <= e);
  let olds = 0, news = 0;
  r.pods.forEach((p, i) => {
    const y = s.pods + s.lane * i;
    for (const [a, b] of holes(p)) bar(a, b, y, s.lane - 6, ink.hole);
    for (const [a, b] of p.sent) bar(a, b, y + 3, 8, ink.sent);
    const last = p.sent.length ? p.sent.at(-1)[1] : 0;
    if (p.late !== null && p.late > last) bar(last, p.late, y + 3, 8, ink.late);
    for (const [a, b] of p.works) bar(a, b, y + 14, 8, ink.works);
    text(p.old ? `old ${++olds}` : `new ${++news}`, 0, y + 13, ink.ink);
    const n = dropped.filter((b) => b.pod === i).length;
    if (n) text(n, 0, y + 27, ink.drop, "left", 600);
  });

  // The dropped requests, on their way down or on the pile.
  pen.fillStyle = ink.drop;
  for (const b of dropped) {
    const t = (e - b.when) / 1000, fall = b.toY - b.y, y = done ? b.toY : Math.min(b.toY, b.y + GRAVITY / 2 * t * t);
    const x = b.x + (b.toX - b.x) * (fall > 0 ? (y - b.y) / fall : 1);
    pen.fillRect(x, y, s.box - 1, s.box - 1);
  }

  // The floor, and the time.
  pen.fillStyle = ink.ink;
  pen.fillRect(s.left, s.floor, s.right - s.left, 2);
  let step = 100;
  while ((r.to - r.from) / step > (s.small ? 6 : 10)) step *= 2;
  for (let t = 0; t <= r.to; t += step) text(`${t / 100} s`, s.at(t), s.floor + 18, ink.soft, t + step > r.to && s.at(t) > s.right - 14 ? "right" : "center");
  if (!done && now < r.to) pen.fillRect(s.at(now), 16, 1.5, s.floor - 16);

  $("dropped").textContent = number(dropped.length);
  if (done) {
    label.classList.toggle("none", !r.lost.length);
    $("stamp").hidden = r.lost.length > 0;
  }
}

// holes are the times in which a pod gets requests and doesn't answer.
function holes(p) {
  const list = [];
  const sent = p.sent.map((x) => [...x]);
  if (p.late !== null && sent.length) sent.at(-1)[1] = Math.max(sent.at(-1)[1], p.late);
  for (let [a, b] of sent) {
    for (const [c, d] of p.works) {
      if (d <= a || c >= b) continue;
      if (c > a) list.push([a, c]);
      a = Math.max(a, d);
    }
    if (b > a) list.push([a, b]);
  }
  return list.filter(([a, b]) => b - a > 5);
}

// ---- All results.

const cell = (tag, text, more = {}) => Object.assign(document.createElement(tag), { textContent: text }, more);
const row = (...cells) => { const tr = document.createElement("tr"); tr.append(...cells); return tr; };
const head = document.createElement("thead"), body = document.createElement("tbody");
head.append(row(cell("td", "", { className: "corner" }), cell("th", "RollingUpdate", { colSpan: 2, scope: "colgroup" }), cell("th", "Recreate", { colSpan: 2, scope: "colgroup" })),
  row(cell("th", "The probe, and the program", { scope: "col" }), ...["no wait", "waits 5\u00a0s", "no wait", "waits 5\u00a0s"].map((t) => cell("th", t, { scope: "col" }))));
["no probe", "asks for /alive", "asks for /"].forEach((probe, p) => ["ends at once", "finishes first"].forEach((stop, d) => {
  body.append(row(cell("th", `${probe}, ${stop}`, { scope: "row" }), ...["00", "01", "10", "11"].map((x) => {
    const name = x[0] + p + x[1] + d, r = ROLLOUTS[name];
    const td = document.createElement("td");
    if (!r) return td;
    td.className = r.lost.length ? "" : "zero";
    const b = cell("button", number(r.lost.length), { type: "button", value: name, title: `of ${number(r.all)}` });
    b.addEventListener("click", () => {
      choose(name);
      history.replaceState(null, "", "#" + name);
      label.scrollIntoView({ block: "nearest", behavior: still.matches ? "auto" : "smooth" });
    });
    if (r.waited[0]) b.append(cell("small", `${number(r.waited[0])} wait`));
    td.append(b);
    return td;
  })));
}));
$("results").append(head, body);

// ---- Start.

$("version").textContent = KUBERNETES.match(/\d+\.\d+/)[0];
const wanted = location.hash.slice(1);
choose(wanted in ROLLOUTS ? wanted : "0000");
document.fonts.ready.then(() => { if (began === null) frame(Infinity); });
new ResizeObserver(() => { if (size.wide !== chart.clientWidth) { measure(); if (began === null) frame(Infinity); } }).observe(chart);
new IntersectionObserver((seen, me) => {
  if (!seen.some((x) => x.isIntersecting)) return;
  me.disconnect();
  played = true;
  play();
}, { threshold: 0.35 }).observe(chart);
