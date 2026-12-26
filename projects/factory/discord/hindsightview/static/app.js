(function () {
  "use strict";

  const page = document.body.dataset;
  const apiBase = (page.base || "") + "/api";
  const admin = "admin" in page;
  // The page says that its lists do not have every channel.
  const partial = "partial" in page;

  /** The most rows of one read, and the last place where a read can start. */
  const MAX_ROWS = 200;
  const MAX_OFFSET = 10000;
  const TIME_LIMIT = 15000; // Milliseconds.
  // The server itself waits 30 seconds for the answer to a question.
  const QUESTION_LIMIT = 35000;

  // "Hindsight is 20/20" (arXiv 2512.12818) has the meanings of the kinds.
  const KINDS = {
    all: { one: "memory", many: "memories" },
    world: {
      name: "Fact",
      means: "Something about the world, such as a person, a plan or an event.",
      one: "fact",
      many: "facts",
    },
    experience: {
      name: "By Bosun",
      means: "Something that Bosun itself said or did.",
      one: "memory by Bosun",
      many: "memories by Bosun",
    },
    observation: {
      name: "Summary",
      means: "Bosun put this together from more than one memory.",
      one: "summary",
      many: "summaries",
    },
  };

  const REASONS = {
    source: "The source has a fault.",
    timeout: "The source did not answer in time.",
    offline: "This device is offline.",
    signin: "Your sign-in ended.",
    channels:
      "The page does not know which channels are open to every member. It shows no memories without that list.",
  };

  /** A list of the store: what the page has of it, and its last read. */
  const newList = (path) => ({
    path,
    params: {},
    rows: [],
    total: 0,
    next: 0, // Where the next read starts.
    loaded: false,
    loading: false,
    failure: null,
    asked: 0, // The number of the last read. An older answer has no effect.
  });
  const memories = newList("/memories");
  const names = newList("/entities");
  const days = newList("/documents");
  const lists = { memories, names, days };

  const count = { stats: null, failure: null, asked: 0 };
  const question = {
    text: "",
    rows: [],
    loaded: false,
    loading: false,
    failure: null,
    asked: 0,
  };

  const state = {
    tab: "memories", // memories | names | days
    asking: false, // The field takes a question, and no search.
    q: "",
    type: "all", // A key of KINDS.
    channel: "all",
    name: null, // { id, name }
    day: "", // The id of a document.
    expanded: new Set(),
    channels: new Set(),
    channelNames: {},
  };
  /** The other tabs have no question, so the field there is a search. */
  const isAsking = () => state.asking && state.tab === "memories";

  const $ = (id) => document.getElementById(id);
  const elCount = $("count");
  const elChange = $("change");
  const elCountAgain = $("count-again");
  const elTools = $("tools");
  const elQ = $("q");
  const elRun = $("run");
  const elModeSearch = $("mode-search");
  const elModeQuestion = $("mode-question");
  const elModeHint = $("mode-hint");
  const elFilters = $("memory-filters");
  const elChannel = $("channel-select");
  const elNameChip = $("name-chip"); // Admins only.
  const elDayChip = $("day-chip");
  const elReadout = $("readout");
  const elFurther = $("further");
  const elNotice = $("notice");
  const elContent = $("content");
  const elPager = $("pager");
  const elPagerText = $("pager-text");
  const elLoadMore = $("load-more");

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function button(className, text, press) {
    const node = el("button", className, text);
    node.type = "button";
    node.addEventListener("click", press);
    return node;
  }

  // Words

  const number = (n) => n.toLocaleString("en-US");
  const plural = (n, one, many) => number(n) + " " + (n === 1 ? one : many);

  /** A day in UTC, such as "24 December", and its time when `clock` is true. */
  function formatDay(raw, clock) {
    if (!raw) return "";
    // A time with no zone is in UTC.
    const zoned = /T.*(Z|[+-]\d\d:?\d\d)$/.test(raw) || !raw.includes("T");
    const at = new Date(zoned ? raw : raw + "Z");
    if (Number.isNaN(at.getTime())) return "";
    const options = { day: "numeric", month: "long", timeZone: "UTC" };
    if (at.getUTCFullYear() !== new Date().getUTCFullYear())
      options.year = "numeric";
    const day = at.toLocaleDateString("en-GB", options);
    return clock ? day + ", " + at.toISOString().slice(11, 16) + " UTC" : day;
  }

  /** The parts of a document id: one channel on one day, or a saved memory. */
  function partsOf(id) {
    const [, channel, day, history] =
      /^discord:(\d+):(\d{4}-\d\d-\d\d)(:history)?$/.exec(id) || [];
    if (day) return { channel, day, history: Boolean(history) };
    const [, savedIn] = /^discord:(\d+):remembered:/.exec(id) || [];
    return { channel: savedIn, saved: Boolean(savedIn) };
  }

  function channelLabel(id) {
    const name = state.channelNames[id];
    return name ? "#" + name : "Channel …" + id.slice(-4);
  }

  /** The words of a document in a sentence, such as "from #garden on 24 December". */
  function dayWords(id) {
    const { channel, day, saved } = partsOf(id);
    if (day) return "from " + channelLabel(channel) + " on " + formatDay(day);
    if (saved) return "saved on request in " + channelLabel(channel);
    return "from one day";
  }

  // Reads

  /** One answer of the API. An error has its reason, a key of REASONS or
   * "busy", which also has the seconds to wait. */
  async function fetchJSON(path) {
    const stop = new AbortController();
    const limit = path.startsWith("/recall?") ? QUESTION_LIMIT : TIME_LIMIT;
    const timer = window.setTimeout(() => stop.abort(), limit);
    let reason = "source";
    let seconds = 0;
    try {
      const resp = await fetch(apiBase + path, {
        headers: { Accept: "application/json" },
        credentials: "same-origin",
        // The edge sends a request without a sign-in to another host.
        redirect: "manual",
        signal: stop.signal,
      });
      if (resp.type === "opaqueredirect") {
        reason = "signin";
      } else {
        if (resp.status === 429) {
          reason = "busy";
          seconds = Number(resp.headers.get("Retry-After")) || 1;
        }
        const body = await resp.json();
        if (resp.ok && body) return body;
        // The edge can also send this status, with no JSON.
        if (resp.status === 503) reason = "channels";
      }
    } catch (_err) {
      if (stop.signal.aborted) reason = "timeout";
      else if (!navigator.onLine) reason = "offline";
    } finally {
      window.clearTimeout(timer);
    }
    throw Object.assign(new Error(reason), { reason, seconds });
  }

  /** Runs one read of a part. The answer of an older read has no effect. */
  async function ask(part, path, take, more) {
    const asked = ++part.asked;
    part.loading = true;
    part.failure = null;
    render();
    try {
      const answer = await fetchJSON(path);
      if (asked !== part.asked) return;
      take(answer);
      part.loaded = true;
    } catch (err) {
      if (asked !== part.asked) return;
      part.failure = { reason: err.reason || "source", more: Boolean(more) };
      if (err.reason === "busy") waitFor(part, err.seconds);
    }
    part.loading = false;
    render();
  }

  /** Keeps a part from a new read for these seconds. */
  function waitFor(part, seconds) {
    const failure = part.failure;
    failure.seconds = seconds;
    window.setTimeout(() => {
      failure.seconds = 0;
      render();
    }, seconds * 1000);
  }

  /** Reads a list from its start, with these filters. */
  function readList(list, limit, params) {
    Object.assign(list, { rows: [], total: 0, next: 0, loaded: false });
    list.params = params || {};
    list.limit = limit;
    return readMore(list);
  }

  /** Reads the next rows of a list. The rows that are there stay. */
  function readMore(list) {
    const params = new URLSearchParams(list.params);
    params.set("limit", String(list.limit));
    params.set("offset", String(list.next));
    return ask(
      list,
      list.path + "?" + params,
      (answer) => {
        const rows = answer.items || [];
        list.rows = list.rows.concat(rows);
        list.total = answer.total || 0;
        // The server can drop a row, so the number of rows is not the place.
        list.next += list.limit;
        recordChannels(rows);
      },
      list.next > 0,
    );
  }

  const hasMore = (list) => list.loaded && list.next < list.total;
  const canRead = (list) => hasMore(list) && list.next <= MAX_OFFSET;

  function loadMemories() {
    const params = {};
    if (state.type !== "all") params.type = state.type;
    if (state.q.trim()) params.q = state.q.trim();
    if (state.name && state.name.id) params.entity_id = state.name.id;
    if (state.day) params.document_id = state.day;
    return readList(memories, pageFinds() ? MAX_ROWS : 50, params);
  }

  const loadNames = () => readList(names, 100);
  const loadDays = () => readList(days, 50);

  function loadCount() {
    return ask(count, "/stats", (answer) => {
      count.stats = answer;
      state.channelNames = answer.channels || {};
      rebuildChannels();
    });
  }

  function runQuestion(text) {
    question.text = text;
    question.rows = [];
    question.loaded = false;
    if (!text) {
      question.asked++;
      question.loading = false;
      question.failure = null;
      return render();
    }
    return ask(question, "/recall?q=" + encodeURIComponent(text), (answer) => {
      question.rows = answer.results || [];
      recordChannels(question.rows);
    });
  }

  // Channels

  function rebuildChannels() {
    const ids = new Set(state.channels);
    if (!partial) Object.keys(state.channelNames).forEach((id) => ids.add(id));
    if (state.channel !== "all") ids.add(state.channel);
    const sorted = Array.from(ids).sort((a, b) =>
      channelLabel(a).localeCompare(channelLabel(b), "en", {
        sensitivity: "base",
      }),
    );
    elChannel.replaceChildren(
      ...[["all", page.channels], ...sorted.map((id) => [id])].map(
        ([id, words]) => {
          const option = el("option", "", words || channelLabel(id));
          option.value = id;
          return option;
        },
      ),
    );
    elChannel.value = state.channel;
  }

  function recordChannels(rows) {
    const before = state.channels.size;
    for (const { channel_id: id } of rows) if (id) state.channels.add(id);
    if (state.channels.size > before) rebuildChannels();
  }

  const inChannel = (row) =>
    state.channel === "all" || row.channel_id === state.channel;

  /** The store cannot find a name without its id. */
  const nameOnly = () => state.name && !state.name.id;
  const hasName = (row) =>
    !nameOnly() || (row.entities || []).includes(state.name.name);

  /** The page itself finds the rows of a channel, and of a name without an
   * id. So it reads more rows, and says how many. */
  const pageFinds = () => state.channel !== "all" || nameOnly();

  // The page

  function renderCount() {
    const { stats, failure } = count;
    // The notice has these two reasons for the whole page.
    const own = failure && !["signin", "channels"].includes(failure.reason);
    elCountAgain.hidden = !own;
    if (own) {
      elCount.textContent = "The count did not load. " + reasonWords(failure);
      elChange.textContent = "";
      return;
    }
    if (!stats) {
      elCount.textContent = "Memories from " + page.from + ".";
      return;
    }
    elCount.textContent = stats.total_memories
      ? plural(stats.total_memories, "memory", "memories") +
        " from " +
        page.from +
        "."
      : noneYet("memories");
    const change = formatDay(stats.last_updated, true);
    elChange.textContent = change ? "Last change " + change + "." : "";

    const kinds = stats.nodes_by_fact_type || {};
    document.querySelectorAll(".filter-btn").forEach((btn) => {
      const n =
        btn.dataset.type === "all"
          ? stats.total_memories
          : kinds[btn.dataset.type];
      btn.querySelector(".count").textContent = number(n || 0);
    });
    $("cnt-memories").textContent = number(stats.total_memories || 0);
    $("cnt-days").textContent = number(stats.total_documents || 0);
    if (admin) $("cnt-names").textContent = number(stats.total_entities || 0);
  }

  const noneYet = (what) =>
    "No " + what + (admin ? " yet." : " from these channels yet.");

  /** Says how many rows match, and never "none" before the page read all.
   * The page itself found the rows for the words in `own`. */
  function lineOf(list, found, what, own, filters) {
    const read = number(Math.min(list.next, list.total));
    if (hasMore(list))
      return (
        (found ? number(found) + own + "," : "None" + own) +
        " in the first " +
        read +
        " of " +
        plural(list.total, what.one, what.many) +
        filters +
        "."
      );
    return (
      (found ? plural(found, what.one, what.many) : "No " + what.many) +
      own +
      filters +
      "."
    );
  }

  const withLetters = (q) => (q ? " with “" + q + "”" : "");

  function memoriesLine(rows) {
    const { params, total } = memories;
    const what = KINDS[params.type || "all"];
    const withName = state.name
      ? " with the name “" + state.name.name + "”"
      : "";
    const filters =
      withLetters(params.q) +
      (nameOnly() ? "" : withName) +
      (state.day ? " " + dayWords(state.day) : "");
    if (pageFinds()) {
      const inOne = state.channel !== "all";
      const found =
        (inOne ? " from " + channelLabel(state.channel) : "") +
        (nameOnly() ? withName : "");
      return (
        lineOf(memories, rows.length, what, found, filters) +
        (partial && inOne
          ? " The lists do not have every channel of this server."
          : "")
      );
    }
    if (!total && !filters) return noneYet(what.many);
    if (!rows.length) return lineOf(memories, 0, what, "", filters);
    return plural(total, what.one, what.many) + filters + ".";
  }

  function questionLine(rows) {
    const all = question.rows.length;
    if (!all) return "Bosun finds no memory for this question.";
    if (rows.length < all)
      return (
        (rows.length ? number(rows.length) : "None") +
        " of the " +
        plural(all, "memory", "memories") +
        " for “" +
        question.text +
        "” " +
        (rows.length === 1 || !rows.length ? "has" : "have") +
        " this kind and channel."
      );
    return plural(all, "memory", "memories") + " for “" + question.text + "”.";
  }

  function buildMemory(m) {
    const row = el("article", "mem-row");
    const { day } = partsOf(m.document_id || "");
    const kind = KINDS[m.type] || KINDS.world;

    const facts = [
      formatDay(day || m.date || m.created_at),
      m.channel_id && channelLabel(m.channel_id),
      m.remembered && "Saved on request",
      kind !== KINDS.world && kind.name,
      admin && typeof m.score === "number" && "score " + m.score.toFixed(2),
    ];
    row.appendChild(el("p", "quiet", facts.filter(Boolean).join(" · ")));
    row.appendChild(el("p", "mem-text", m.text || "(no text)"));

    const foot = el("div", "mem-foot");
    const inText = m.entities || []; // Empty for a member.
    if (inText.length > 0) foot.appendChild(el("span", "", "Names:"));
    for (const name of inText) {
      foot.appendChild(
        button("link", name, () => {
          const known = names.rows.find((n) => n.name === name);
          selectName({ id: known && known.id, name });
        }),
      );
    }

    const pairs = [["Kind", kind.name + ". " + kind.means]];
    if (admin)
      pairs.push(
        ["Stored", formatDay(m.created_at, true)],
        ["id", m.id],
        ["document_id", m.document_id],
        ["tags", (m.tags || []).join(", ")],
        ["context", m.context],
        ["state", m.state],
      );
    const details = el("dl", "details");
    for (const [name, value] of pairs) {
      if (!value) continue;
      details.appendChild(el("dt", "", name));
      details.appendChild(el("dd", /^[a-z]/.test(name) ? "mono" : "", value));
    }

    const toggle = button("link", "Details", () => {
      if (!state.expanded.delete(m.id)) state.expanded.add(m.id);
      showDetails();
    });
    toggle.classList.add("last");
    const showDetails = () => {
      const open = state.expanded.has(m.id);
      toggle.setAttribute("aria-expanded", String(open));
      details.hidden = !open;
    };
    showDetails();
    foot.appendChild(toggle);
    row.append(foot, details);
    return row;
  }

  function buildName(name) {
    const row = button("entry", "", () => selectName(name));
    const left = el("span");
    left.appendChild(el("span", "entry-name", name.name));
    const about = [name.kind, name.description].filter(Boolean).join(" · ");
    if (about) left.appendChild(el("span", "quiet", about));
    const mentions = plural(name.mention_count || 0, "mention", "mentions");
    row.append(left, el("span", "quiet", mentions));
    return row;
  }

  /** The title of a row of Days. */
  function dayTitle(d) {
    const { day, saved } = partsOf(d.id);
    if (saved) return "Saved on request";
    return formatDay(day || d.updated_at) || "A day without a date";
  }

  function buildDay(d) {
    const row = button("entry", "", () => selectDay(d.id));
    const left = el("span");
    left.appendChild(el("span", "entry-name", dayTitle(d)));
    if (admin) left.appendChild(el("span", "quiet mono", d.id));
    const facts = [
      d.channel_id && channelLabel(d.channel_id),
      d.memory_unit_count > 0 &&
        plural(d.memory_unit_count, "memory", "memories"),
      partsOf(d.id).history && "from the channel history",
    ];
    row.append(left, el("span", "quiet", facts.filter(Boolean).join(" · ")));
    return row;
  }

  /** The rows of the open tab, how to build one, and the line above them. */
  function view() {
    const q = state.q.trim().toLowerCase();
    const has = (...texts) =>
      texts.some((text) => (text || "").toLowerCase().includes(q));
    if (state.tab === "names") {
      const rows = names.rows.filter((n) => has(n.name, n.kind, n.description));
      const what = { one: "name", many: "names" };
      const line = q
        ? lineOf(names, rows.length, what, withLetters(state.q.trim()), "")
        : names.total
          ? ""
          : "No names in this server yet.";
      return { part: names, rows, build: buildName, line };
    }
    if (state.tab === "days") {
      const rows = days.rows.filter((d) =>
        has(dayTitle(d), d.channel_id && channelLabel(d.channel_id)),
      );
      const what = { one: "row", many: "rows" };
      const line = q
        ? lineOf(days, rows.length, what, withLetters(state.q.trim()), "")
        : days.total
          ? ""
          : noneYet("days");
      return { part: days, rows, build: buildDay, line };
    }
    if (isAsking()) {
      const rows = question.rows.filter(
        (m) => inChannel(m) && (state.type === "all" || m.type === state.type),
      );
      const line = question.loaded ? questionLine(rows) : "";
      return { part: question, rows, build: buildMemory, line };
    }
    const rows = memories.rows.filter((m) => inChannel(m) && hasName(m));
    const line = memoriesLine(rows);
    return { part: memories, rows, build: buildMemory, line };
  }

  /** The words of a failure, for the notice and for the next rows. */
  function reasonWords({ reason, seconds }) {
    if (reason !== "busy") return REASONS[reason];
    return (
      "Too many questions on this server. " +
      (seconds
        ? "Try again in " + plural(seconds, "second", "seconds") + "."
        : "You can ask again now.")
    );
  }

  /** Reads each part that failed again. It sends a question only from the
   * question tool, and drops the failure of a hidden one. */
  function tryAgain() {
    if (!isAsking()) question.failure = null;
    if (count.failure) loadCount();
    for (const list of Object.values(lists)) if (list.failure) readMore(list);
    if (question.failure && !question.failure.seconds)
      runQuestion(question.text);
    render();
  }

  let shownNotice = "";

  /** One callout above the list. It changes only with its words, so the focus
   * stays on its button. */
  function renderNotice(failure) {
    const words = failure ? reasonWords(failure) : "";
    if (words === shownNotice) return;
    shownNotice = words;
    if (!failure) return elNotice.replaceChildren();
    const box = el("aside", "callout");
    box.dataset.tone = "warn";
    if (failure.reason === "signin") {
      box.append(
        el("strong", "callout-title", words),
        button("btn", "Load the page again", () => window.location.reload()),
      );
    } else {
      const again = button("btn", "Try again", tryAgain);
      again.disabled = Boolean(failure.seconds);
      box.append(
        el("strong", "callout-title", "Did not load"),
        el("p", "", words),
        again,
      );
    }
    elNotice.replaceChildren(box);
  }

  /** The button for the next rows, and what the page says beside it. */
  function renderMore(btn, list, words) {
    const failed = list.failure && list.failure.more;
    btn.hidden = !canRead(list);
    // A disabled button loses the focus, and the reader can press it again.
    btn.setAttribute("aria-disabled", String(list.loading));
    btn.textContent = list.loading ? "Loading" : failed ? "Try again" : words;
  }

  function render() {
    const parts = [count, memories, names, days, question];
    const failed = (reason) =>
      parts.map((p) => p.failure).find((f) => f && f.reason === reason);
    // Without the list of open channels the page shows no memory at all.
    const closed = failed("channels");
    const { part, rows, build, line } = view();
    const own = part.failure && !part.failure.more ? part.failure : null;

    renderCount();
    renderNotice(closed || failed("signin") || own);
    elTools.hidden = Boolean(closed);
    elContent.hidden = Boolean(closed);

    const asking = isAsking();
    elModeSearch.setAttribute("aria-pressed", String(!asking));
    elModeQuestion.setAttribute("aria-pressed", String(asking));
    const field = asking ? "Your question" : "Search these memories";
    elQ.placeholder = field;
    elQ.setAttribute("aria-label", field);
    elModeHint.textContent = asking
      ? "Bosun looks up memories before it answers. See what it finds."
      : "Finds each memory that has these letters.";
    elRun.hidden = !asking;
    elRun.disabled =
      question.loading || Boolean(question.failure && question.failure.seconds);

    document.querySelectorAll(".tab").forEach((btn) => {
      btn.setAttribute("aria-selected", String(btn.dataset.tab === state.tab));
    });
    document.querySelectorAll(".filter-btn").forEach((btn) => {
      btn.setAttribute("aria-pressed", String(btn.dataset.type === state.type));
    });
    elFilters.hidden = state.tab !== "memories";
    if (elNameChip) {
      elNameChip.hidden = !state.name || asking;
      $("name-chip-text").textContent = state.name
        ? "Name: " + state.name.name
        : "";
    }
    elDayChip.hidden = !state.day || asking;
    $("day-chip-text").textContent = state.day
      ? "Only " + dayWords(state.day)
      : "";

    elReadout.textContent = part.loaded ? line : part.loading ? "Loading" : "";
    elContent.replaceChildren(...rows.map(build));

    // When the page finds the rows, the button stands beside their line.
    const list = part === question ? null : part;
    const further = list === memories && pageFinds();
    elFurther.hidden = true;
    elPager.hidden = Boolean(closed) || !list || !hasMore(list);
    if (!list) return;
    const left = Math.min(list.limit, list.total - list.next);
    const reason =
      list.failure && list.failure.more
        ? "The next " + left + " did not load. " + reasonWords(list.failure)
        : hasMore(list) && !canRead(list)
          ? "The page stops here. Search to find older words."
          : "";
    if (further) renderMore(elFurther, list, "Look further");
    if (further && reason) elReadout.textContent = line + " " + reason;
    if (further) elPager.hidden = true;
    else renderMore(elLoadMore, list, "Show " + left + " more");
    elPagerText.textContent = [
      number(list.rows.length) + " of " + number(list.total) + ".",
      reason,
    ].join(" ");
  }

  // Actions

  function selectName(name) {
    state.name = name;
    showMemories();
  }

  function selectDay(id) {
    state.day = id;
    state.channel = elChannel.value = "all"; // A day has one channel.
    showMemories();
  }

  /** Shows the memories for the filters, from the start. */
  function showMemories() {
    state.tab = "memories";
    state.asking = false;
    loadMemories();
  }

  let typing = null;

  $("search-form").addEventListener("submit", (e) => {
    e.preventDefault();
    window.clearTimeout(typing);
    state.q = elQ.value;
    if (isAsking()) {
      runQuestion(state.q.trim());
    } else if (state.tab === "memories") {
      loadMemories();
    } else {
      render();
    }
  });

  elQ.addEventListener("input", () => {
    state.q = elQ.value;
    if (state.tab !== "memories") {
      render();
    } else if (!state.asking) {
      window.clearTimeout(typing);
      typing = window.setTimeout(loadMemories, 250);
    }
  });

  elModeSearch.addEventListener("click", () => {
    if (!isAsking()) return;
    state.asking = false;
    loadMemories();
  });

  elModeQuestion.addEventListener("click", () => {
    if (isAsking()) return;
    window.clearTimeout(typing);
    state.asking = true;
    state.tab = "memories";
    render();
    elQ.focus();
  });

  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.tab = btn.dataset.tab;
      const list = lists[state.tab];
      // The field can have other letters since the last read.
      const stale = (memories.params.q || "") !== state.q.trim();
      if (list === memories && !state.asking && stale) loadMemories();
      else if (list.asked) render();
      else if (list === names) loadNames();
      else loadDays();
    });
  });

  /** The question keeps its answer when a filter changes. */
  const filtersChanged = () => (isAsking() ? render() : loadMemories());

  document.querySelectorAll(".filter-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.type = btn.dataset.type;
      filtersChanged();
    });
  });

  elChannel.addEventListener("change", () => {
    state.channel = elChannel.value;
    filtersChanged();
  });

  if (elNameChip)
    $("clear-name").addEventListener("click", () => {
      state.name = null;
      filtersChanged();
    });

  $("clear-day").addEventListener("click", () => {
    state.day = "";
    filtersChanged();
  });

  for (const btn of [elFurther, elLoadMore])
    btn.addEventListener("click", () => {
      const list = lists[state.tab];
      if (!list.loading) readMore(list);
    });

  elCountAgain.addEventListener("click", loadCount);

  loadCount();
  loadMemories();
  // The links of the names in a memory need their ids.
  if (admin) loadNames();
})();
