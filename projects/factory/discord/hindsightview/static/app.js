(function () {
  "use strict";

  const SVG_NS = "http://www.w3.org/2000/svg";
  const apiBase = (document.body.dataset.base || "") + "/api";
  const shownChannels = document.body.dataset.channels || "";

  const state = {
    tab: "memories", // memories | entities | documents
    mode: "filter", // filter | recall
    q: "",
    type: "all", // all | world | experience | observation | remembered
    channel: "all",
    entityId: "",
    entityLabel: "",
    documentId: "",
    expanded: new Set(),
    channels: new Set(),
    channelNames: {},

    stats: null,
    memories: [],
    memoriesTotal: 0,
    memoriesOffset: 0,
    memoriesLoading: false,
    memoriesError: "",

    recallQuery: "",
    recallResults: [],
    recallRan: false,
    recallLoading: false,
    recallError: "",

    entities: [],
    entitiesTotal: 0,
    entitiesOffset: 0,
    entitiesLoaded: false,
    entitiesLoading: false,
    entitiesError: "",
    entityNameToId: new Map(),

    documents: [],
    documentsTotal: 0,
    documentsOffset: 0,
    documentsLoaded: false,
    documentsLoading: false,
    documentsError: "",
  };

  const elSummaryClaim = document.getElementById("summary-claim");
  const elSummaryMeta = document.getElementById("summary-meta");
  const elSummaryBarWrap = document.getElementById("summary-bar-wrap");
  const elSummaryBar = document.getElementById("summary-bar");
  const elStatWorld = document.getElementById("stat-world");
  const elStatExp = document.getElementById("stat-exp");
  const elStatObs = document.getElementById("stat-obs");

  const elSearchForm = document.getElementById("search-form");
  const elQ = document.getElementById("q");
  const elRecallSubmit = document.getElementById("recall-submit");
  const elModeFilter = document.getElementById("mode-filter");
  const elModeRecall = document.getElementById("mode-recall");
  const elModeHint = document.getElementById("mode-hint");

  const elCntMemories = document.getElementById("cnt-memories");
  const elCntEntities = document.getElementById("cnt-entities"); // Admins only.
  const elCntDocs = document.getElementById("cnt-docs");

  const elFilters = document.getElementById("memory-filters");
  const elChannelSelect = document.getElementById("channel-select");
  const elEntityChip = document.getElementById("entity-chip");
  const elEntityChipText = document.getElementById("entity-chip-text");
  const elClearEntity = document.getElementById("clear-entity");
  const elDocChip = document.getElementById("doc-chip");
  const elDocChipText = document.getElementById("doc-chip-text");
  const elClearDoc = document.getElementById("clear-doc");

  const elContent = document.getElementById("content");
  const elPager = document.getElementById("pager");
  const elLoadMore = document.getElementById("load-more");
  const elPagerMeta = document.getElementById("pager-meta");

  let filterTimer = null;
  let memoriesReqSeq = 0;

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function svgEl(tag, attrs) {
    const node = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs)) {
      node.setAttribute(k, String(v));
    }
    return node;
  }

  function errorBox(text) {
    const box = el("aside", "callout");
    box.dataset.tone = "warn";
    box.appendChild(el("p", "", text));
    return box;
  }

  function clear(node) {
    while (node.firstChild) {
      node.removeChild(node.firstChild);
    }
  }

  function formatDate(raw) {
    if (!raw) return "";
    const d = new Date(raw);
    if (Number.isNaN(d.getTime())) return raw;
    return d.toISOString().replace("T", " ").slice(0, 16) + " UTC";
  }

  function typeMeta(t) {
    if (t === "observation") return { label: "Observation", cls: "swatch-obs" };
    if (t === "experience") return { label: "Experience", cls: "swatch-exp" };
    return { label: "World fact", cls: "swatch-world" };
  }

  async function fetchJSON(path) {
    const resp = await fetch(apiBase + path, {
      method: "GET",
      headers: { Accept: "application/json" },
      credentials: "same-origin",
    });
    let payload = null;
    try {
      payload = await resp.json();
    } catch (_err) {
      payload = null;
    }
    if (!resp.ok) {
      const msg =
        (payload && payload.error) || "Request failed (" + resp.status + ")";
      const err = new Error(msg);
      err.status = resp.status;
      throw err;
    }
    return payload;
  }

  function channelLabel(id) {
    if (!id) return "";
    const name = state.channelNames[id];
    return name ? "#" + name : "channel:" + id;
  }

  function rebuildChannelSelect() {
    const prev = state.channel;
    const sorted = Array.from(state.channels).sort((a, b) =>
      channelLabel(a).localeCompare(channelLabel(b), undefined, {
        sensitivity: "base",
      }),
    );
    clear(elChannelSelect);
    const allOpt = el("option", "", shownChannels);
    allOpt.value = "all";
    elChannelSelect.appendChild(allOpt);
    for (const ch of sorted) {
      const opt = el("option", "", channelLabel(ch));
      opt.value = ch;
      elChannelSelect.appendChild(opt);
    }
    elChannelSelect.value = state.channels.has(prev) ? prev : "all";
  }

  function recordChannels(items) {
    let added = false;
    for (const item of items) {
      if (item.channel_id && !state.channels.has(item.channel_id)) {
        state.channels.add(item.channel_id);
        added = true;
      }
    }
    if (added) {
      rebuildChannelSelect();
    }
  }

  function renderStats() {
    const s = state.stats;
    if (!s) return;
    const by = s.nodes_by_fact_type || {};
    const world = by.world || 0;
    const exp = by.experience || 0;
    const obs = by.observation || 0;
    const total = s.total_memories || world + exp + obs;

    if (s.empty || total === 0) {
      elSummaryClaim.textContent = "No stored memories in these channels yet";
    } else {
      const parts = [
        total.toLocaleString() +
          " stored " +
          (total === 1 ? "memory" : "memories"),
      ];
      if (s.total_documents > 0) {
        parts.push(
          s.total_documents.toLocaleString() +
            " " +
            (s.total_documents === 1 ? "document" : "documents"),
        );
      }
      if (s.total_entities > 0) {
        parts.push(
          s.total_entities.toLocaleString() +
            " " +
            (s.total_entities === 1 ? "entity" : "entities"),
        );
      }
      elSummaryClaim.textContent = parts.join(" · ");
    }

    if (s.last_updated) {
      elSummaryMeta.textContent =
        "Updated " + formatDate(s.last_updated) + " · " + shownChannels;
    } else {
      elSummaryMeta.textContent = shownChannels;
    }

    const denom = world + exp + obs;
    const pct = (n) => (denom > 0 ? Math.round((n / denom) * 100) + "%" : "0%");
    elStatWorld.textContent = world.toLocaleString() + " (" + pct(world) + ")";
    elStatExp.textContent = exp.toLocaleString() + " (" + pct(exp) + ")";
    elStatObs.textContent = obs.toLocaleString() + " (" + pct(obs) + ")";

    clear(elSummaryBar);
    if (denom > 0) {
      const segs = [
        { n: world, cls: "seg-world" },
        { n: exp, cls: "seg-exp" },
        { n: obs, cls: "seg-obs" },
      ].filter((x) => x.n > 0);
      const gap = segs.length > 1 ? 4 : 0;
      const avail = 1000 - gap * (segs.length - 1);
      let x = 0;
      for (const seg of segs) {
        const w = Math.max(4, Math.round((seg.n / denom) * avail));
        elSummaryBar.appendChild(
          svgEl("rect", { x: x, y: 0, width: w, height: 8, class: seg.cls }),
        );
        x += w + gap;
      }
    }
    elSummaryBarWrap.setAttribute(
      "aria-label",
      world + " world facts, " + exp + " experiences, " + obs + " observations",
    );

    if (s.total_memories > 0 || s.empty) {
      elCntMemories.textContent = String(total);
    }
    if (s.total_entities > 0) {
      elCntEntities.textContent = String(s.total_entities);
    }
    if (s.total_documents > 0) {
      elCntDocs.textContent = String(s.total_documents);
    }
  }

  async function loadStats() {
    try {
      state.stats = await fetchJSON("/stats");
      if (
        state.stats &&
        state.stats.channels &&
        typeof state.stats.channels === "object"
      ) {
        state.channelNames = state.stats.channels;
        rebuildChannelSelect();
      }
      renderStats();
      render();
    } catch (err) {
      elSummaryClaim.textContent = "Memory bank statistics unavailable";
      elSummaryMeta.textContent = err.message;
    }
  }

  async function loadMemories(append) {
    const seq = ++memoriesReqSeq;
    const offset = append ? state.memoriesOffset : 0;
    state.memoriesLoading = true;
    state.memoriesError = "";
    if (!append) {
      state.memories = [];
      state.memoriesOffset = 0;
    }
    render();

    const params = new URLSearchParams();
    params.set("limit", "50");
    params.set("offset", String(offset));
    if (state.type !== "all" && state.type !== "remembered") {
      params.set("type", state.type);
    }
    if (state.q.trim()) {
      params.set("q", state.q.trim());
    }
    if (state.entityId) {
      params.set("entity_id", state.entityId);
    }
    if (state.documentId) {
      params.set("document_id", state.documentId);
    }

    try {
      const page = await fetchJSON("/memories?" + params.toString());
      if (seq !== memoriesReqSeq) return;
      const items = Array.isArray(page.items) ? page.items : [];
      state.memories = append ? state.memories.concat(items) : items;
      state.memoriesTotal =
        typeof page.total === "number" ? page.total : state.memories.length;
      state.memoriesOffset = offset + items.length;
      recordChannels(items);
      elCntMemories.textContent = String(state.memoriesTotal);
    } catch (err) {
      if (seq !== memoriesReqSeq) return;
      state.memoriesError = err.message;
    } finally {
      if (seq === memoriesReqSeq) {
        state.memoriesLoading = false;
        render();
      }
    }
  }

  async function runRecall() {
    const q = state.q.trim();
    if (!q) {
      state.recallRan = false;
      state.recallResults = [];
      state.recallError = "";
      render();
      return;
    }
    state.recallLoading = true;
    state.recallError = "";
    state.recallRan = true;
    state.recallQuery = q;
    render();
    try {
      const res = await fetchJSON("/recall?q=" + encodeURIComponent(q));
      const items = Array.isArray(res.results) ? res.results : [];
      state.recallResults = items;
      recordChannels(items);
    } catch (err) {
      state.recallError = err.message;
      state.recallResults = [];
    } finally {
      state.recallLoading = false;
      render();
    }
  }

  async function loadEntities(append) {
    const offset = append ? state.entitiesOffset : 0;
    state.entitiesLoading = true;
    state.entitiesError = "";
    render();
    try {
      const page = await fetchJSON("/entities?limit=100&offset=" + offset);
      const items = Array.isArray(page.items) ? page.items : [];
      state.entities = append ? state.entities.concat(items) : items;
      state.entitiesTotal =
        typeof page.total === "number" ? page.total : state.entities.length;
      state.entitiesOffset = offset + items.length;
      state.entitiesLoaded = true;
      for (const ent of items) {
        if (ent.name && ent.id) {
          state.entityNameToId.set(ent.name, ent.id);
        }
      }
      elCntEntities.textContent = String(state.entitiesTotal);
    } catch (err) {
      state.entitiesError = err.message;
    } finally {
      state.entitiesLoading = false;
      render();
    }
  }

  async function loadDocuments(append) {
    const offset = append ? state.documentsOffset : 0;
    state.documentsLoading = true;
    state.documentsError = "";
    render();
    try {
      const page = await fetchJSON("/documents?limit=50&offset=" + offset);
      const items = Array.isArray(page.items) ? page.items : [];
      state.documents = append ? state.documents.concat(items) : items;
      state.documentsTotal =
        typeof page.total === "number" ? page.total : state.documents.length;
      state.documentsOffset = offset + items.length;
      state.documentsLoaded = true;
      recordChannels(items);
      elCntDocs.textContent = String(state.documentsTotal);
    } catch (err) {
      state.documentsError = err.message;
    } finally {
      state.documentsLoading = false;
      render();
    }
  }

  function applyClientFilters(list) {
    return list.filter((m) => {
      if (state.type === "remembered" && !m.remembered) return false;
      if (
        state.mode === "recall" &&
        state.type !== "all" &&
        state.type !== "remembered"
      ) {
        if (m.type !== state.type) return false;
      }
      if (state.channel !== "all" && m.channel_id !== state.channel)
        return false;
      if (state.entityLabel && !state.entityId) {
        const ents = Array.isArray(m.entities) ? m.entities : [];
        if (!ents.includes(state.entityLabel)) return false;
      }
      return true;
    });
  }

  function buildMemoryRow(m) {
    const meta = typeMeta(m.type);
    const expanded = state.expanded.has(m.id);

    const row = el("article", "mem-row");

    const head = el("div", "mem-head");
    const typeSpan = el("span", "mem-type");
    typeSpan.appendChild(el("span", "swatch " + meta.cls));
    typeSpan.appendChild(document.createTextNode(meta.label));
    if (m.remembered) {
      typeSpan.appendChild(el("span", "mem-badge", "· Remembered"));
    }
    head.appendChild(typeSpan);

    const metaSpan = el("span", "mem-meta");
    if (typeof m.score === "number") {
      metaSpan.appendChild(el("span", "score", "score " + m.score.toFixed(2)));
    }
    if (m.channel_id) {
      const chSpan = el(
        "span",
        state.channelNames[m.channel_id] ? "" : "mono",
        channelLabel(m.channel_id),
      );
      chSpan.title = "channel:" + m.channel_id;
      metaSpan.appendChild(chSpan);
    }
    const when = formatDate(m.date || m.created_at);
    if (when) {
      metaSpan.appendChild(el("span", "", when));
    }
    head.appendChild(metaSpan);
    row.appendChild(head);

    row.appendChild(el("p", "mem-text", m.text || "(empty memory)"));

    const foot = el("div", "mem-foot");
    const entities = Array.isArray(m.entities) ? m.entities : [];
    if (entities.length > 0) {
      foot.appendChild(el("span", "", "Entities:"));
      for (const name of entities) {
        const btn = el("button", "entity-link", name);
        btn.type = "button";
        btn.addEventListener("click", () =>
          selectEntity(state.entityNameToId.get(name) || "", name),
        );
        foot.appendChild(btn);
      }
    }

    const toggle = el(
      "button",
      "details-toggle",
      expanded ? "Hide details" : "Details",
    );
    toggle.type = "button";
    toggle.setAttribute("aria-expanded", String(expanded));
    toggle.addEventListener("click", () => {
      if (state.expanded.has(m.id)) {
        state.expanded.delete(m.id);
      } else {
        state.expanded.add(m.id);
      }
      render();
    });
    foot.appendChild(toggle);
    row.appendChild(foot);

    if (expanded) {
      const dl = el("dl", "provenance");
      const pairs = [
        ["memory_id", m.id || "—"],
        ["document_id", m.document_id || "—"],
        [
          "tags",
          Array.isArray(m.tags) && m.tags.length > 0 ? m.tags.join(", ") : "—",
        ],
      ];
      if (m.context) pairs.push(["context", m.context]);
      if (m.state) pairs.push(["state", m.state]);
      for (const [k, v] of pairs) {
        dl.appendChild(el("dt", "", k));
        dl.appendChild(el("dd", "", v));
      }
      row.appendChild(dl);
    }

    return row;
  }

  function renderMemoriesTab() {
    if (state.mode === "recall") {
      if (state.recallLoading) {
        elContent.appendChild(
          el("div", "status-msg", "Running semantic recall…"),
        );
        return;
      }
      if (state.recallError) {
        elContent.appendChild(errorBox(state.recallError));
        return;
      }
      if (!state.recallRan) {
        elContent.appendChild(
          el(
            "div",
            "status-msg",
            "Enter a question above and press Enter or Run recall to see what it finds in these channels.",
          ),
        );
        return;
      }
      const items = applyClientFilters(state.recallResults);
      if (items.length === 0) {
        elContent.appendChild(
          el(
            "div",
            "status-msg",
            'No memories recalled for "' + state.recallQuery + '".',
          ),
        );
        return;
      }
      for (const m of items) {
        elContent.appendChild(buildMemoryRow(m));
      }
      return;
    }

    if (state.memoriesError) {
      elContent.appendChild(errorBox(state.memoriesError));
      return;
    }
    if (state.memoriesLoading && state.memories.length === 0) {
      elContent.appendChild(el("div", "status-msg", "Loading memories…"));
      return;
    }
    const items = applyClientFilters(state.memories);
    if (items.length === 0) {
      elContent.appendChild(
        el("div", "status-msg", "No stored memories match the current filter."),
      );
      return;
    }
    for (const m of items) {
      elContent.appendChild(buildMemoryRow(m));
    }
  }

  function renderEntitiesTab() {
    if (state.entitiesError) {
      elContent.appendChild(errorBox(state.entitiesError));
      return;
    }
    if (state.entitiesLoading && state.entities.length === 0) {
      elContent.appendChild(el("div", "status-msg", "Loading entities…"));
      return;
    }
    const q = state.q.trim().toLowerCase();
    const list = state.entities.filter((e) => {
      if (!q) return true;
      return (
        (e.name || "").toLowerCase().includes(q) ||
        (e.kind || "").toLowerCase().includes(q) ||
        (e.description || "").toLowerCase().includes(q)
      );
    });
    if (list.length === 0) {
      elContent.appendChild(
        el("div", "status-msg", "No extracted entities found."),
      );
      return;
    }
    const maxMentions = Math.max(1, ...list.map((e) => e.mention_count || 0));
    for (const ent of list) {
      const btn = el("button", "entity-row");
      btn.type = "button";
      btn.addEventListener("click", () => selectEntity(ent.id, ent.name));

      const left = el("span");
      left.appendChild(el("span", "entity-name", ent.name));
      const subParts = [];
      if (ent.kind) subParts.push(ent.kind);
      if (ent.description) subParts.push(ent.description);
      if (subParts.length > 0) {
        left.appendChild(el("span", "entity-sub", subParts.join(" · ")));
      }
      btn.appendChild(left);

      const barWrap = el("span", "entity-bar-wrap");
      barWrap.setAttribute("aria-hidden", "true");
      const svg = svgEl("svg", {
        viewBox: "0 0 1000 6",
        preserveAspectRatio: "none",
        class: "bar-svg",
      });
      const w = Math.max(
        20,
        Math.round(((ent.mention_count || 0) / maxMentions) * 1000),
      );
      svg.appendChild(
        svgEl("rect", {
          x: 0,
          y: 0,
          width: w,
          height: 6,
          class: "entity-bar-rect",
        }),
      );
      barWrap.appendChild(svg);
      btn.appendChild(barWrap);

      const countText =
        ent.mention_count > 0
          ? ent.mention_count.toLocaleString() +
            " " +
            (ent.mention_count === 1 ? "mention" : "mentions")
          : "—";
      btn.appendChild(el("span", "entity-count", countText));

      elContent.appendChild(btn);
    }
  }

  function renderDocumentsTab() {
    if (state.documentsError) {
      elContent.appendChild(errorBox(state.documentsError));
      return;
    }
    if (state.documentsLoading && state.documents.length === 0) {
      elContent.appendChild(el("div", "status-msg", "Loading documents…"));
      return;
    }
    const q = state.q.trim().toLowerCase();
    const list = state.documents.filter((d) => {
      if (!q) return true;
      return (
        (d.id || "").toLowerCase().includes(q) ||
        (d.channel_id || "").toLowerCase().includes(q) ||
        channelLabel(d.channel_id).toLowerCase().includes(q) ||
        (d.kind || "").toLowerCase().includes(q)
      );
    });
    if (list.length === 0) {
      elContent.appendChild(
        el("div", "status-msg", "No ingested documents found."),
      );
      return;
    }
    for (const doc of list) {
      const row = el("button", "doc-row");
      row.type = "button";
      row.addEventListener("click", () => selectDocument(doc.id));

      row.appendChild(el("span", "doc-id", doc.id));
      const metaParts = [];
      if (doc.kind) metaParts.push(doc.kind);
      if (doc.channel_id) metaParts.push(channelLabel(doc.channel_id));
      if (doc.memory_unit_count > 0) {
        metaParts.push(
          doc.memory_unit_count.toLocaleString() +
            " " +
            (doc.memory_unit_count === 1 ? "fact" : "facts"),
        );
      }
      const when = formatDate(doc.updated_at || doc.created_at);
      if (when) metaParts.push(when);
      row.appendChild(el("span", "doc-meta", metaParts.join(" · ")));

      elContent.appendChild(row);
    }
  }

  function renderPager() {
    let loaded = 0;
    let total = 0;
    let loading = false;
    if (state.tab === "memories" && state.mode === "filter") {
      loaded = state.memories.length;
      total = state.memoriesTotal;
      loading = state.memoriesLoading;
    } else if (state.tab === "entities") {
      loaded = state.entities.length;
      total = state.entitiesTotal;
      loading = state.entitiesLoading;
    } else if (state.tab === "documents") {
      loaded = state.documents.length;
      total = state.documentsTotal;
      loading = state.documentsLoading;
    }
    if (total > loaded && loaded > 0) {
      elPager.hidden = false;
      elLoadMore.disabled = loading;
      elLoadMore.textContent = loading ? "Loading…" : "Load more";
      elPagerMeta.textContent =
        "Showing " + loaded.toLocaleString() + " of " + total.toLocaleString();
    } else {
      elPager.hidden = true;
    }
  }

  function render() {
    elModeFilter.setAttribute("aria-pressed", String(state.mode === "filter"));
    elModeRecall.setAttribute("aria-pressed", String(state.mode === "recall"));
    elRecallSubmit.hidden = state.mode !== "recall";
    elRecallSubmit.disabled = state.recallLoading;

    clear(elModeHint);
    if (state.mode === "recall") {
      elModeHint.appendChild(document.createTextNode("Test recall runs "));
      elModeHint.appendChild(el("span", "mono", "POST /memories/recall"));
      elModeHint.appendChild(
        document.createTextNode(
          " on submit to show what a question finds in these channels (rate-limited per server).",
        ),
      );
    } else {
      elModeHint.appendChild(document.createTextNode("Filter reads "));
      elModeHint.appendChild(el("span", "mono", "GET /memories/list"));
      elModeHint.appendChild(
        document.createTextNode(" directly (substring match, no model call)."),
      );
    }

    document.querySelectorAll(".tab").forEach((btn) => {
      btn.setAttribute("aria-selected", String(btn.dataset.tab === state.tab));
    });
    document.querySelectorAll(".filter-btn").forEach((btn) => {
      btn.setAttribute("aria-pressed", String(btn.dataset.type === state.type));
    });

    elFilters.hidden = state.tab !== "memories";

    if (state.entityLabel) {
      elEntityChip.hidden = false;
      elEntityChipText.textContent = "Entity: " + state.entityLabel;
    } else {
      elEntityChip.hidden = true;
    }
    if (state.documentId) {
      elDocChip.hidden = false;
      elDocChipText.textContent = "Document: " + state.documentId;
    } else {
      elDocChip.hidden = true;
    }

    clear(elContent);
    if (state.tab === "memories") {
      renderMemoriesTab();
    } else if (state.tab === "entities") {
      renderEntitiesTab();
    } else {
      renderDocumentsTab();
    }
    renderPager();
  }

  function selectEntity(id, name) {
    state.entityId = id || "";
    state.entityLabel = name || id || "";
    state.tab = "memories";
    if (state.mode === "recall") {
      state.mode = "filter";
    }
    loadMemories(false);
  }

  function selectDocument(docId) {
    state.documentId = docId || "";
    state.tab = "memories";
    if (state.mode === "recall") {
      state.mode = "filter";
    }
    loadMemories(false);
  }

  // Event bindings
  elSearchForm.addEventListener("submit", (e) => {
    e.preventDefault();
    state.q = elQ.value;
    if (state.mode === "recall") {
      state.tab = "memories";
      runRecall();
    } else if (state.tab === "memories") {
      loadMemories(false);
    } else {
      render();
    }
  });

  elQ.addEventListener("input", (e) => {
    state.q = e.target.value;
    if (state.mode === "recall") {
      return;
    }
    if (state.tab === "memories") {
      if (filterTimer) window.clearTimeout(filterTimer);
      filterTimer = window.setTimeout(() => loadMemories(false), 250);
    } else {
      render();
    }
  });

  elModeFilter.addEventListener("click", () => {
    if (state.mode === "filter") return;
    state.mode = "filter";
    loadMemories(false);
  });

  elModeRecall.addEventListener("click", () => {
    if (state.mode === "recall") return;
    state.mode = "recall";
    state.tab = "memories";
    render();
    elQ.focus();
  });

  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.tab = btn.dataset.tab;
      if (
        state.tab === "entities" &&
        !state.entitiesLoaded &&
        !state.entitiesLoading
      ) {
        loadEntities(false);
      } else if (
        state.tab === "documents" &&
        !state.documentsLoaded &&
        !state.documentsLoading
      ) {
        loadDocuments(false);
      } else {
        render();
      }
    });
  });

  document.querySelectorAll(".filter-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      const next = btn.dataset.type;
      if (state.type === next) return;
      state.type = next;
      if (state.mode === "filter") {
        loadMemories(false);
      } else {
        render();
      }
    });
  });

  elChannelSelect.addEventListener("change", (e) => {
    state.channel = e.target.value;
    render();
  });

  elClearEntity.addEventListener("click", () => {
    state.entityId = "";
    state.entityLabel = "";
    if (state.mode === "filter") {
      loadMemories(false);
    } else {
      render();
    }
  });

  elClearDoc.addEventListener("click", () => {
    state.documentId = "";
    if (state.mode === "filter") {
      loadMemories(false);
    } else {
      render();
    }
  });

  elLoadMore.addEventListener("click", () => {
    if (state.tab === "memories" && state.mode === "filter") {
      loadMemories(true);
    } else if (state.tab === "entities") {
      loadEntities(true);
    } else if (state.tab === "documents") {
      loadDocuments(true);
    }
  });

  // Initial load: stats + memories + entities index in parallel so entity clicks resolve IDs.
  render();
  loadStats();
  loadMemories(false);
  if (elCntEntities) {
    loadEntities(false);
  }
})();
