/**
 * The measurements that run inside the page. `evaluateHandle` sends the source
 * text of this function, so it can use nothing else from this module.
 *
 * The audit comes from the prototype's `verify.mjs`. README.md lists each
 * check, its limit and what it does not see.
 */
export function pageTools({ width, phone, tick, limits }) {
  const root = document.documentElement;
  const NOT_DRAWN =
    "defs, clipPath, mask, marker, symbol, pattern, linearGradient, radialGradient";
  const styles = new Map();
  const styleOf = (el) => {
    if (!styles.has(el)) styles.set(el, getComputedStyle(el));
    return styles.get(el);
  };
  const round = (value) => Math.round(value * 10) / 10;
  const hasWords = (text) => /[\p{L}\p{N}]/u.test(text);

  function words(text) {
    const all = [...(text ?? "").replace(/\s+/g, " ").trim()];
    if (all.length <= 40) return all.join("");
    const cut = all.slice(0, 40).join("");
    return cut.slice(0, cut.lastIndexOf(" ") > 0 ? cut.lastIndexOf(" ") : 40);
  }
  const kind = (el) =>
    [
      el.tagName.toLowerCase(),
      ...(el.getAttribute("class") ?? "").split(/\s+/).filter(Boolean),
    ].join(".");
  /** Tag, classes and first words. The text of the root is the whole page. */
  function describe(el) {
    if (el === root || el === document.body) return kind(el);
    const label =
      words(el.textContent) ||
      words(
        el.getAttribute("aria-label") ??
          el.getAttribute("alt") ??
          el.getAttribute("placeholder"),
      );
    return kind(el) + (label ? ` "${label}"` : "");
  }

  /* ---- Boxes ---------------------------------------------------------- */

  /** An element that is the containing block of a fixed descendant. */
  const holdsFixed = (cs) =>
    [cs.transform, cs.translate, cs.rotate, cs.scale].some(
      (v) => v && v !== "none",
    ) ||
    [cs.perspective, cs.filter, cs.backdropFilter].some(
      (v) => v && v !== "none",
    ) ||
    /paint|layout|strict|content/.test(cs.contain) ||
    /transform|perspective|filter/.test(cs.willChange);

  /** The element and each ancestor whose overflow rule applies to it. */
  function boxesAround(el) {
    const out = [el];
    let { position } = styleOf(el);
    for (let e = el.parentElement; e; e = e.parentElement) {
      const cs = styleOf(e);
      if (position === "fixed" && !holdsFixed(cs)) continue;
      if (
        position === "absolute" &&
        cs.position === "static" &&
        !holdsFixed(cs)
      )
        continue;
      out.push(e);
      position = cs.position;
    }
    // The overflow of the body and of the root belongs to the window.
    return out.filter((e) => e !== document.body && e !== root);
  }
  /** Boxes that hide or scroll what is outside them. */
  const holds = (el) => {
    const cs = styleOf(el);
    if (cs.overflowX === "visible" && cs.overflowY === "visible") return false;
    if (el instanceof SVGElement)
      return ["svg", "foreignObject"].includes(el.tagName);
    return cs.display !== "inline" && cs.display !== "contents";
  };
  const holders = (el) => boxesAround(el).filter(holds);

  function drawn(el) {
    // `display: contents` has no box of its own, but its text shows.
    if (styleOf(el).display === "contents")
      return el.parentElement ? drawn(el.parentElement) : true;
    return el.checkVisibility({
      visibilityProperty: true,
      opacityProperty: true,
    });
  }
  /** Text in a box of one pixel or less is for assistive technology only. */
  const folded = (el) =>
    holders(el).some((box) => {
      const r = box.getBoundingClientRect();
      return r.width <= 1.5 || r.height <= 1.5;
    });
  const seen = new Map();
  function visible(el) {
    if (!seen.has(el))
      seen.set(el, drawn(el) && !el.closest(NOT_DRAWN) && !folded(el));
    return seen.get(el);
  }

  const ownText = (el) =>
    [...el.childNodes].filter((n) => n.nodeType === 3 && n.data.trim());
  /** One box for each line of the element's own text. */
  function textBoxes(el) {
    const nodes = ownText(el);
    if (!nodes.length) return [];
    if (el instanceof SVGElement) return [el.getBoundingClientRect()];
    const range = document.createRange();
    return nodes
      .flatMap((node) => {
        range.selectNodeContents(node);
        return [...range.getClientRects()];
      })
      .filter((r) => r.width > 0.5 && r.height > 0.5);
  }
  /** The sides of the smallest box around all of these. */
  const joined = (boxes) =>
    boxes.reduce(
      (a, { left, right, top, bottom }) => ({
        left: Math.min(a.left, left),
        right: Math.max(a.right, right),
        top: Math.min(a.top, top),
        bottom: Math.max(a.bottom, bottom),
      }),
      { left: Infinity, right: -Infinity, top: Infinity, bottom: -Infinity },
    );

  /** Fixed to the window, itself or with a box around it. */
  function pinned(el) {
    for (let e = el; e; e = e.parentElement) {
      if (styleOf(e).position !== "fixed") continue;
      let holder = e.parentElement;
      while (holder && !holdsFixed(styleOf(holder)))
        holder = holder.parentElement;
      if (!holder) return true;
    }
    return false;
  }
  /**
   * A box that no scroll can show: a skip link or a closed drawer. The half
   * pixel is for the rounding of a transform.
   */
  function parked(el, box) {
    if (box.right + scrollX < 0.5 || box.bottom + scrollY < 0.5) return true;
    const away =
      box.right < 0.5 ||
      box.bottom < 0.5 ||
      box.left > root.clientWidth - 0.5 ||
      box.top > root.clientHeight - 0.5;
    return away && pinned(el);
  }

  /* ---- Colour --------------------------------------------------------- */

  const pixel = Object.assign(document.createElement("canvas"), {
    width: 1,
    height: 1,
  }).getContext("2d", { willReadFrequently: true });
  const colours = new Map();
  /** Any CSS colour as sRGB with alpha, or null for a paint that is none. */
  function rgba(css) {
    if (!colours.has(css)) {
      let value = null;
      if (CSS.supports("color", css)) {
        pixel.clearRect(0, 0, 1, 1);
        pixel.fillStyle = css;
        pixel.fillRect(0, 0, 1, 1);
        const [r, g, b, a] = pixel.getImageData(0, 0, 1, 1).data;
        value = [r, g, b, a / 255];
      }
      colours.set(css, value);
    }
    return colours.get(css);
  }
  const luminance = ([r, g, b]) =>
    [r, g, b]
      .map((v) => v / 255)
      .map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4))
      .reduce((sum, v, i) => sum + v * [0.2126, 0.7152, 0.0722][i], 0);
  function contrast(a, b) {
    const [high, low] = [luminance(a), luminance(b)].sort((m, n) => n - m);
    return (high + 0.05) / (low + 0.05);
  }
  const CLEAR = [0, 0, 0, 0];
  /** One colour painted over another. Each is [r, g, b, alpha]. */
  function over(top, under) {
    const alpha = top[3] + under[3] * (1 - top[3]);
    if (alpha <= 0) return CLEAR;
    const mix = (i) =>
      (top[i] * top[3] + under[i] * under[3] * (1 - top[3])) / alpha;
    return [mix(0), mix(1), mix(2), alpha];
  }
  const fade = ([r, g, b, a], opacity) => [r, g, b, a * opacity];
  let canvas;
  /** The colour of a page that paints no ground, in this colour scheme. */
  function canvasColour() {
    if (!canvas) {
      const probe = document.createElement("i");
      probe.style.backgroundColor = "Canvas";
      root.append(probe);
      canvas = rgba(getComputedStyle(probe).backgroundColor);
      probe.remove();
    }
    return canvas;
  }
  const outerSvg = (el) => {
    let svg = el.closest("svg");
    while (svg?.parentElement?.closest("svg"))
      svg = svg.parentElement.closest("svg");
    return svg;
  };
  const shapesOf = new Map();
  /** The filled shapes of a drawing under the text's centre, the top first. */
  function shapesBehind(el) {
    const svg = outerSvg(el);
    if (!svg) return [];
    if (!shapesOf.has(svg))
      shapesOf.set(
        svg,
        [...svg.querySelectorAll("rect, circle, ellipse, path, polygon")]
          .filter((shape) => rgba(styleOf(shape).fill) && visible(shape))
          .reverse(),
      );
    // The text of a `foreignObject` can be narrower than its own box.
    const text = textBoxes(el);
    const box = joined(text.length ? text : [el.getBoundingClientRect()]);
    const centre = new DOMPoint(
      (box.left + box.right) / 2,
      (box.top + box.bottom) / 2,
    );
    return shapesOf.get(svg).filter((shape) => {
      const before =
        shape.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING;
      const matrix = before && shape.getScreenCTM();
      return (
        matrix && shape.isPointInFill(centre.matrixTransform(matrix.inverse()))
      );
    });
  }
  /** The fill of a shape with each opacity below a box that also has `el`. */
  function shapeColour(shape, holder) {
    const cs = styleOf(shape);
    let colour = fade(rgba(cs.fill), Number(cs.fillOpacity));
    for (let e = shape; e !== holder; e = e.parentElement)
      colour = fade(colour, Number(styleOf(e).opacity));
    return colour;
  }
  /**
   * The colour that the page shows at an element, with `paint` on it or with
   * nothing on it. Each box from the element to the root paints its ground
   * under the result and then applies its opacity, so a translucent layer and
   * a box that fades with its text both count. `shapes` are the shapes that a
   * drawing paints under the element, the top one first.
   */
  function shownAt(el, paint, shapes) {
    let layer = paint;
    let under = shapes;
    for (let e = el; e; e = e.parentElement) {
      for (const shape of under)
        if (e.contains(shape)) layer = over(layer, shapeColour(shape, e));
      under = under.filter((shape) => !e.contains(shape));
      const cs = styleOf(e);
      // Only the outer element of a drawing has a CSS ground.
      const ground = e.ownerSVGElement ? null : rgba(cs.backgroundColor);
      layer = fade(over(layer, ground ?? CLEAR), Number(cs.opacity));
    }
    return over(layer, canvasColour()).slice(0, 3);
  }

  /* ---- Text ----------------------------------------------------------- */

  /** How much zoom, a transform or the viewBox of a drawing scales a text. */
  function scaleOf(el) {
    let scale = el.currentCSSZoom ?? 1;
    const area = (m) => Math.sqrt(Math.abs(m.a * m.d - m.b * m.c));
    for (let e = el; e; e = e.parentElement) {
      if (e instanceof SVGGraphicsElement) {
        const matrix = (e.closest("text") ?? e).getScreenCTM();
        // The matrix has the zoom of the drawing already.
        return matrix
          ? (scale / (e.currentCSSZoom ?? 1)) * area(matrix)
          : scale;
      }
      const cs = styleOf(e);
      if (cs.transform !== "none") scale *= area(new DOMMatrix(cs.transform));
      if (cs.scale !== "none") {
        const [x, y = x] = cs.scale.split(" ").map(Number);
        scale *= Math.sqrt(Math.abs(x * y));
      }
    }
    return scale;
  }
  /** The words that a form field shows, or "" for another element. */
  function fieldText(el) {
    if (el.tagName === "SELECT")
      return [...el.selectedOptions].map((option) => option.label).join(" ");
    const shows =
      el.tagName === "TEXTAREA" ||
      (el.tagName === "INPUT" &&
        !/^(checkbox|radio|range|color|image)$/.test(el.type));
    return shows ? el.value : "";
  }
  const wordsIn = (el) =>
    ownText(el)
      .map((node) => node.data)
      .join(" ");
  /** A transparent text that shows a background cut to its letters. */
  function paintsText(el, cs) {
    if (cs.backgroundClip.includes("text")) return true;
    for (let e = el; e; e = e.parentElement)
      if (styleOf(e).backgroundClip.includes("text")) return true;
    return false;
  }
  /** The text of a ::before or ::after, or "" when it is only a glyph. */
  function pseudoText(cs) {
    if (cs.display === "none" || cs.maskImage !== "none") return "";
    let text = "";
    // The part after a bare slash is alternative text, which does not show.
    for (const [token, quoted] of cs.content.matchAll(
      /url\([^)]*\)|"((?:[^"\\]|\\.)*)"|(?:counters?|attr)\([^)]*\)|\//g,
    )) {
      if (token.startsWith("url(")) continue;
      if (token === "/") break;
      text += quoted ?? token;
    }
    return hasWords(text) ? text : "";
  }

  /* ---- Broken words --------------------------------------------------- */

  // A run without white space. A space that does not break is part of it.
  const TOKEN = /(?:\S|[\u00a0\u202f\u2007\ufeff])+/g;
  // A sign, digits with separators, and a unit sign.
  const NUMBER =
    /(?:(?<![\p{L}\p{N}])[-+\u2212\u2013\u00b1~\u2248<>\u2264\u2265\p{Sc}]+|\p{Sc})?\p{Nd}+(?:[.,:'\u2019\u00a0\u202f\u2007]+\p{Nd}+)*(?:[\u00a0\u202f]?[%\u2030\u00b0\p{Sc}])?/gu;
  // A line can break between any two signs of these scripts.
  const JOINED =
    /^(?![\p{scx=Han}\p{scx=Hira}\p{scx=Kana}\p{scx=Hang}\p{scx=Thai}\p{scx=Laoo}\p{scx=Khmr}\p{scx=Mymr}])[\p{L}\p{M}\p{N}]$/u;
  /** Signs that take no room: a soft hyphen and the zero-width ones. */
  const UNSEEN = /[\u00ad\u200b-\u200d\u2060\ufeff]/g;
  /** The two of them that an author puts where a line can break. */
  const OPENED = /[\u00ad\u200b]/;

  const measured = document.createRange();
  function rectsIn(node, start, end) {
    measured.setStart(node, start);
    measured.setEnd(node, end);
    return [...measured.getClientRects()].filter((r) => r.width && r.height);
  }
  /** Two boxes that share most of their height, or width in vertical text. */
  function onOneLine(a, b, upright) {
    const [low, high, size] = upright
      ? ["left", "right", "width"]
      : ["top", "bottom", "height"];
    const shared = Math.min(a[high], b[high]) - Math.max(a[low], b[low]);
    return shared > Math.min(a[size], b[size]) / 2;
  }
  const wraps = (rects, upright) =>
    rects.some((r, i) => i && !onOneLine(rects[i - 1], r, upright));

  /**
   * Whether a line ends inside a word or a number of this token. A token that
   * is `whole` is one number, so it has no place for a break.
   */
  function breaksInside(node, start, token, upright, whole) {
    const numbers = [...token.matchAll(NUMBER)];
    const inNumber = (at) =>
      numbers.some(
        ({ 0: text, index }) => index < at && at < index + text.length,
      );
    let at = 0;
    let before = "";
    let line = null;
    for (const sign of token) {
      const rects = rectsIn(node, start + at, start + at + sign.length);
      const box = rects.at(-1);
      if (line && box && !onOneLine(line, box, upright)) {
        // A hyphen that the browser adds has its box with the sign after it.
        const hyphen = !onOneLine(rects[0], box, upright);
        const inWord = JOINED.test(before) && JOINED.test(sign);
        const inWhole = whole && !OPENED.test(before);
        if (!hyphen && (inWord || inNumber(at) || inWhole)) return true;
      }
      line = box ?? line;
      before = sign;
      at += sign.length;
    }
    return false;
  }
  /** The words and the numbers of the element's own text that a line breaks. */
  function brokenTokens(el) {
    if (el instanceof SVGElement) return [];
    const upright = !styleOf(el).writingMode.startsWith("horizontal");
    const broken = [];
    for (const node of ownText(el)) {
      // Most text is on one line, and then no token of it is broken.
      const lines = rectsIn(node, 0, node.length);
      if (!wraps(lines, upright)) continue;
      if (parked(el, joined(lines))) continue;
      for (const { 0: token, index } of node.data.matchAll(TOKEN)) {
        const end = index + token.length;
        if (!wraps(rectsIn(node, index, end), upright)) continue;
        const text = token.replace(UNSEEN, "");
        // Digits that only signs join are one number: a date or a range.
        const rest = text.replace(NUMBER, "");
        const number = rest !== text && rest.replace(/\p{P}/gu, "") === "";
        if (!number && [...text].length > limits.word) continue;
        if (breaksInside(node, index, token, upright, number))
          broken.push({ text, number });
      }
    }
    return broken;
  }

  /* ---- The checks ----------------------------------------------------- */

  const elements = [
    document.body,
    ...document.body.querySelectorAll("*"),
  ].filter((el) => !["SCRIPT", "STYLE"].includes(el.tagName) && visible(el));

  function audit() {
    const faults = [];
    const add = (check, el, value, limit) =>
      faults.push({
        check,
        element: describe(el),
        kind: kind(el),
        value,
        limit,
      });

    // The window is the state's own width: without a viewport meta element a
    // phone lays the page out at 980 px and then nothing is outside the root.
    const edge = root.clientWidth;
    const outside = [];
    for (const el of elements) {
      const boxes = [el.getBoundingClientRect(), ...textBoxes(el)].filter(
        (r) => r.width && r.height,
      );
      if (!boxes.length) continue;
      const box = joined(boxes);
      const left = box.left + scrollX;
      const right = box.right + scrollX;
      if ((right <= edge + 1 && left >= -1) || parked(el, box)) continue;
      // The first box that is outside explains the boxes in it. Its own
      // overflow holds its text, and never its own edges.
      if (outside.some((e) => e.contains(el))) continue;
      const own = el.getBoundingClientRect();
      const ownOut = own.right + scrollX > edge + 1 || own.left + scrollX < -1;
      if (holders(el).some((box) => box !== el || !ownOut)) continue;
      outside.push(el);
      add(
        "overflow",
        el,
        `from ${Math.round(left)} to ${Math.round(right)} px`,
        `0 to ${edge} px`,
      );
    }
    if (edge > width || (root.scrollWidth > edge && !outside.length))
      add(
        "overflow",
        root,
        `${Math.max(edge, root.scrollWidth)} px wide`,
        `${width} px`,
      );

    const judge = (el, cs, text, part = "") => {
      const size = parseFloat(cs.fontSize) * scaleOf(el);
      const svg = el instanceof SVGElement;
      const label = svg ? (el.closest("text") ?? el) : el;
      const floor = label.matches(tick) ? limits.tick : limits.text;
      if (size < floor - 0.05)
        add("type-floor", el, `${part}${round(size)} px`, `${floor} px`);
      // WCAG exempts an inactive control. A separator is decoration.
      if (el.closest(':disabled, [aria-disabled="true"]')) return;
      if (!svg && !hasWords(text)) return;
      const fill = rgba(svg ? cs.fill : cs.webkitTextFillColor);
      if (!fill || (fill[3] === 0 && paintsText(el, cs))) return;
      const paint = fade(fill, svg ? Number(cs.fillOpacity) : 1);
      // A ::before or ::after is a box of its own on the element, with its own
      // ground and opacity.
      const own = part ? (rgba(cs.backgroundColor) ?? CLEAR) : CLEAR;
      const boxed = (colour) =>
        part ? fade(over(colour, own), Number(cs.opacity)) : colour;
      const shapes = shapesBehind(el);
      const ground = shownAt(el, boxed(CLEAR), shapes);
      const shown = shownAt(el, boxed(paint), shapes);
      const large =
        size >= limits.large ||
        (size >= limits.largeBold - 0.01 && Number(cs.fontWeight) >= 700);
      const least = large ? limits.contrastLarge : limits.contrast;
      const ratio = contrast(shown, ground);
      if (ratio < least - 0.005)
        add("contrast", el, `${part}${ratio.toFixed(2)}:1`, `${least}:1`);
    };
    for (const el of elements) {
      const text = fieldText(el) || (textBoxes(el).length && wordsIn(el));
      if (text) judge(el, styleOf(el), text);
      for (const part of ["::before", "::after"]) {
        const cs = getComputedStyle(el, part);
        const generated = pseudoText(cs);
        if (generated) judge(el, cs, generated, `${part} `);
      }
    }

    if (phone) {
      const CONTROLS =
        "a[href], button, input, select, textarea, summary, [role=button], [role=link], [role=tab], [role=checkbox], [role=radio], [role=switch], [role=menuitem], [role=option], [role=slider], [role=combobox]";
      for (const el of document.querySelectorAll(CONTROLS)) {
        // A tap on the label of these also reaches the control.
        const parts = el.matches(
          "input[type=checkbox], input[type=radio], input[type=file]",
        )
          ? [el, ...el.labels]
          : [el];
        const shown = parts.filter(visible);
        const sizes = shown.map(tapArea).filter((area) => !parked(el, area));
        if (!sizes.length || inRunningText(el)) continue;
        const least = (size) => Math.min(size.width, size.height);
        const best = sizes.reduce((a, b) => (least(b) > least(a) ? b : a));
        if (least(best) < limits.touch - 0.05 && !tapsReach(shown))
          add(
            "touch",
            el,
            `${round(best.width)} by ${round(best.height)} px`,
            `${limits.touch} by ${limits.touch} px`,
          );
      }
    }
    for (const el of document.querySelectorAll("input, select, textarea")) {
      if (
        !visible(el) ||
        (el.tagName === "INPUT" &&
          /^(checkbox|radio|range|color|file|image|button|submit|reset|hidden)$/.test(
            el.type,
          ))
      )
        continue;
      const size = parseFloat(styleOf(el).fontSize) * scaleOf(el);
      if (size < limits.input - 0.05)
        add("input-size", el, `${round(size)} px`, `${limits.input} px`);
    }

    for (const el of elements) {
      const cut = cutText(el);
      if (cut) add("clipped", el, cut, "no part cut");
    }

    for (const el of elements) {
      const broken = brokenTokens(el);
      // The same value for each one, so the report counts them as one fault.
      const [first] = broken;
      const limit = first?.number
        ? "a number on one line"
        : `a word of ${limits.word} characters on one line`;
      broken.forEach(() => add("broken-word", el, first.text, limit));
    }
    return faults;
  }

  /** The box of a control with its children: an image in a link takes a tap. */
  function tapArea(el) {
    const boxes = [el, ...el.querySelectorAll("*")]
      .filter(visible)
      .map((e) => e.getBoundingClientRect())
      .filter((r) => r.width && r.height);
    const area = joined(boxes.length ? boxes : [el.getBoundingClientRect()]);
    return {
      ...area,
      width: area.right - area.left,
      height: area.bottom - area.top,
    };
  }
  /**
   * Whether a target of the full size around the centre of a part reaches the
   * control. A `::before` or `::after` can make the area larger than the box,
   * and a neighbour can take some of it.
   *
   * `elementFromPoint(x, y)` tests the whole pixel from x to x + 1. So the
   * control must be on top in the last pixel in each side of the target. It
   * must also be there, under a neighbour or not, half a pixel further out:
   * that is what 43 px does not reach.
   */
  function tapsReach(parts) {
    const half = limits.touch / 2;
    const own = (hit) => parts.some((part) => part.contains(hit));
    return parts.some((part) => {
      const moved = [];
      for (let e = part.parentElement; e; e = e.parentElement)
        moved.push([e, e.scrollLeft, e.scrollTop]);
      part.scrollIntoView({
        behavior: "instant",
        block: "center",
        inline: "center",
      });
      const r = part.getBoundingClientRect();
      const x = r.left + r.width / 2;
      const y = r.top + r.height / 2;
      const top = (...point) => own(document.elementFromPoint(...point));
      const near = (...point) => document.elementsFromPoint(...point).some(own);
      const reached =
        top(x - half, y) &&
        top(x + half - 1, y) &&
        top(x, y - half) &&
        top(x, y + half - 1) &&
        // A target can end at the edge of the window.
        near(Math.max(0, x - half - 0.5), y) &&
        near(x + half - 0.5, y) &&
        near(x, Math.max(0, y - half - 0.5)) &&
        near(x, y + half - 0.5);
      for (const [e, left, top] of moved)
        e.scrollTo({ left, top, behavior: "instant" });
      return reached;
    });
  }
  /** An inline link with other words beside it in the same block. */
  function inRunningText(el) {
    if (el.tagName !== "A" || styleOf(el).display !== "inline") return false;
    const blockOf = (e) => {
      while (styleOf(e).display === "inline") e = e.parentElement;
      return e;
    };
    const block = blockOf(el);
    const walk = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
    while (walk.nextNode()) {
      const parent = walk.currentNode.parentElement;
      if (
        hasWords(walk.currentNode.data) &&
        !parent.closest("a, button") &&
        blockOf(parent) === block &&
        visible(parent)
      )
        return true;
    }
    return false;
  }

  /** Where a box or the edge of a drawing cuts the element's own text. */
  function cutText(el) {
    const lines = textBoxes(el);
    if (!lines.length) return null;
    const svg = el instanceof SVGElement ? outerSvg(el) : null;
    const matrix = svg && (el.closest("text") ?? el).getScreenCTM();
    const turned = matrix && (Math.abs(matrix.b) > 0.01 || matrix.a < 0);
    const boxes = boxesAround(el).filter((box) => box === svg || holds(box));
    let worst = null;
    for (const line of lines) {
      // A line box has room over the capitals and under the descenders. A box
      // with a tight line height hides that room and no part of a letter.
      const slack = Math.min(line.width, line.height) * 0.1;
      const ink = turned
        ? {
            left: line.left + slack,
            right: line.right - slack,
            top: line.top + slack,
            bottom: line.bottom - slack,
          }
        : {
            left: line.left,
            right: line.right,
            top: line.top + line.height * 0.18,
            bottom: line.bottom - line.height * 0.1,
          };
      const open = { x: true, y: true };
      for (const box of boxes) {
        const cs = styleOf(box);
        const r = box.getBoundingClientRect();
        // The client sizes are from before zoom and transforms. An SVG element
        // has no offset size, and its rectangle serves.
        const kx = box.offsetWidth ? r.width / box.offsetWidth : 0;
        const ky = box.offsetHeight ? r.height / box.offsetHeight : 0;
        const left = r.left + (kx && box.clientLeft * kx);
        const top = r.top + (ky && box.clientTop * ky);
        const right = kx ? left + box.clientWidth * kx : r.right;
        const bottom = ky ? top + box.clientHeight * ky : r.bottom;
        // Text that a scroll brings into view is not cut.
        if (/auto|scroll/.test(cs.overflowX)) open.x = false;
        if (/auto|scroll/.test(cs.overflowY)) open.y = false;
        const hides = (overflow) => box === svg || overflow !== "visible";
        const over = [];
        if (open.x && hides(cs.overflowX))
          over.push(["left", left - ink.left], ["right", ink.right - right]);
        if (open.y && hides(cs.overflowY))
          over.push(["top", top - ink.top], ["bottom", ink.bottom - bottom]);
        for (const [side, by] of over)
          if (by > 1 && (!worst || by > worst.by)) worst = { side, by };
      }
    }
    return worst && `cut ${round(worst.by)} px at the ${worst.side}`;
  }

  /** Names each family that has no loaded face for plain Latin text. */
  async function missingFonts(families) {
    const faults = [];
    for (const family of families) {
      let faces = [];
      try {
        faces = await document.fonts.load(
          `16px ${JSON.stringify(family)}`,
          "Hamburg 123",
        );
      } catch {
        // A face that cannot load rejects. That is the fault itself.
      }
      if (faces.length && faces.every((face) => face.status === "loaded"))
        continue;
      const uses = (el) =>
        styleOf(el)
          .fontFamily.split(",")
          .some((name) => name.trim().replace(/^["']|["']$/g, "") === family);
      const el = elements.find((e) => ownText(e).length && uses(e)) ?? root;
      faults.push({
        check: "fonts",
        element: describe(el),
        kind: kind(el),
        value: `${family} did not load`,
        limit: "loaded",
      });
    }
    return faults;
  }

  /** The element that asked for a URL, or the root for a script or a style. */
  function askedFor(url) {
    const el = [
      ...document.querySelectorAll("[src], [srcset], [href], [data], [poster]"),
    ].find((e) =>
      [e.currentSrc, e.src, e.href, e.data, e.poster].some((value) => {
        const link = value?.baseVal ?? value;
        if (typeof link !== "string" || !link) return false;
        return URL.parse(link, document.baseURI)?.href === url;
      }),
    );
    return el ?? root;
  }
  /**
   * How far a reader can scroll. A page that is too wide makes a phone zoom
   * out, and then the root is higher than the lowest element. A box that
   * scrolls can hold elements that are lower than the root.
   */
  const pageHeight = () =>
    Math.min(
      root.scrollHeight,
      elements.reduce(
        (low, el) => Math.max(low, el.getBoundingClientRect().bottom),
        -Infinity,
      ) + scrollY,
    );
  /** The smallest element across the middle of a blank band. */
  function atBand({ top, height }) {
    const middle = top + height / 2;
    let best = root;
    let area = Infinity;
    for (const el of elements) {
      const r = el.getBoundingClientRect();
      const crosses =
        r.top + scrollY <= middle && r.bottom + scrollY >= middle && r.width;
      if (crosses && r.width * r.height <= area) {
        best = el;
        area = r.width * r.height;
      }
    }
    return describe(best);
  }

  return {
    audit,
    missingFonts,
    atBand,
    pageHeight,
    named: (url) => describe(askedFor(url)),
    violations: () => {
      const more = globalThis.pageCheckMoreViolations;
      return (globalThis.pageCheckViolations ?? [])
        .map((violation) => ({
          value: violation.value,
          element: describe(
            violation.target instanceof Element
              ? violation.target
              : askedFor(violation.url),
          ),
        }))
        .concat(more ? { value: `${more} more`, element: kind(root) } : []);
    },
  };
}
