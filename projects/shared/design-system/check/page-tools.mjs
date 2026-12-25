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
  /** The opacity of an element up to, and without, a box that holds `stop`. */
  function opacityBelow(el, stop) {
    let value = 1;
    for (let e = el; e && !(stop && e.contains(stop)); e = e.parentElement)
      value *= Number(styleOf(e).opacity);
    return value;
  }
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
  /** The last opaque shape that the drawing paints under the text's centre. */
  function shapeBehind(el) {
    const svg = outerSvg(el);
    if (!shapesOf.has(svg))
      shapesOf.set(
        svg,
        [
          ...svg.querySelectorAll("rect, circle, ellipse, path, polygon"),
        ].filter((shape) => {
          const cs = styleOf(shape);
          const fill = rgba(cs.fill);
          return (
            fill &&
            fill[3] * Number(cs.fillOpacity) * opacityBelow(shape, svg) >
              0.99 &&
            visible(shape)
          );
        }),
      );
    const r = el.getBoundingClientRect();
    const centre = new DOMPoint(r.x + r.width / 2, r.y + r.height / 2);
    return shapesOf.get(svg).findLast((shape) => {
      const before =
        shape.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING;
      const matrix = before && shape.getScreenCTM();
      return (
        matrix && shape.isPointInFill(centre.matrixTransform(matrix.inverse()))
      );
    });
  }
  /**
   * The colour that the page shows at an element, with `paint` on it or with
   * nothing on it. Each box from the element to the root paints its ground
   * under the result and then applies its opacity, so a translucent layer and
   * a box that fades with its text both count. `shape` is the opaque shape
   * that a drawing paints under the element.
   */
  function shownAt(el, paint, shape) {
    let layer = paint;
    let under = shape;
    for (let e = el; e; e = e.parentElement) {
      if (under && e.contains(under)) {
        const [r, g, b] = rgba(styleOf(under).fill);
        layer = over(layer, [r, g, b, 1]);
        under = null;
      }
      const cs = styleOf(e);
      // Only the outer element of a drawing has a CSS ground.
      const ground = e.ownerSVGElement ? null : rgba(cs.backgroundColor);
      layer = fade(over(layer, ground ?? CLEAR), Number(cs.opacity));
    }
    return over(layer, canvasColour()).slice(0, 3);
  }

  /* ---- Text ----------------------------------------------------------- */

  /** How much a transform or the viewBox of a drawing scales the element. */
  function scaleOf(el) {
    let scale = 1;
    const area = (m) => Math.sqrt(Math.abs(m.a * m.d - m.b * m.c));
    for (let e = el; e; e = e.parentElement) {
      if (e instanceof SVGGraphicsElement) {
        const matrix = (e.closest("text") ?? e).getScreenCTM();
        return matrix ? scale * area(matrix) : scale;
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
      const left = Math.min(...boxes.map((r) => r.left)) + scrollX;
      const right = Math.max(...boxes.map((r) => r.right)) + scrollX;
      if (right <= edge + 1 && left >= -1) continue;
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

    const judge = (el, cs, part = "") => {
      const size = parseFloat(cs.fontSize) * scaleOf(el);
      const svg = el instanceof SVGElement;
      const label = svg ? (el.closest("text") ?? el) : el;
      const floor = label.matches(tick) ? limits.tick : limits.text;
      if (size < floor - 0.05)
        add("type-floor", el, `${part}${round(size)} px`, `${floor} px`);
      const fill = rgba(svg ? cs.fill : cs.webkitTextFillColor);
      if (!fill) return;
      const paint = fade(fill, svg ? Number(cs.fillOpacity) : 1);
      // A ::before or ::after is a box of its own on the element, with its own
      // ground and opacity.
      const own = part ? (rgba(cs.backgroundColor) ?? CLEAR) : CLEAR;
      const boxed = (colour) =>
        part ? fade(over(colour, own), Number(cs.opacity)) : colour;
      const shape = svg ? shapeBehind(el) : null;
      const ground = shownAt(el, boxed(CLEAR), shape);
      const shown = shownAt(el, boxed(paint), shape);
      const large =
        size >= limits.large ||
        (size >= limits.largeBold - 0.01 && Number(cs.fontWeight) >= 700);
      const least = large ? limits.contrastLarge : limits.contrast;
      const ratio = contrast(shown, ground);
      if (ratio < least - 0.005)
        add("contrast", el, `${part}${ratio.toFixed(2)}:1`, `${least}:1`);
    };
    for (const el of elements) {
      const field =
        el.tagName === "SELECT" ||
        (el.tagName === "INPUT" &&
          !/^(checkbox|radio|range|color|image)$/.test(el.type) &&
          el.value);
      if (field || textBoxes(el).length) judge(el, styleOf(el));
      for (const part of ["::before", "::after"]) {
        const cs = getComputedStyle(el, part);
        if (pseudoText(cs)) judge(el, cs, `${part} `);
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
        const sizes = parts.filter(visible).map(tapArea);
        if (!sizes.length || inRunningText(el)) continue;
        const least = (size) => Math.min(size.width, size.height);
        const best = sizes.reduce((a, b) => (least(b) > least(a) ? b : a));
        if (least(best) < limits.touch - 0.05)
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
    return faults;
  }

  /** The box of a control with its children: an image in a link takes a tap. */
  function tapArea(el) {
    const boxes = [el, ...el.querySelectorAll("*")]
      .filter(visible)
      .map((e) => e.getBoundingClientRect())
      .filter((r) => r.width && r.height);
    if (!boxes.length) return { width: 0, height: 0 };
    const side = (name, pick) => pick(...boxes.map((r) => r[name]));
    return {
      width: side("right", Math.max) - side("left", Math.min),
      height: side("bottom", Math.max) - side("top", Math.min),
    };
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
        const left = r.left + (box.clientLeft || 0);
        const top = r.top + (box.clientTop || 0);
        const right = box.clientWidth ? left + box.clientWidth : r.right;
        const bottom = box.clientHeight ? top + box.clientHeight : r.bottom;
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
   * The bottom of the lowest element. A page that is too wide makes a phone
   * zoom out, and then the screenshot goes on below the page.
   */
  const contentEnd = () =>
    Math.max(...elements.map((el) => el.getBoundingClientRect().bottom)) +
    scrollY;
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
    contentEnd,
    named: (url) => describe(askedFor(url)),
    violations: () =>
      (globalThis.pageCheckViolations ?? []).map((violation) => ({
        value: violation.value,
        element: describe(
          violation.target instanceof Element
            ? violation.target
            : askedFor(violation.url),
        ),
      })),
  };
}
