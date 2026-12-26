/* The lifecycle dial: a ring of stations with a model wheel for the selected
 * one, drawn on a canvas. LifecycleDial.tsx owns the elements and the
 * controls; this module owns the state of a run and every mark.
 *
 * One grammar at both scales. A happy path stays on the track: round token,
 * ink trail, a target ring that fills. A counterexample leaves the track at
 * the step that leaves the protocol: diamond token, the focal hue, a cross.
 * Colour is never the only carrier. */
export function createLifecycleDial(opt) {
  var dial = opt.canvas,
    strip = opt.slider,
    box = dial.parentNode,
    SPECS = opt.models,
    LAY = opt.layout,
    RM = !!opt.reduceMotion,
    MONO = opt.fonts.code,
    SANS = opt.fonts.body;
  var onChange = opt.onChange || function () {},
    win = dial.ownerDocument.defaultView || window;
  var T = {},
    TN = [
      "bg",
      "panel",
      "ink",
      "ink2",
      "ctx",
      "line",
      "faint",
      "con",
      "rev",
      "sub",
      "focal",
    ];
  var PI = Math.PI,
    cos = Math.cos,
    sin = Math.sin;
  function clamp(v, a, b) {
    return Math.max(a, Math.min(b, v));
  }
  function ease(f) {
    return f * f * (3 - 2 * f);
  }
  function lerp(a, b, f) {
    return a + (b - a) * f;
  }
  function DPR() {
    return Math.min(2, win.devicePixelRatio || 1);
  }
  /* ---------- model ---------- */
  var byId = {};
  SPECS.forEach(function (s) {
    byId[s.id] = s;
  });
  function mk(x) {
    return x.slice(-1) === "?"
      ? { id: x.slice(0, -1), un: 1, g: "un" }
      : { id: x, g: byId[x].g, spec: byId[x] };
  }
  var JOUR = LAY.stations.map(mk),
    GROUND = LAY.infra.map(mk),
    PACKS = LAY.packs.map(mk),
    NS = JOUR.length;
  var INNER = GROUND.concat(PACKS),
    ALL = JOUR.concat(INNER),
    NODE = {};
  ALL.forEach(function (n) {
    NODE[n.id] = n;
  });
  var ON = LAY.standsOn,
    HP = LAY.place,
    LD = LAY.labelSide,
    HS = LAY.shortName,
    SN = LAY.ringName,
    HM = LAY.mediumName;
  function rel(id) {
    var down = {},
      up = {};
    if (!id) return { down: down, up: up };
    (function d(x) {
      (ON[x] || []).forEach(function (y) {
        if (!down[y]) {
          down[y] = 1;
          d(y);
        }
      });
    })(id);
    (function u(x) {
      for (var k in ON)
        if (ON[k].indexOf(x) >= 0 && !up[k]) {
          up[k] = 1;
          u(k);
        }
    })(id);
    return { down: down, up: up };
  }
  /* ---------- state ---------- */
  var S = {
    sel: null,
    zsel: null,
    zoom: 0,
    zt: 0,
    fx: 1,
    mode: "happy",
    cmp: false,
    wi: 0,
    bi: 0,
    pos: 0,
    playing: false,
    sys: 0,
    sysOn: false,
    ticks: true,
    hover: null,
  };
  var dragging = false;
  function isCmp() {
    return S.mode === "bug" && S.cmp;
  }
  var dirty = true,
    vis = true,
    hits = [],
    G = { w: 0, h: 0, d: 1, sw: 0, sh: 0 };
  function run() {
    var n = NODE[S.sel];
    if (!n || n.un) return null;
    var sp = n.spec,
      t;
    if (S.mode === "bug") {
      if (S.cmp) return null;
      t = sp.T[S.bi];
      return t
        ? {
            kind: "bad",
            t: t,
            N: t.steps.length - 1,
            div: t.div,
            dr: t.dr,
            pos: S.pos,
          }
        : null;
    }
    if (S.mode === "happy") {
      t = sp.W[S.wi];
      return t ? { kind: "ok", t: t, N: t.steps.length - 1, pos: S.pos } : null;
    }
    return null;
  }
  function stepOf() {
    var q = run();
    return q
      ? clamp(dragging ? Math.round(S.pos) : Math.floor(S.pos + 1e-6), 0, q.N)
      : 0;
  }
  function prefix(w, t) {
    var p = 0;
    while (
      p + 1 < w.steps.length &&
      p + 1 < t.steps.length &&
      w.steps[p + 1].a === t.steps[p + 1].a
    )
      p++;
    return p;
  }
  /* ---------- canvas helpers ---------- */
  function theme() {
    TN.forEach(function (n) {
      T[n] = opt.tone(n);
    });
    dirty = true;
  }
  function F(px, wt) {
    return (wt || 400) + " " + px + "px " + MONO;
  }
  function txt(c, t, x, y, o) {
    o = o || {};
    c.font = o.sans
      ? (o.wt || 400) + " " + (o.px || 12) + "px " + SANS
      : F(o.px || 11, o.wt);
    c.textAlign = o.al || "left";
    c.textBaseline = "alphabetic";
    if (o.halo) {
      c.lineJoin = "round";
      c.lineWidth = 3.5;
      c.strokeStyle = T.panel;
      c.strokeText(String(t), x, y);
    }
    c.fillStyle = o.col || T.ink2;
    c.fillText(String(t), x, y);
  }
  /* text that follows the ring. Upper labels read clockwise, lower ones the other way, so none is upside down. */
  function arcText(c, str, cx, cy, r, am, px, wt, col) {
    c.font = F(px, wt);
    c.textAlign = "center";
    c.textBaseline = "middle";
    c.fillStyle = col;
    var dir = sin(am) > 0.3 ? -1 : 1,
      W = c.measureText(str).width,
      a = am - (dir * W) / 2 / r,
      i,
      cw;
    for (i = 0; i < str.length; i++) {
      cw = c.measureText(str[i]).width;
      a += (dir * cw) / 2 / r;
      c.save();
      c.translate(cx + cos(a) * r, cy + sin(a) * r);
      c.rotate(a + (dir * PI) / 2);
      c.fillText(str[i], 0, 0);
      c.restore();
      a += (dir * cw) / 2 / r;
    }
  }
  function ln(c, pts, col, lw, dash, cap) {
    if (pts.length < 2) return;
    c.beginPath();
    for (var i = 0; i < pts.length; i++) {
      if (i) c.lineTo(pts[i][0], pts[i][1]);
      else c.moveTo(pts[i][0], pts[i][1]);
    }
    c.strokeStyle = col;
    c.lineWidth = lw || 1;
    c.lineCap = cap || "butt";
    c.lineJoin = "round";
    c.setLineDash(dash || []);
    c.stroke();
    c.setLineDash([]);
  }
  function circ(c, x, y, r, fill, stroke, lw, dash) {
    c.beginPath();
    c.arc(x, y, Math.max(0.1, r), 0, 2 * PI);
    if (fill) {
      c.fillStyle = fill;
      c.fill();
    }
    if (stroke) {
      c.strokeStyle = stroke;
      c.lineWidth = lw || 1.5;
      c.setLineDash(dash || []);
      c.stroke();
      c.setLineDash([]);
    }
  }
  function arc(c, x, y, r, a0, a1, col, lw, dash) {
    if (a1 <= a0) return;
    c.beginPath();
    c.arc(x, y, r, a0, a1);
    c.strokeStyle = col;
    c.lineWidth = lw;
    c.lineCap = "butt";
    c.setLineDash(dash || []);
    c.stroke();
    c.setLineDash([]);
  }
  function diamond(c, x, y, s, col) {
    c.beginPath();
    c.moveTo(x, y - s);
    c.lineTo(x + s, y);
    c.lineTo(x, y + s);
    c.lineTo(x - s, y);
    c.closePath();
    c.fillStyle = col;
    c.fill();
    c.strokeStyle = T.panel;
    c.lineWidth = 1.5;
    c.stroke();
  }
  function target(c, p, done, k) {
    k = k || 1;
    if (done) {
      circ(c, p[0], p[1], 8.5 * k, T.panel, T.ink, 2.2);
      circ(c, p[0], p[1], 3.6 * k, T.ink);
    } else circ(c, p[0], p[1], 6.5 * k, T.panel, T.ink2, 1.5, [3, 2]);
  }
  function cross(c, p, done, k) {
    var s = 6 * (k || 1),
      col = T.focal,
      lw = done ? 3.4 : 1.5;
    if (done) circ(c, p[0], p[1], s + 4, T.panel);
    ln(
      c,
      [
        [p[0] - s, p[1] - s],
        [p[0] + s, p[1] + s],
      ],
      col,
      lw,
      null,
      "round",
    );
    ln(
      c,
      [
        [p[0] - s, p[1] + s],
        [p[0] + s, p[1] - s],
      ],
      col,
      lw,
      null,
      "round",
    );
  }
  /* a run is ink on a ground-coloured halo, so it reads on any arc hue */
  function inked(c, pts, lw, cap) {
    ln(c, pts, T.panel, lw + 2.5, null, cap);
    ln(c, pts, T.ink, lw, null, cap);
  }
  /* ---------- dial ---------- */
  var dc = dial.getContext ? dial.getContext("2d") : null,
    FOOT = 72;
  function place() {
    var f = S.sel && NODE[S.sel] && !NODE[S.sel].un;
    strip.setAttribute("data-view", f ? "wheel" : "life");
    box.setAttribute("data-view", S.sel ? "wheel" : "life");
  }
  function size() {
    var w = Math.round(box.clientWidth) || 360,
      d = DPR(),
      ph = w < 480,
      R = Math.min(w / 2 - 44, 200),
      hr = Math.round(2 * (R + 46)),
      h = hr + FOOT;
    if (w === G.w && h === G.h && d === G.d) return;
    G.w = w;
    G.h = h;
    G.hr = hr;
    G.d = d;
    G.R = R;
    G.ph = ph;
    box.style.setProperty("--lifecycle-dial-height", h + "px");
    box.style.setProperty("--lifecycle-dial-ring", hr + "px");
    dial.width = Math.round(w * d);
    dial.height = Math.round(h * d);
    place();
    dirty = true;
  }
  var span = (2 * PI) / NS,
    gapA = 0.04;
  function A0(i) {
    return -PI / 2 + i * span + gapA;
  }
  function A1(i) {
    return -PI / 2 + (i + 1) * span - gapA;
  }
  function Am(i) {
    return -PI / 2 + (i + 0.5) * span;
  }
  function drawDial() {
    var c = dc,
      w = G.w,
      h = G.hr,
      R = G.R,
      ph = G.ph,
      cx = w / 2,
      cy = h / 2,
      sel = null,
      Rl = rel(null),
      q = null,
      mid = S.zoom > 0 ? S.sel || S.zsel : null,
      pos = {},
      Rp = R - 13,
      Rt = R + 33,
      fpx = 14,
      ipx = ph ? 12 : 14,
      nr = ph ? 6 : 7;
    /* a station's chords meet at one port, just inside the ring */
    JOUR.forEach(function (n, i) {
      pos[n.id] = [cx + cos(Am(i)) * Rp, cy + sin(Am(i)) * Rp];
    });
    INNER.forEach(function (n) {
      var a = (HP[n.id][0] * PI) / 180,
        r = HP[n.id][1] * R;
      pos[n.id] = [cx + cos(a) * r, cy + sin(a) * r];
    });
    var sysAct = !sel && S.sys > 0 && S.sys < NS,
      sysI = !sel && S.sys > 0 ? Math.min(NS - 1, Math.floor(S.sys)) : -1,
      sysN = sysAct ? JOUR[sysI] : null,
      sysR = sysN ? rel(sysN.id) : null,
      port = {};
    /* chords: edge tone at rest, ink for the selection. They leave the port along the radius. */
    function chord(a, b, pass) {
      var hot =
        (sel &&
          (((a === sel || Rl.down[a]) && Rl.down[b]) ||
            ((b === sel || Rl.up[b]) && Rl.up[a]))) ||
        (sysN && (a === sysN.id || sysR.down[a]));
      if (!!hot !== !!pass) return;
      var p = pos[a],
        t = pos[b],
        ia = JOUR.indexOf(NODE[a]);
      c.beginPath();
      c.moveTo(p[0], p[1]);
      if (ia >= 0) {
        var am = Am(ia),
          L = Math.hypot(p[0] - t[0], p[1] - t[1]) * 0.55;
        c.quadraticCurveTo(p[0] - cos(am) * L, p[1] - sin(am) * L, t[0], t[1]);
        port[a] = port[a] || hot;
      } else c.lineTo(t[0], t[1]);
      c.strokeStyle = hot ? T.ink : sel ? T.faint : T.line;
      c.lineWidth = hot ? 1.5 : 1;
      c.setLineDash(NODE[a].un ? [4, 4] : []);
      c.stroke();
      c.setLineDash([]);
    }
    var a, pass;
    for (pass = 0; pass < 2; pass++)
      for (a in ON)
        ON[a].forEach(function (b) {
          chord(a, b, pass);
        });
    for (a in port)
      circ(
        c,
        pos[a][0],
        pos[a][1],
        port[a] ? 2.6 : 2,
        port[a] ? T.ink : sel ? T.faint : T.line,
      );
    /* stations: the hue names the owner. The arc that is unrolling into the lane is drawn by drawWheel. */
    var arcLen = (span - 2 * gapA) * Rt - 6;
    JOUR.forEach(function (n, i) {
      var a0 = A0(i),
        a1 = A1(i),
        am = Am(i),
        isSel = n.id === sel,
        hot = isSel || Rl.up[n.id] || Rl.down[n.id],
        dim = sel && !hot;
      if (n.id === mid);
      else if (n.un) arc(c, cx, cy, R, a0, a1, T.ctx, 2, [5, 4]);
      else arc(c, cx, cy, R, a0, a1, T[n.g], 11);
      if (S.hover === n.id && !isSel) {
        c.save();
        c.globalAlpha *= 0.14;
        arc(c, cx, cy, R, a0, a1, T.ink, 17);
        c.restore();
      }
      var nt = n.un ? 0 : n.spec.T.length,
        hideT = isSel && S.mode !== "happy";
      if (S.ticks && nt && !hideT) {
        var dth = Math.min((a1 - a0) / nt, 0.07);
        for (var j = 0; j < nt; j++) {
          var ta = am + (j - (nt - 1) / 2) * dth;
          ln(
            c,
            [
              [cx + cos(ta) * (R + 9.5), cy + sin(ta) * (R + 9.5)],
              [cx + cos(ta) * (R + 16.5), cy + sin(ta) * (R + 16.5)],
            ],
            T.focal,
            2,
          );
          hits.push({
            x: cx + cos(ta) * (R + 13),
            y: cy + sin(ta) * (R + 13),
            r: ph ? 5 : 6,
            p: { sel: n.id, bug: j },
          });
        }
      }
      var wt = isSel ? 700 : n.un ? 400 : 600,
        cand = SN[n.id] || [n.id],
        name = cand[cand.length - 1],
        k;
      c.font = F(fpx, wt);
      for (k = 0; k < cand.length; k++)
        if (c.measureText(cand[k]).width <= arcLen) {
          name = cand[k];
          break;
        }
      arcText(
        c,
        name,
        cx,
        cy,
        Rt,
        am,
        fpx,
        wt,
        n.un ? T.ink2 : dim ? T.ink2 : T.ink,
      );
      hits.push({
        x: cx + cos(am) * (R + 2),
        y: cy + sin(am) * (R + 2),
        r: Math.min(30, R * span * 0.55),
        p: { sel: n.id },
      });
      hits.push({
        x: cx + cos(am) * Rt,
        y: cy + sin(am) * Rt,
        r: Math.min(30, R * span * 0.55),
        p: { sel: n.id },
      });
    });
    /* direction mark at the top gap */
    c.beginPath();
    c.moveTo(cx - 3, cy - R - 4);
    c.lineTo(cx + 4, cy - R);
    c.lineTo(cx - 3, cy - R + 4);
    c.closePath();
    c.fillStyle = T.ink2;
    c.fill();
    /* inner nodes: square ink = hazard pack, round in the owner hue = infra spec */
    INNER.forEach(function (n) {
      var p = pos[n.id],
        isSel = n.id === sel,
        hot =
          isSel || Rl.up[n.id] || Rl.down[n.id] || (sysR && sysR.down[n.id]),
        dim = sel && !hot,
        ld = LD[n.id],
        r = nr,
        fc = n.spec.k ? (hot ? T.ink : T.ink2) : T[n.g];
      if (n.spec.k) {
        c.fillStyle = fc;
        c.fillRect(p[0] - r, p[1] - r, 2 * r, 2 * r);
        c.strokeStyle = T.panel;
        c.lineWidth = 1.5;
        c.strokeRect(p[0] - r, p[1] - r, 2 * r, 2 * r);
      } else circ(c, p[0], p[1], r + 0.5, fc, T.panel, 1.5);
      if (S.hover === n.id && !isSel)
        circ(c, p[0], p[1], r + 6, null, T.ink2, 1.2);
      var nt = n.spec.T.length;
      if (S.ticks && nt && !(isSel && S.mode !== "happy")) {
        var ba = Math.atan2(-ld[1], -ld[0]);
        for (var j = 0; j < nt; j++) {
          var ta = ba + (j - (nt - 1) / 2) * 0.42;
          ln(
            c,
            [
              [p[0] + cos(ta) * (r + 3.5), p[1] + sin(ta) * (r + 3.5)],
              [p[0] + cos(ta) * (r + 8), p[1] + sin(ta) * (r + 8)],
            ],
            T.focal,
            2,
          );
        }
      }
      var name = ph ? HS[n.id] : HM[n.id] || n.id,
        off = r + (isSel && q ? 16 : 7),
        lx = p[0] + ld[0] * off,
        ly =
          p[1] +
          ld[1] * off +
          (ld[1] > 0.3 ? ipx * 0.8 : ld[1] < -0.3 ? -1 : ipx * 0.36);
      txt(c, name, lx, ly, {
        al: ld[0] > 0.3 ? "left" : ld[0] < -0.3 ? "right" : "center",
        px: ipx,
        col: dim ? T.ink2 : T.ink,
        wt: isSel ? 700 : 500,
        halo: 1,
      });
      hits.push({ x: p[0], y: p[1], r: ph ? 17 : 19, p: { sel: n.id } });
    });
    /* whole-lifecycle play: an ink trail just inside the ring, so no hue is covered */
    if (sysI >= 0) {
      JOUR.forEach(function (n, i) {
        if (n.un) return;
        var f = clamp(S.sys - i, 0, 1);
        if (f > 0)
          arc(c, cx, cy, R - 9.5, A0(i), lerp(A0(i), A1(i), f), T.ink, 2.5);
      });
      if (sysAct) {
        var i = sysI,
          f = S.sys - i,
          ta = lerp(A0(i) - gapA, A1(i) + gapA, f),
          tp = [cx + cos(ta) * R, cy + sin(ta) * R];
        if (JOUR[i].un) circ(c, tp[0], tp[1], 6, T.panel, T.ctx, 2, [3, 2]);
        else circ(c, tp[0], tp[1], 7.5, T.ink, T.panel, 2);
      }
    }
  }
  /* the lifecycle strip under the ring: one work item, station by station */
  var SX0 = 22;
  function SX1() {
    return G.w - 26;
  }
  function bubble(c, x, s) {
    c.font = F(G.ph ? 12 : 14, 600);
    var tw = c.measureText(s).width,
      bx = clamp(x - tw / 2 - 5, 2, G.w - tw - 12);
    c.fillStyle = T.ink;
    c.fillRect(bx, 3, tw + 10, 17);
    c.fillStyle = T.bg;
    c.textAlign = "left";
    c.textBaseline = "alphabetic";
    c.fillText(s, bx + 5, 15.5);
  }
  function drawLife(c) {
    var w = G.w,
      x0 = SX0,
      x1 = SX1(),
      y = 42,
      sp = G.ph ? 12 : 14,
      sw = (x1 - x0) / NS,
      act = S.sys > 0 && S.sys < NS,
      si = Math.min(NS - 1, Math.floor(S.sys)),
      tx = lerp(x0, x1, S.sys / NS);
    ln(
      c,
      [
        [0, 0.5],
        [w, 0.5],
      ],
      T.faint,
      1,
    );
    JOUR.forEach(function (n, j) {
      var a = x0 + j * sw + 1.5,
        b = x0 + (j + 1) * sw - 1.5,
        f = clamp(S.sys - j, 0, 1);
      if (n.un)
        ln(
          c,
          [
            [a, y],
            [b, y],
          ],
          T.ctx,
          2,
          [4, 3],
        );
      else {
        ln(
          c,
          [
            [a, y],
            [b, y],
          ],
          T[n.g],
          7,
        );
        if (f > 0)
          ln(
            c,
            [
              [a, y - 8],
              [lerp(a, b, f), y - 8],
            ],
            T.ink,
            2.5,
          );
      }
    });
    txt(c, JOUR[0].id, x0 - 6, y + 24, { px: sp, col: T.ink2 });
    txt(c, JOUR[NS - 1].id, x1 + 6, y + 24, {
      al: "right",
      px: sp,
      col: T.ink2,
    });
    if (S.sys >= NS) target(c, [x1, y], true, 1);
    else if (act && JOUR[si].un) circ(c, tx, y, 6, T.panel, T.ctx, 2, [3, 2]);
    else circ(c, tx, y, 7, T.ink, T.panel, 2);
    if (dragging)
      bubble(c, tx, S.sys >= NS ? "loop closed" : si + 1 + " " + JOUR[si].id);
    else
      txt(
        c,
        act
          ? si + 1 + "/" + NS + " \u00b7 " + JOUR[si].id
          : S.sys >= NS
            ? "loop closed"
            : "drag to move one work item round the ring",
        x0 - 6,
        18,
        { sans: 1, px: 14, col: act ? T.ink : T.ink2, wt: act ? 600 : 400 },
      );
  }

  /* ---------- model wheel: the selected model's own lifecycle ---------- */
  function vpos(q) {
    var k = Math.floor(q.pos + 1e-6),
      f = q.pos - k;
    if (q.kind === "bad" && k + 1 === q.div) f = clamp((f - 0.4) / 0.6, 0, 1);
    return Math.min(q.N, k + ease(clamp(f, 0, 1)));
  }
  function fit(c, t, maxw) {
    t = String(t);
    if (c.measureText(t).width <= maxw) return t;
    while (t.length > 1 && c.measureText(t + "\u2026").width > maxw)
      t = t.slice(0, -1);
    return t + "\u2026";
  }
  function miniRing(c, mx, my, mr, n) {
    var ji = JOUR.indexOf(n);
    JOUR.forEach(function (x, i) {
      if (x === n)
        arc(
          c,
          mx,
          my,
          mr,
          A0(i) - 0.03,
          A1(i) + 0.03,
          x.un ? T.ink2 : T[x.g],
          6,
        );
      else arc(c, mx, my, mr, A0(i), A1(i), T.line, 2.5, x.un ? [2, 2] : null);
    });
    if (ji < 0) {
      var a = (HP[n.id][0] * PI) / 180,
        r = HP[n.id][1] * mr;
      circ(c, mx + cos(a) * r, my + sin(a) * r, 3.2, n.spec.k ? T.ink : T[n.g]);
    }
    hits.push({ x: mx, y: my, r: mr + 12, p: { sel: null } });
  }
  /* stations of the model wheel = its actions, in witness order; bug-only actions follow */
  var WM = {};
  function wmodel(n) {
    var key = n.id + "|" + S.wi;
    if (WM.k === key) return WM.v;
    var sp = n.spec,
      acts = [],
      ix = {};
    function add(st, k, w) {
      if (k && ix[st.a] == null) {
        ix[st.a] = acts.length;
        acts.push({ a: st.a, w: w });
      }
    }
    sp.W[S.wi].steps.forEach(function (st, k) {
      add(st, k, 1);
    });
    sp.T.forEach(function (t) {
      t.steps.forEach(function (st, k) {
        add(st, k, 0);
      });
    });
    var m = acts.length,
      g0 = 0.34,
      sw = (2 * PI - g0) / m,
      ga = Math.min(0.04, sw * 0.08);
    acts.forEach(function (a, i) {
      a.a0 = -PI / 2 + g0 / 2 + i * sw + ga;
      a.a1 = -PI / 2 + g0 / 2 + (i + 1) * sw - ga;
    });
    /* a step sits inside its action's arc. An action that comes round again is a new lap. */
    function geo(t) {
      var cnt = {},
        occ = {},
        TH = [-PI / 2];
      t.steps.forEach(function (st, k) {
        if (k) cnt[st.a] = (cnt[st.a] || 0) + 1;
      });
      t.steps.forEach(function (st, k) {
        if (!k) return;
        var a = acts[ix[st.a]],
          o = occ[st.a] || 0,
          th = lerp(a.a0, a.a1, (o + 0.5) / cnt[st.a]);
        occ[st.a] = o + 1;
        while (th <= TH[k - 1] + 1e-6) th += 2 * PI;
        TH.push(th);
      });
      return TH;
    }
    var v = { acts: acts, ix: ix, W: geo(sp.W[S.wi]), B: sp.T.map(geo) };
    WM.k = key;
    WM.v = v;
    return v;
  }
  function thAt(TH, u) {
    var k = clamp(Math.floor(u), 0, TH.length - 2);
    return TH.length < 2 ? TH[0] : lerp(TH[k], TH[k + 1], clamp(u - k, 0, 1));
  }
  function wheelVal(e) {
    var r = dial.getBoundingClientRect(),
      q = run(),
      n = NODE[S.sel];
    if (!q) return 0;
    var TH = q.kind === "bad" ? wmodel(n).B[S.bi] : wmodel(n).W,
      phi = Math.atan2(
        e.clientY - r.top - G.hr / 2,
        e.clientX - r.left - G.w / 2,
      ),
      best = null,
      bd = 1e9,
      k,
      m;
    for (k = 0; k < q.N; k++) {
      var a = TH[k],
        b = TH[k + 1];
      for (
        m = Math.ceil((a - phi) / (2 * PI));
        phi + 2 * PI * m <= b + 1e-9;
        m++
      ) {
        var u = k + (phi + 2 * PI * m - a) / (b - a || 1),
          d = Math.abs(u - S.pos);
        if (d < bd) {
          bd = d;
          best = u;
        }
      }
    }
    if (best !== null) return best;
    var d0 = Math.abs(Math.atan2(sin(phi - TH[0]), cos(phi - TH[0]))),
      d1 = Math.abs(Math.atan2(sin(phi - TH[q.N]), cos(phi - TH[q.N])));
    return d0 < d1 ? 0 : q.N;
  }
  function drawWheel(c, z) {
    var n = NODE[S.sel] || NODE[S.zsel];
    if (!n) return;
    var w = G.w,
      ph = G.ph,
      R = G.R,
      cx = w / 2,
      cy = G.hr / 2,
      al_ = clamp((z - 0.55) / 0.45, 0, 1),
      sp = n.spec,
      q = S.sel ? run() : null,
      ji = JOUR.indexOf(n),
      hue = n.un || n.g === "pack" ? T.ctx : T[n.g],
      px = ph ? 12 : 14,
      hs = ph ? 12 : 14,
      hm = ph ? 14 : 16,
      Rt = R + 33,
      RO = R + 15.5,
      k;
    /* the chosen arc sweeps open into a full ring; an inner node grows out of its dot */
    if (al_ < 1) {
      c.save();
      c.globalAlpha = 1 - al_;
      if (ji >= 0)
        arc(
          c,
          cx,
          cy,
          R,
          lerp(A0(ji), -PI / 2 + 0.17, z),
          lerp(A1(ji), (3 * PI) / 2 - 0.17, z),
          hue,
          n.un ? 2 : 11,
          n.un ? [5, 4] : null,
        );
      else {
        var hp = HP[n.id],
          an = (hp[0] * PI) / 180;
        circ(
          c,
          lerp(cx + cos(an) * hp[1] * R, cx, z),
          lerp(cy + sin(an) * hp[1] * R, cy, z),
          lerp(7, R, z),
          null,
          hue,
          lerp(3, 11, z),
        );
      }
      c.restore();
    }
    if (al_ <= 0) return;
    c.save();
    c.globalAlpha = al_;
    miniRing(c, 24, 24, 15, n);
    var hw = 2 * (R - 60),
      cur = q ? stepOf() : 0;
    function hub(lines) {
      var lh = hs + 6,
        y = cy - ((lines.length - 1) * lh) / 2 + 2;
      lines.forEach(function (l, j) {
        var p = l[3] ? hm : hs;
        c.font = l[1] ? l[2] + " " + p + "px " + SANS : F(p, l[2]);
        c.textAlign = "center";
        c.textBaseline = "middle";
        c.fillStyle = l[3] ? T.ink : T.ink2;
        c.fillText(fit(c, l[0], hw), cx, y + j * lh);
      });
    }
    function wrap(t) {
      c.font = "400 " + hs + "px " + SANS;
      var o = [],
        l = "";
      String(t)
        .split(" ")
        .forEach(function (wd) {
          if (l && c.measureText(l + " " + wd).width > hw) {
            o.push(l);
            l = wd;
          } else l = l ? l + " " + wd : wd;
        });
      if (l) o.push(l);
      return o.slice(0, 3);
    }
    if (n.un) {
      arc(c, cx, cy, R, -PI / 2 + 0.17, (3 * PI) / 2 - 0.17, T.ctx, 2, [5, 4]);
      hub([
        ["Not modelled yet", 1, 600, 1],
        ["What would a spec", 1, 400, 0],
        ["for " + n.id + " check?", 1, 400, 0],
      ]);
    } else {
      var wm = wmodel(n),
        acts = wm.acts,
        cmp = isCmp() && sp.T[S.bi],
        curA = q ? q.t.steps[cur].a : null;
      /* action arcs and their names on the curve */
      acts.forEach(function (a) {
        arc(c, cx, cy, R, a.a0, a.a1, hue, a.w ? 11 : 4);
        var on = a.a === curA,
          wt = on ? 700 : a.w ? 600 : 400;
        c.font = F(px, wt);
        arcText(
          c,
          fit(c, a.a, (a.a1 - a.a0) * Rt - 4),
          cx,
          cy,
          Rt,
          (a.a0 + a.a1) / 2,
          px,
          wt,
          a.w || on ? T.ink : T.ink2,
        );
      });
      arcText(
        c,
        "Init",
        cx,
        cy,
        Rt,
        -PI / 2,
        px,
        curA === "Init" ? 700 : 400,
        curA === "Init" ? T.ink : T.ink2,
      );
      var rin = function (th) {
          return R - 14 - ((th + PI / 2) / (2 * PI)) * 6.5;
        },
        mk = function (TH, b0) {
          var eb = thAt(TH, b0);
          return function (u) {
            var th = thAt(TH, u),
              r = rin(th);
            if (u > b0)
              r = lerp(
                rin(eb),
                RO + ((th - eb) / (2 * PI)) * 4.5,
                ease(clamp((u - b0) / 0.4, 0, 1)),
              );
            return [cx + cos(th) * r, cy + sin(th) * r];
          };
        },
        seg = function (P, TH, a, b) {
          var o = [],
            j;
          if (b <= a) return o;
          for (k = Math.floor(a); k < b; k++) {
            var u0 = Math.max(a, k),
              u1 = Math.min(b, k + 1),
              m = Math.max(1, Math.ceil((thAt(TH, u1) - thAt(TH, u0)) / 0.05));
            for (j = 0; j < m; j++) o.push(P(u0 + ((u1 - u0) * j) / m));
          }
          o.push(P(b));
          return o;
        };
      /* where each bug config leaves the wheel */
      if (S.ticks && !cmp && !(q && q.kind === "bad")) {
        var used = [];
        sp.T.forEach(function (t, j) {
          var ta = thAt(wm.B[j], t.div - 1);
          ta = Math.atan2(sin(ta), cos(ta));
          while (
            used.some(function (v) {
              return Math.abs(v - ta) < 0.045;
            })
          )
            ta += 0.05;
          used.push(ta);
          ln(
            c,
            [
              [cx + cos(ta) * (R + 8), cy + sin(ta) * (R + 8)],
              [cx + cos(ta) * (R + 15), cy + sin(ta) * (R + 15)],
            ],
            T.focal,
            2.5,
          );
          hits.push({
            x: cx + cos(ta) * (R + 12),
            y: cy + sin(ta) * (R + 12),
            r: ph ? 9 : 8,
            p: { sel: n.id, bug: j },
          });
        });
      }
      function okRun(TH, N, vp, done, fx) {
        var P = mk(TH, 1e9),
          e = P(N);
        ln(c, seg(P, TH, vp, N), T.line, 1.2);
        if (vp > 0) ln(c, seg(P, TH, 0, vp), T.ink, 3, null, "round");
        for (k = 0; k < N; k++) {
          var p = P(k);
          if (k <= vp + 1e-6) circ(c, p[0], p[1], 3.4, T.ink, T.panel, 1.5);
          else circ(c, p[0], p[1], 2.4, T.panel, T.ctx, 1.2);
        }
        if (done) {
          circ(c, e[0], e[1], 9, T.panel, T.ink, 2.4);
          circ(c, e[0], e[1], 4.8 * ease(fx), T.ink);
        } else {
          circ(c, e[0], e[1], 9, T.panel, T.ink2, 1.5, [3, 2]);
          var tp = P(vp);
          circ(c, tp[0], tp[1], 7.5, T.ink, T.panel, 2);
        }
      }
      function badRun(t, TH, vp, done, fx, only) {
        var N = t.steps.length - 1,
          b0 = t.div - 1,
          P = mk(TH, b0),
          e = P(N),
          xp = P(b0);
        if (!only) {
          ln(c, seg(P, TH, Math.min(vp, b0), b0), T.line, 1.2);
          if (Math.min(vp, b0) > 0)
            ln(c, seg(P, TH, 0, Math.min(vp, b0)), T.ink, 3, null, "round");
        }
        ln(c, seg(P, TH, Math.max(vp, b0), N), T.focal, 1.5, [4, 4]);
        if (vp > b0) {
          var sg = seg(P, TH, b0, vp);
          ln(c, sg, T.panel, 8, null, "round");
          ln(c, sg, T.focal, 5, null, "round");
        }
        for (k = only ? t.div : 0; k < N; k++) {
          var p = P(k),
            vis = k <= vp + 1e-6;
          if (k >= t.div) {
            diamond(c, p[0], p[1], 5, vis ? T.focal : T.panel);
            if (!vis) {
              c.strokeStyle = T.focal;
              c.lineWidth = 1.5;
              c.stroke();
            }
          } else if (vis) circ(c, p[0], p[1], 3.4, T.ink, T.panel, 1.5);
          else circ(c, p[0], p[1], 2.4, T.panel, T.ctx, 1.2);
        }
        circ(c, xp[0], xp[1], 5.5, T.panel, T.ink, 2);
        /* the label sits at the fork, just inside the track, ending at the exit */
        var lt = t.dr ? "leaves the protocol" : "invariant fails",
          eb = thAt(TH, b0);
        c.font = F(hs, 600);
        var lw_ = c.measureText(lt).width,
          lr = Math.max(R - 52, rin(eb) - 16);
        arcText(c, lt, cx, cy, lr, eb - (lw_ / 2 + 10) / lr, hs, 600, T.ink);
        if (done) {
          var sc =
            fx < 0.6
              ? lerp(0.3, 1.35, fx / 0.6)
              : lerp(1.35, 1, (fx - 0.6) / 0.4);
          cross(c, e, true, sc * 0.9);
        } else {
          cross(c, e, false, 0.8);
          if (!only) {
            var tp = P(vp);
            diamond(
              c,
              tp[0],
              tp[1],
              vp > b0 ? 9 : 8.5,
              vp > b0 ? T.focal : T.ink,
            );
          }
        }
      }
      if (cmp) {
        var Wt = sp.W[S.wi],
          Bt = sp.T[S.bi],
          p_ = prefix(Wt, Bt);
        okRun(wm.W, Wt.steps.length - 1, Wt.steps.length - 1, true, 1);
        badRun(Bt, wm.B[S.bi], Bt.steps.length - 1, true, 1, true);
        hub([
          [
            p_ ? p_ + " shared step" + (p_ > 1 ? "s" : "") : "no shared steps",
            1,
            600,
            1,
          ],
          ["then a fork", 1, 600, 1],
          ["on the wheel: the goal", 1, 400, 0],
          ["off it: " + Bt.inv, 1, 400, 0],
        ]);
      } else if (q) {
        var N = q.N,
          done = q.pos >= N - 1e-6,
          vp = vpos(q),
          st = q.t.steps[cur];
        if (q.kind === "bad")
          badRun(q.t, wm.B[S.bi], vp, done, done ? S.fx : 0);
        else okRun(wm.W, N, vp, done, done ? S.fx : 0);
        if (done && q.kind === "ok")
          hub(
            [["Goal reached", 1, 600, 1]].concat(
              wrap(q.t.goal).map(function (l) {
                return [l, 1, 400, 0];
              }),
            ),
          );
        else if (done)
          hub([
            ["Invariant violated", 1, 600, 1],
            [q.t.inv, 0, 600, 1],
            ["step " + N + " \u00b7 " + st.a, 0, 400, 0],
          ]);
        else
          hub(
            [
              [
                "step " +
                  cur +
                  " of " +
                  N +
                  (q.kind === "bad" && cur >= q.div
                    ? " \u00b7 off protocol"
                    : ""),
                1,
                400,
                0,
              ],
              [st.a, 0, 700, 1],
            ].concat(
              (st.d
                ? st.d.slice(0, 3).map(function (d) {
                    return d[0] + ": " + d[1] + " \u2192 " + d[2];
                  })
                : ["sets " + st.n + " variables"]
              ).map(function (l) {
                return [l, 0, 400, 0];
              }),
            ),
          );
      } else hub([["No bug configs yet", 1, 600, 1]]);
    }
    c.restore();
  }
  function render() {
    var c = dc,
      z = ease(S.zoom),
      cx = G.w / 2,
      cy = G.hr / 2,
      sc = lerp(1, 15 / G.R, z);
    c.setTransform(G.d, 0, 0, G.d, 0, 0);
    c.clearRect(0, 0, G.w, G.h);
    hits = [];
    if (z < 1) {
      c.save();
      c.globalAlpha = 1 - z;
      c.translate(lerp(cx, 24, z), lerp(cy, 24, z));
      c.scale(sc, sc);
      c.translate(-cx, -cy);
      drawDial();
      c.restore();
      c.save();
      c.globalAlpha = clamp(1 - z * 2.5, 0, 1);
      c.translate(0, G.hr);
      drawLife(c);
      c.restore();
      if (z > 0) hits = [];
    }
    if (z > 0) drawWheel(c, z);
  }
  /* ---------- state changes ---------- */
  var lastStep = -1,
    lastSysI = -2,
    dead = false,
    raf = 0,
    last = 0;
  function snapshot() {
    var q = run(),
      n = NODE[S.sel];
    return {
      selected: S.sel,
      mode: S.mode,
      compare: S.cmp,
      witness: S.wi,
      bug: S.bi,
      step: stepOf(),
      steps: q ? q.N : 0,
      hasRun: !!q,
      playing: S.sel ? S.playing : S.sysOn,
      atEnd: S.sel ? !!q && S.pos >= q.N : S.sys >= NS,
      station:
        S.sel || S.sys <= 0 || S.sys >= NS
          ? null
          : JOUR[Math.min(NS - 1, Math.floor(S.sys))].id,
      modelled: !!n && !n.un,
    };
  }
  /* light refresh: slider values, then tell the owner */
  function chrome() {
    var q = run(),
      k = stepOf(),
      n = NODE[S.sel],
      i;
    function a(key, v) {
      strip.setAttribute(key, String(v));
    }
    if (q) {
      a("aria-disabled", "false");
      a("aria-valuemin", 0);
      a("aria-valuemax", q.N);
      a("aria-valuenow", k);
      a("aria-valuetext", "step " + k + " of " + q.N + ": " + q.t.steps[k].a);
    } else if (!n) {
      i = Math.min(NS - 1, Math.floor(S.sys));
      a("aria-disabled", "false");
      a("aria-valuemin", 0);
      a("aria-valuemax", NS);
      a("aria-valuenow", Math.floor(S.sys));
      a(
        "aria-valuetext",
        S.sys >= NS
          ? "loop closed"
          : S.sys > 0
            ? "station " + (i + 1) + " of " + NS + ": " + JOUR[i].id
            : "start of the lifecycle",
      );
    } else {
      a("aria-disabled", "true");
      a("aria-valuemin", 0);
      a("aria-valuemax", 0);
      a("aria-valuenow", 0);
      a("aria-valuetext", "no run to scrub");
    }
    lastStep = k;
    lastSysI = Math.floor(S.sys);
    dirty = true;
    onChange(snapshot());
  }
  function ui() {
    var n = NODE[S.sel],
      q = run();
    strip.setAttribute(
      "aria-label",
      n
        ? q
          ? (q.kind === "ok" ? "Happy path of " : "Counterexample of ") + n.id
          : "No run for " + n.id
        : "Whole lifecycle",
    );
    place();
    chrome();
  }
  function select(id, mode, bi, noplay) {
    var n = NODE[id];
    S.sysOn = false;
    S.sys = 0;
    S.sel = n ? id : null;
    S.playing = false;
    S.pos = 0;
    S.cmp = false;
    S.mode = "happy";
    S.fx = 1;
    if (n) {
      S.zsel = id;
      S.zt = 1;
    } else S.zt = 0;
    if (RM) {
      S.zoom = S.zt;
      if (!S.zt) S.zsel = null;
    }
    if (n && !n.un) {
      S.wi = 0;
      S.bi = bi || 0;
      S.mode = mode === "bug" && n.spec.T.length ? "bug" : "happy";
      if (S.bi >= n.spec.T.length) S.bi = 0;
      var q = run();
      if (q) {
        if (RM || noplay) S.pos = q.N;
        else S.playing = true;
      }
    }
    ui();
  }
  function setMode(m) {
    var n = NODE[S.sel];
    if (!n || n.un) return;
    S.mode = m === "bug" && n.spec.T.length ? "bug" : "happy";
    if (S.mode === "happy") S.cmp = false;
    S.playing = false;
    S.pos = 0;
    S.fx = 1;
    var q = run();
    if (q) {
      if (RM) S.pos = q.N;
      else S.playing = true;
    }
    ui();
  }
  /* scrub: v is a step in a run, or a station position in the overview */
  function scrubTo(v, snap) {
    var q = run();
    if (q) {
      S.playing = false;
      S.fx = 1;
      S.pos = clamp(snap ? Math.round(v) : v, 0, q.N);
      if (snap || stepOf() !== lastStep) chrome();
      else dirty = true;
    } else if (!S.sel) {
      S.sysOn = false;
      S.sys = clamp(snap ? Math.round(v) : v, 0, NS);
      if (snap || Math.floor(S.sys) !== lastSysI) chrome();
      else dirty = true;
    }
  }
  function scrubVal() {
    return run() ? S.pos : S.sys;
  }
  function togglePlay() {
    var q = run();
    if (S.sel) {
      if (!q) return;
      if (S.playing) S.playing = false;
      else {
        if (S.pos >= q.N) S.pos = 0;
        S.playing = true;
      }
    } else {
      if (S.sysOn) S.sysOn = false;
      else {
        if (S.sys >= NS) S.sys = 0;
        S.sysOn = true;
      }
    }
    chrome();
  }
  function hitAt(e) {
    var r = dial.getBoundingClientRect(),
      x = e.clientX - r.left,
      y = e.clientY - r.top,
      best = null,
      bd = 1e9;
    for (var i = 0; i < hits.length; i++) {
      var h = hits[i];
      if (h.w) {
        if (
          x >= h.x &&
          x <= h.x + h.w &&
          y >= h.y &&
          y <= h.y + h.h &&
          bd > 0.5
        ) {
          bd = 0.5;
          best = h;
        }
        continue;
      }
      var d = Math.hypot(x - h.x, y - h.y);
      if (d < h.r && d / h.r < bd) {
        bd = d / h.r;
        best = h;
      }
    }
    return best;
  }
  dial.addEventListener("click", function (e) {
    var h = hitAt(e);
    if (!h) return;
    if (h.p.bug != null) select(h.p.sel, "bug", h.p.bug);
    else if (h.p.sel === S.sel && run()) {
      S.pos = RM ? run().N : 0;
      S.playing = !RM;
      chrome();
    } else select(h.p.sel, "happy");
  });
  dial.addEventListener("pointermove", function (e) {
    var h = hitAt(e),
      k = h ? h.p.sel : null;
    if (k !== S.hover) {
      S.hover = k;
      dial.classList.toggle("is-hot", !!h);
      dirty = true;
    }
  });
  dial.addEventListener("pointerleave", function () {
    if (S.hover) {
      S.hover = null;
      dirty = true;
    }
  });
  dial.addEventListener("keydown", function (e) {
    var k = e.key,
      i = ALL.indexOf(NODE[S.sel]),
      n = ALL.length;
    if (k === "ArrowRight" || k === "ArrowDown")
      select(ALL[(i + 1) % n].id, "happy", 0, true);
    else if (k === "ArrowLeft" || k === "ArrowUp")
      select(ALL[i < 0 ? n - 1 : (i + n - 1) % n].id, "happy", 0, true);
    else if (k === "Enter" || k === " ") {
      if (S.sel && run() && !S.playing && S.pos >= run().N) S.pos = 0;
      togglePlay();
    } else if (k === "Escape") {
      if (S.sel) select(null);
    } else return;
    e.preventDefault();
  });
  /* strip pointer + keyboard */
  function stripVal(e) {
    var r = dial.getBoundingClientRect();
    return S.sel && run()
      ? wheelVal(e)
      : ((e.clientX - r.left - SX0) / (SX1() - SX0 || 1)) * NS;
  }
  function act(h) {
    if (h.p.bug != null) select(h.p.sel, "bug", h.p.bug);
    else if (h.p.sel === S.sel && run()) {
      S.pos = RM ? run().N : 0;
      S.playing = !RM;
      chrome();
    } else select(h.p.sel, "happy");
  }
  strip.addEventListener("pointerdown", function (e) {
    if (S.sel) {
      var h = hitAt(e);
      if (h) {
        act(h);
        return;
      }
      if (!run()) return;
    }
    dragging = true;
    try {
      strip.setPointerCapture(e.pointerId);
    } catch (x) {}
    scrubTo(stripVal(e), false);
  });
  strip.addEventListener("pointermove", function (e) {
    if (dragging) scrubTo(stripVal(e), false);
  });
  function endDrag() {
    if (!dragging) return;
    dragging = false;
    scrubTo(scrubVal(), true);
  }
  strip.addEventListener("pointerup", endDrag);
  strip.addEventListener("pointercancel", endDrag);
  strip.addEventListener("lostpointercapture", endDrag);
  strip.addEventListener("keydown", function (e) {
    var k = e.key,
      q = run(),
      mx = q ? q.N : NS,
      v = Math.round(scrubVal());
    if (S.sel && !q) return;
    if (k === "ArrowRight" || k === "ArrowUp") scrubTo(v + 1, true);
    else if (k === "ArrowLeft" || k === "ArrowDown") scrubTo(v - 1, true);
    else if (k === "Home") scrubTo(0, true);
    else if (k === "End") scrubTo(mx, true);
    else if (k === "Enter" || k === " ") togglePlay();
    else return;
    e.preventDefault();
  });
  function tick(dt) {
    if (S.zoom !== S.zt) {
      S.zoom =
        S.zt > S.zoom
          ? Math.min(S.zt, S.zoom + dt / 460)
          : Math.max(S.zt, S.zoom - dt / 460);
      if (S.zoom === 0) S.zsel = null;
      dirty = true;
    }
    if (S.fx < 1) {
      S.fx = Math.min(1, S.fx + dt / 360);
      dirty = true;
    }
    if (S.playing && S.zoom === S.zt) {
      var q = run();
      if (!q) S.playing = false;
      else {
        var k = Math.floor(S.pos + 1e-6) + 1,
          dur = q.kind === "bad" && k === q.div ? 1500 : 700;
        S.pos += dt / dur;
        if (S.pos >= q.N) {
          S.pos = q.N;
          S.playing = false;
          S.fx = 0;
          chrome();
        } else if (stepOf() !== lastStep) chrome();
        dirty = true;
      }
    }
    if (S.sysOn) {
      var i = Math.min(NS - 1, Math.floor(S.sys));
      S.sys += dt / (JOUR[i].un ? 700 : 1500);
      if (S.sys >= NS) {
        S.sys = NS;
        S.sysOn = false;
        chrome();
      } else if (Math.floor(S.sys) !== lastSysI) chrome();
      dirty = true;
    }
  }
  function frame(ts) {
    if (dead) return;
    var dt = Math.min(60, ts - last || 16);
    last = ts;
    tick(dt);
    if (dirty && vis && dc) {
      dirty = false;
      render();
    }
    raf = win.requestAnimationFrame(frame);
  }
  /* ---------- boot ---------- */
  theme();
  size();
  ui();
  var ro = win.ResizeObserver ? new win.ResizeObserver(size) : null;
  if (ro) ro.observe(box);
  var io = win.IntersectionObserver
    ? new win.IntersectionObserver(function (en) {
        vis = en[0].isIntersecting;
        dirty = true;
      })
    : null;
  if (io) io.observe(box);
  /* A canvas does not draw again when a font arrives. Ask for both fonts, then draw. */
  var fonts = dial.ownerDocument.fonts;
  if (fonts && fonts.load)
    [MONO, SANS].forEach(function (family) {
      fonts.load("400 12px " + family).then(
        function () {
          dirty = true;
        },
        function () {},
      );
    });
  raf = win.requestAnimationFrame(frame);
  return {
    select: function (id, mode, bug, still) {
      select(id, mode, bug, still);
    },
    setMode: setMode,
    setCompare: function (on) {
      if (S.mode !== "bug") return;
      S.cmp = !!on;
      setMode("bug");
    },
    setBug: function (i) {
      S.bi = i;
      S.cmp = false;
      setMode("bug");
    },
    setWitness: function (i) {
      S.wi = i;
      setMode(S.mode);
    },
    setTicks: function (on) {
      S.ticks = !!on;
      dirty = true;
    },
    togglePlay: togglePlay,
    scrubTo: function (step) {
      scrubTo(step, true);
    },
    /* a still frame, for a page that restores a place or takes a picture */
    still: function (at) {
      S.zoom = S.zt;
      if (!S.zt) S.zsel = null;
      S.playing = false;
      S.sysOn = false;
      S.fx = 1;
      if (run()) S.pos = clamp(at, 0, run().N);
      else if (!S.sel) S.sys = clamp(at, 0, NS);
      chrome();
    },
    retone: theme,
    state: snapshot,
    destroy: function () {
      dead = true;
      win.cancelAnimationFrame(raf);
      if (ro) ro.disconnect();
      if (io) io.disconnect();
    },
  };
}
