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
  /** The blank rows of a list that loads. */
  const BLANK_ROWS = 8;
  /** The entries of the history that keep their rows. */
  const MAX_ENTRIES = 20;
  const TIME_LIMIT = 15000; // Milliseconds.
  // The server itself waits 30 seconds for the answer to a question.
  const QUESTION_LIMIT = 35000;

  // "Hindsight is 20/20" (arXiv 2512.12818) has the meanings of the kinds.
  // `word` is the kind in the address.
  const KINDS = {
    all: { one: "memory", many: "memories" },
    world: {
      word: "fact",
      name: "Fact",
      means: "Something about the world, such as a person, a plan or an event.",
      one: "fact",
      many: "facts",
    },
    experience: {
      word: "bosun",
      name: "By Bosun",
      means: "Something that Bosun itself said or did.",
      one: "memory by Bosun",
      many: "memories by Bosun",
    },
    observation: {
      word: "summary",
      name: "Summary",
      means: "Bosun put this together from more than one memory.",
      one: "summary",
      many: "summaries",
    },
  };

  /** The sentences for the next rows. A part of the kit has the first three. */
  const REASONS = {
    source: "The source has a fault.",
    timeout: "The source did not answer in time.",
    offline: "This device is offline.",
    signin: "Your sign-in ended.",
    channels:
      "The page does not know which channels are open to every member. It shows no memories without that list.",
  };

  /** The label and the hint of the search field on each tab. */
  const FIELDS = {
    memories: [
      "Search these memories",
      "Finds each memory that has these letters.",
    ],
    days: [
      "Find a channel or a day",
      "Finds the rows on this page that have these letters.",
    ],
    names: [
      "Find a name",
      "Finds the names on this page that have these letters.",
    ],
  };

  const partOf = (name) => {
    const box = document.querySelector('[data-part="' + name + '"]');
    const find = (selector) => box && box.querySelector(selector);
    return {
      box,
      list: find(".rows"),
      empty: find(".empty"),
      more: find(".more"),
      loaded: false,
      loading: false,
      failure: null,
      asked: 0, // The number of the last read. An older answer has no effect.
    };
  };
  /** A list of the store: what the page has of it, and its last read. */
  const newList = (name, path) => ({
    ...partOf(name),
    path,
    params: {},
    rows: [],
    total: 0,
    next: 0, // Where the next read starts.
    at: "", // The time of the first read.
  });
  const memories = newList("memories", "/memories");
  const names = newList("names", "/entities"); // Admins only.
  const days = newList("days", "/documents");
  const lists = { memories, names, days };

  const count = { ...partOf("count"), stats: null };
  /** The last question, and its answer. */
  const question = { ...partOf("answers"), text: "", rows: [] };
  /** The part of each tab. */
  const views = { ...lists, question };
  const parts = [count, memories, names, days, question].filter((p) => p.box);

  /** The timer after the last letter of a search. */
  let typing = null;

  const state = {
    tab: "memories", // A key of views.
    draft: "", // The words in the field of a question. No address has them.
    q: "",
    type: "all", // A key of KINDS.
    channel: "all",
    name: null, // { id, name }. A name from the address first has only its id.
    day: "", // The id of a document.
    channels: new Set(),
    channelNames: {},
  };

  const $ = (id) => document.getElementById(id);
  const elScope = $("scope");
  const elCount = $("count");
  const elChange = $("change");
  const elNotice = $("notice");
  const elLists = $("lists");
  const elTabs = [...document.querySelectorAll('[role="tab"]')];
  const elHint = $("hint");
  const elTools = $("tools");
  const elChoices = $("choices");
  const elChannel = $("channel-select");
  const elKind = $("kind-select");
  const elQ = $("q");
  const elReadout = $("readout");
  const elFurther = $("further");
  const elAll = $("all-memories");
  const elQuestion = $("question");
  const elRun = $("run");
  const elAnswer = $("answer");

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

  /** A day in UTC, such as "24 December". `form` can be "short", as in
   * "24 Dec", or "time", which adds the time. */
  function formatDay(raw, form) {
    if (!raw) return "";
    // A time with no zone is in UTC.
    const zoned = /T.*(Z|[+-]\d\d:?\d\d)$/.test(raw) || !raw.includes("T");
    const at = new Date(zoned ? raw : raw + "Z");
    if (Number.isNaN(at.getTime())) return "";
    const month = form === "short" ? "short" : "long";
    const options = { day: "numeric", month, timeZone: "UTC" };
    if (at.getUTCFullYear() !== new Date().getUTCFullYear())
      options.year = "numeric";
    const day = at.toLocaleDateString("en-GB", options);
    return form === "time"
      ? day + ", " + at.toISOString().slice(11, 16) + " UTC"
      : day;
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
        if (resp.status === 429 && path.startsWith("/recall?")) {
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
      if (!part.loaded) part.at = new Date().toISOString();
      part.loaded = true;
    } catch (err) {
      if (asked !== part.asked) return;
      if (err.reason === "busy") waitFor(err.seconds);
      else
        part.failure = { reason: err.reason || "source", more: Boolean(more) };
    }
    part.loading = false;
    render();
    settle();
  }

  /** After the limit of questions: the seconds to the next one. */
  let limit = null;
  const isLimited = () => Boolean(limit && limit.seconds);
  function waitFor(seconds) {
    const own = (limit = { seconds });
    window.setTimeout(() => {
      own.seconds = 0;
      render();
    }, seconds * 1000);
  }

  /** Reads a list from its start, with these filters. */
  function readList(list, limit, params) {
    Object.assign(list, { rows: [], total: 0, next: 0, loaded: false });
    list.params = params || {};
    list.limit = limit;
    if (list === view().part) fromStart = true;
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

  function memoriesParams() {
    const params = {};
    if (state.type !== "all") params.type = state.type;
    if (state.q.trim()) params.q = state.q.trim();
    if (state.name && state.name.id) params.entity_id = state.name.id;
    if (state.day) params.document_id = state.day;
    if (state.channel !== "all") params.channel = state.channel;
    return params;
  }
  const memoriesLimit = () => (nameOnly() ? MAX_ROWS : 50);

  /** True when the page did not read the memories for these filters. */
  const isStale = () =>
    memories.waits ||
    !memories.asked ||
    memories.limit !== memoriesLimit() ||
    JSON.stringify(memories.params) !== JSON.stringify(memoriesParams());

  function loadMemories() {
    window.clearTimeout(typing);
    memories.waits = mustWait();
    if (memories.waits) {
      // Without the names of the channels the page cannot check this one.
      const failure = knowsChannel() || count.loading ? null : count.failure;
      memories.asked++;
      Object.assign(memories, { loading: !failure, loaded: false, failure });
      return render();
    }
    dropUnknown();
    writePlace();
    return readList(memories, memoriesLimit(), memoriesParams());
  }

  const loadNames = () => readList(names, 100);
  const loadDays = () => readList(days, 50);

  function loadCount() {
    return ask(count, "/stats", (answer) => {
      count.stats = answer;
      state.channelNames = answer.channels || {};
      // The rows have the names of the channels.
      built = new WeakMap();
      rebuildChannels();
    });
  }

  /** Takes the last question and its answer away. */
  function clearAnswer() {
    question.asked++;
    Object.assign(question, {
      text: "",
      rows: [],
      loaded: false,
      loading: false,
      failure: null,
    });
  }

  /** Sends the question that the field shows, but not during the wait. */
  function runQuestion() {
    if (isLimited()) return;
    const text = state.draft.trim();
    limit = null;
    clearAnswer();
    if (!text) return render();
    question.text = text;
    return ask(question, "/recall?q=" + encodeURIComponent(text), (answer) => {
      question.rows = answer.results || [];
      recordChannels(question.rows);
    });
  }

  // Channels

  /** The head has the number of the open channels. An admin reads each channel,
   * and a partial page does not have all of them. */
  const [openChannels] = /^[\d,]+/.exec(page.from) || [];
  const allChannels =
    openChannels && !admin && !partial ? "All " + openChannels : "All";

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
      ...[["all", allChannels], ...sorted.map((id) => [id])].map(
        ([id, words]) => {
          const option = el("option", "", words || channelLabel(id));
          option.value = id;
          return option;
        },
      ),
    );
    elChannel.value = state.channel;
  }

  /** False for a channel that the choice does not have. */
  const knowsChannel = () =>
    state.channel === "all" ||
    partial ||
    state.channels.has(state.channel) ||
    Object.hasOwn(state.channelNames, state.channel);

  function recordChannels(rows) {
    const before = state.channels.size;
    for (const { channel_id: id } of rows) if (id) state.channels.add(id);
    if (state.channels.size > before) rebuildChannels();
  }

  /** The store filters the channel, and the page checks each row again. */
  const inChannel = (row) =>
    state.channel === "all" || row.channel_id === state.channel;

  /** The store cannot find a name without its id. So the page itself finds its
   * rows: it reads more of them, and says how many. */
  const nameOnly = () => state.name && !state.name.id;
  const hasName = (row) =>
    !nameOnly() || (row.entities || []).includes(state.name.name);

  // The place: what the page shows. The address has it, without the words of a
  // search. The entry of the history has those words, and the text of a name.

  /** The id of a document that partsOf can read. */
  const DAY = /^discord:\d+:(\d{4}-\d\d-\d\d(:history)?|remembered:\d+)$/;

  /** The number of the open entry, and what each entry of this load showed. */
  let here = 0;
  const entries = new Map();

  /** The place of all memories. A row of Days or Names changes one value. */
  const START = {
    tab: "memories",
    q: "",
    type: "all",
    channel: "all",
    name: null,
    day: "",
  };

  /** The address of a place: of the open one, or of the one behind a row. */
  function address({ tab, type, channel, name, day } = state) {
    const query = new URLSearchParams();
    const add = (key, value) => value && query.set(key, value);
    add("view", tab !== "memories" && tab);
    add("channel", channel !== "all" && channel);
    add("kind", KINDS[type].word);
    add("day", DAY.test(day) && day);
    add("name", name && name.id);
    const words = query.toString();
    // Not from the path in the browser: two slashes at its start are a host.
    return (page.base || "") + "/" + (words && "?" + words);
  }

  /** Makes the address and the entry true for what the page shows. */
  function writePlace(how = "replaceState") {
    const entry = { n: here };
    // A search can be the question too, and no entry has a question.
    if (state.q && state.tab !== "question") entry.q = state.q;
    if (state.name && state.name.name) entry.name = state.name.name;
    window.history[how](entry, "", address());
  }

  /** Reads the place from the address and the entry. It drops a wrong value. */
  function readPlace() {
    const query = new URLSearchParams(window.location.search);
    const get = (key) => query.get(key) || "";
    const entry = window.history.state || {};
    const text = (key) => (typeof entry[key] === "string" ? entry[key] : "");
    const [tab, id] = [get("view"), get("name")];
    state.tab = Object.hasOwn(views, tab) && views[tab].box ? tab : "memories";
    // The server takes no other form.
    state.channel = /^\d{1,20}$/.test(get("channel")) ? get("channel") : "all";
    state.type =
      Object.keys(KINDS).find((kind) => KINDS[kind].word === get("kind")) ||
      "all";
    state.day = DAY.test(get("day")) ? get("day") : "";
    state.q = text("q").slice(0, elQ.maxLength);
    state.name =
      admin && (id || text("name"))
        ? { id: id || undefined, name: text("name") || undefined }
        : null;
  }

  const isNewName = () => Boolean(state.name) && !state.name.name;

  /** True while the page cannot check a value of the address. */
  const mustWait = () =>
    (!knowsChannel() && !count.stats) || (isNewName() && names.loading);

  /** Drops a channel and a name that the server does not have. */
  function dropUnknown() {
    let dropped = false;
    if (!knowsChannel() && count.stats) {
      state.channel = "all";
      dropped = true;
    }
    if (isNewName() && !names.loading) {
      const known = names.rows.find(({ id }) => id === state.name.id);
      state.name = known ? { id: known.id, name: known.name } : null;
      dropped ||= !known;
    }
    return dropped;
  }

  /** After a read, the page can know more about the values of the address. */
  function settle() {
    const dropped = dropUnknown();
    if (dropped) writePlace();
    if (state.tab === "memories" && (dropped || memories.waits)) loadMemories();
    else if (dropped) render();
  }

  /** Keeps what the open entry shows. */
  function keepEntry() {
    const { tab, q, type, channel, name, day, draft } = state;
    const { rows, total, next, params, limit, loaded, failure, at, text } =
      views[tab];
    const entry = {
      place: { tab, q, type, channel, name, day },
      read: { rows, total, next, params, limit, loaded, failure, at, text },
      draft,
      scroll: window.scrollY,
      row: (entries.get(here) || { row: -1 }).row,
    };
    // The entry that the reader left last stands last.
    entries.delete(here);
    entries.set(here, entry);
    if (entries.size > MAX_ENTRIES) entries.delete(entries.keys().next().value);
    return entry;
  }

  /** Opens another place in an entry of its own. `from` is the control in a row
   * that opens it: after Back, that row gets the focus. */
  function go(change, from) {
    window.clearTimeout(typing);
    // The last letters of a search can wait for their timer.
    writePlace();
    const entry = keepEntry();
    const row = from && from.closest(".row");
    entry.row = row ? [...row.parentElement.children].indexOf(row) : -1;

    const place = () => address() + JSON.stringify([state.day, state.name]);
    const before = place();
    change();
    if (place() === before) return;
    startEntry(here + 1);
    writePlace("pushState");
  }

  /** A new entry takes the place of each entry after the open one. */
  function startEntry(n) {
    for (const later of entries.keys()) if (later >= n) entries.delete(later);
    here = n;
  }

  /** Shows the open tab, and reads its list if the page does not have it. */
  function openTab() {
    const list = views[state.tab];
    if (list === memories && isStale()) loadMemories();
    else if (list === names && !names.asked) loadNames();
    else if (list === days && !days.asked) loadDays();
    else render();
  }

  /** Back and Forward show an entry as it was, with no read. After a reload
   * the page does not have its rows, and reads them. */
  window.addEventListener("popstate", ({ state: opened }) => {
    window.clearTimeout(typing);
    keepEntry();
    if (opened && Number.isInteger(opened.n)) here = opened.n;
    else startEntry(here + 1);
    const entry = entries.get(here);
    if (entry) {
      const { place, read, draft } = entry;
      Object.assign(state, place);
      const list = views[state.tab];
      if (list === question) state.draft = draft;
      // The answer to a read that still runs is not for these rows. A question
      // that ran on after the reader left it can have its answer now.
      if (read.loaded || (list === question && read.text !== question.text))
        Object.assign(list, read, {
          asked: list.asked + 1,
          loading: false,
          waits: false,
        });
    } else {
      readPlace();
      if (state.tab === "question") {
        state.draft = "";
        clearAnswer();
      }
    }
    writePlace();
    fromStart = !entry;
    openTab();
    if (entry) window.scrollTo(0, entry.scroll);
    focusEntry(entry);
  });

  /** After Back, the focus goes to the row that the reader came from. */
  function focusEntry(entry) {
    const row = entry && views[state.tab].list.children[entry.row];
    const button = row && row.querySelector("summary, a");
    const active = document.activeElement;
    if (button) button.focus({ preventScroll: true });
    else if (elTabs.includes(active))
      $("tab-" + state.tab).focus({ preventScroll: true });
    // The control that had the focus is not in view now.
    else if (active === document.body || !active.getClientRects().length)
      focusLine();
  }

  // The page

  function renderCount() {
    const { stats, failure } = count;
    if (!stats) {
      elCount.textContent = isKitCause(failure)
        ? "The count did not load."
        : "Memories from " + page.from + ".";
      return;
    }
    const total = stats.total_memories || 0;
    elCount.textContent = total
      ? plural(total, "memory", "memories") + " from " + page.from + "."
      : noneYet("memories");
    const change = formatDay(stats.last_updated, "time");
    elChange.textContent = change ? "Last change " + change + "." : "";

    const kinds = { all: total, ...stats.nodes_by_fact_type };
    for (const option of elKind.options) {
      option.dataset.word ??= option.textContent;
      option.textContent =
        option.dataset.word + " (" + number(kinds[option.value] || 0) + ")";
    }
    $("cnt-memories").textContent = number(total);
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
    const inOne = state.channel !== "all";
    const missing =
      partial && inOne
        ? " The lists do not have every channel of this server."
        : "";
    const filters =
      (inOne ? " from " + channelLabel(state.channel) : "") +
      withLetters(params.q) +
      (nameOnly() ? "" : withName) +
      (state.day ? " " + dayWords(state.day) : "");
    if (nameOnly())
      return lineOf(memories, rows.length, what, withName, filters) + missing;
    if (!total && !filters) return noneYet(what.many);
    if (!rows.length) return lineOf(memories, 0, what, "", filters) + missing;
    return plural(total, what.one, what.many) + filters + "." + missing;
  }

  /** The status of the question tool: its answer, and the limit. */
  function questionLine() {
    const { loaded, rows, text } = question;
    const words = [];
    if (loaded)
      words.push(
        rows.length
          ? plural(rows.length, "memory", "memories") + " for “" + text + "”."
          : "Bosun finds no memory for this question.",
      );
    if (limit && (limit.seconds || !loaded))
      words.push(
        "Too many questions on this server.",
        limit.seconds
          ? "Try again in " + plural(limit.seconds, "second", "seconds") + "."
          : "You can ask again now.",
      );
    return words.join(" ");
  }

  /** The parts of a row of the kit: a tag, a title and facts. */
  function rowParts(tag, title, facts) {
    const name = el("span", "row-title");
    name.append(title);
    return [
      ...(tag ? [el("span", "row-tag", tag)] : []),
      name,
      el("span", "row-facts", facts.filter(Boolean).join(" · ")),
    ];
  }

  /** The row of a memory. In an answer, the tag gives way to the place `n`. */
  function buildMemory(m, n) {
    const { day } = partsOf(m.document_id || "");
    const at = day || m.date || m.created_at;
    const kind = KINDS[m.type] || KINDS.world;
    const channel = m.channel_id && channelLabel(m.channel_id);

    const summary = el("summary");
    const chevron = el("span", "chev");
    chevron.setAttribute("aria-hidden", "true");
    const short = formatDay(at, "short");
    if (n) summary.append(el("span", "row-id", n));
    summary.append(
      ...rowParts(n ? "" : short, m.text || "(no text)", [
        n && short,
        channel,
        m.remembered && "Saved on request",
        kind !== KINDS.world && kind.name,
      ]),
      chevron,
    );

    const where = [[channel, formatDay(at)].filter(Boolean).join(", ")];
    if (day)
      where.push(
        button("link", "Show this day", (e) =>
          selectDay(m.document_id, e.currentTarget),
        ),
      );
    const inText = (m.entities || []).map((name) =>
      button("link", name, (e) => {
        const known = names.rows.find((n) => n.name === name);
        selectName({ id: known && known.id, name }, e.currentTarget);
      }),
    );
    const pairs = [
      ["Where", ...where],
      ["Kind", kind.name + ". " + kind.means],
    ];
    if (admin)
      pairs.push(
        ["Stored", formatDay(m.created_at, "time")],
        ["Names", ...inText],
        ["score", typeof m.score === "number" && m.score.toFixed(2)],
        ["id", m.id],
        ["document_id", m.document_id],
        ["tags", (m.tags || []).join(", ")],
        ["context", m.context],
        ["state", m.state],
      );
    const spec = el("dl", "spec");
    for (const [name, ...values] of pairs) {
      const shown = values.filter(Boolean);
      if (!shown.length) continue;
      const line = el("div");
      const value = el("dd", /^[a-z]/.test(name) ? "mono" : "");
      value.append(...shown);
      line.append(el("dt", "", name), value);
      spec.append(line);
    }
    const body = el("div", "row-body");
    body.append(spec);
    const details = el("details");
    details.append(summary, body);
    return details;
  }

  /** A row that opens a place of its own. The browser opens the address for a
   * press with a modifier key, and the page itself for a plain one. */
  function buildLink(place, parts) {
    const link = el("a");
    link.href = address(place);
    link.addEventListener("click", (e) => {
      if (e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      showMemories(() => Object.assign(state, place), link);
    });
    const chevron = el("span", "chev");
    chevron.setAttribute("aria-hidden", "true");
    link.append(...parts, chevron);
    return link;
  }

  function buildName({
    id,
    name,
    kind,
    description,
    mention_count,
    last_seen,
  }) {
    const last = formatDay(last_seen);
    const parts = rowParts(kind, name, [
      plural(mention_count || 0, "mention", "mentions"),
      last && "last " + last,
    ]);
    if (description)
      parts
        .find((part) => part.matches(".row-title"))
        .append(el("span", "quiet", description));
    return buildLink({ ...START, name: { id, name } }, parts);
  }

  /** The words of a row of Days: when, and where. A memory saved on request has
   * no day. */
  const dayTag = (d, form) =>
    partsOf(d.id).saved
      ? "Saved on request"
      : formatDay(partsOf(d.id).day || d.updated_at, form);
  const dayTitle = (d) =>
    d.channel_id ? channelLabel(d.channel_id) : "A day without a channel";

  function buildDay(d) {
    const parts = rowParts(dayTag(d, "short"), dayTitle(d), [
      d.memory_unit_count > 0 &&
        plural(d.memory_unit_count, "memory", "memories"),
      partsOf(d.id).history && "from the channel history",
    ]);
    if (DAY.test(d.id)) return buildLink({ ...START, day: d.id }, parts);
    // The address cannot have this id, so the row opens nothing.
    const line = el("div", "row-line");
    line.append(...parts);
    return line;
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
      const rows = days.rows.filter((d) => has(dayTitle(d), dayTag(d)));
      const what = { one: "row", many: "rows" };
      const line = q
        ? lineOf(days, rows.length, what, withLetters(state.q.trim()), "")
        : days.total
          ? ""
          : noneYet("days");
      return { part: days, rows, build: buildDay, line };
    }
    if (state.tab === "question") {
      const { rows } = question;
      const build = (m) => buildMemory(m, rows.indexOf(m) + 1);
      return { part: question, rows, build, line: questionLine() };
    }
    const rows = memories.rows.filter((m) => inChannel(m) && hasName(m));
    const line = memoriesLine(rows);
    return { part: memories, rows, build: (m) => buildMemory(m), line };
  }

  /** A cause that a part of the kit shows itself. */
  const isKitCause = (failure) =>
    Boolean(failure) &&
    !failure.more &&
    ["source", "timeout", "offline"].includes(failure.reason);

  /** Reads these parts again if they failed. A question that is not in view
   * loses its failure, so no press sends it. */
  function tryAgain(failed) {
    if (state.tab !== "question" || elLists.hidden) question.failure = null;
    for (const part of failed) {
      if (!part.failure) continue;
      if (part === count) loadCount();
      else if (part === question) runQuestion();
      else if (part.waits) {
        if (!count.loading) loadCount();
        loadMemories();
      } else readMore(part);
    }
    render();
  }

  let shownNotice = "";

  /** The callout for a state of the whole page. It changes only with its words,
   * so the focus stays on its button. */
  function renderNotice(failure) {
    const words = failure ? REASONS[failure.reason] : "";
    if (words === shownNotice) return;
    shownNotice = words;
    if (!failure) return elNotice.replaceChildren();
    const box = el("aside", "callout");
    box.dataset.tone = "warn";
    if (failure.reason === "signin")
      box.append(
        el("strong", "callout-title", words),
        button("btn", "Load the page again", () => window.location.reload()),
      );
    else
      box.append(
        el("strong", "callout-title", "Did not load"),
        el("p", "", words),
        button("btn", "Try again", () => tryAgain(parts)),
      );
    elNotice.replaceChildren(box);
  }

  /** Tells the kit the state of a part. The kit writes its words. */
  function renderState({ box, loading, loaded, failure, at }) {
    const failed = isKitCause(failure);
    if (failed) box.dataset.cause = failure.reason;
    const load = loading && !loaded ? "loading" : failed ? "failed" : "";
    if (load) box.dataset.load = load;
    else delete box.dataset.load;
    if (loaded && at && box.dataset.at !== at) box.dataset.at = at;
  }

  /** The element of each row. A row that stays keeps its element, so it stays
   * open and keeps the focus. */
  let built = new WeakMap();
  function elementOf(row, build) {
    if (!built.has(row)) {
      const item = el("li", "row");
      item.append(build(row));
      built.set(row, item);
    }
    return built.get(row);
  }

  /** Writes the rows of a part. A list that loads has blank rows. */
  function renderRows({ list, loading, loaded }, rows, build) {
    const blank = loading && !loaded;
    if (blank && list.querySelector(".row:empty")) return;
    const next = blank
      ? Array.from({ length: BLANK_ROWS }, () => el("li", "row"))
      : rows.map((row) => elementOf(row, build));
    list.hidden = !next.length;
    const now = [...list.children];
    // New rows come after the ones that are there.
    if (now.every((item, i) => item === next[i]))
      list.append(...next.slice(now.length));
    else list.replaceChildren(...next);
  }

  /** The buttons under an empty list, when an action helps. */
  function renderEmpty(part, rows) {
    const all = part.loaded && !rows.length && !hasMore(part);
    const own = part === memories;
    let press = null;
    if (all && state.q.trim() && !(own && part.total)) press = clearSearch;
    else if (all && own && state.channel !== "all") press = showAllChannels;
    part.empty.hidden = !press;
    const [btn, asks] = part.empty.children;
    btn.textContent =
      press === clearSearch ? "Clear the search" : "All channels";
    btn.onclick = press;
    if (asks) asks.hidden = press !== clearSearch;
  }

  /** The button for the next rows. */
  function renderMore(btn, list, words) {
    const failed = list.failure && list.failure.more;
    btn.hidden = !canRead(list);
    // A disabled button loses the focus, and the reader can press it again.
    btn.setAttribute("aria-disabled", String(list.loading));
    btn.textContent = list.loading ? "Loading" : failed ? "Try again" : words;
  }

  /** The next render shows the first row, because the rows are new. */
  let fromStart = false;
  /** The tools can stand over the first row of a list that the reader scrolled. */
  function toStart({ box }) {
    const gap =
      box.getBoundingClientRect().top -
      elReadout.getBoundingClientRect().bottom;
    if (gap < 0) window.scrollBy(0, gap - 16);
  }

  /** "Try again" of a question is off during the wait, as "Run" is. */
  function renderRetry() {
    const btn = question.box.querySelector(".fail > .btn");
    if (btn) btn.disabled = isLimited();
  }

  function render() {
    const failed = (reason) =>
      parts.map((p) => p.failure).find((f) => f && f.reason === reason);
    // Without the list of open channels the page shows no memory at all.
    const closed = failed("channels");
    const { part, rows, build, line } = view();

    renderCount();
    renderNotice(closed || failed("signin"));
    elScope.hidden = elLists.hidden = Boolean(closed);

    if (elQ.value !== state.q) elQ.value = state.q;
    if (elQuestion.value !== state.draft) elQuestion.value = state.draft;
    elRun.disabled = question.loading || isLimited();
    renderRetry();
    elKind.value = state.type;
    if (elChannel.value !== state.channel) rebuildChannels();

    for (const tab of elTabs) {
      const on = tab.id === "tab-" + state.tab;
      tab.setAttribute("aria-selected", String(on));
      tab.tabIndex = on ? 0 : -1;
      $(tab.getAttribute("aria-controls")).hidden = !on;
    }
    renderRows(part, rows, build);
    parts.forEach(renderState);

    // The question has a field and a line of its own.
    elHint.hidden = elTools.hidden = part === question;
    if (part === question) elAnswer.textContent = line;
    else renderList(part, rows, line);
    fromStart = false;
  }

  /** The tools and the line of a list, and the button for its next rows. */
  function renderList(list, rows, line) {
    elChoices.hidden = list !== memories;
    const [field, hint] = FIELDS[state.tab];
    elQ.placeholder = field;
    elQ.setAttribute("aria-label", field);
    elHint.textContent = hint;
    renderEmpty(list, rows);
    elReadout.textContent = list.loaded ? line : "";
    if (fromStart) toStart(list);
    elAll.hidden = list !== memories || !(state.name || state.day);

    // When the page finds the rows, the button stands beside their line.
    const further = list === memories && nameOnly();
    elFurther.hidden = true;
    list.more.hidden = !hasMore(list) || Boolean(further);
    const left = Math.min(list.limit, list.total - list.next);
    const reason =
      list.failure && list.failure.more
        ? "The next " + left + " did not load. " + REASONS[list.failure.reason]
        : hasMore(list) && !canRead(list)
          ? "The page stops here. Search to find older words."
          : "";
    if (further) {
      renderMore(elFurther, list, "Look further");
      if (reason) elReadout.textContent = line + " " + reason;
    }
    const [words, btn] = list.more.children;
    renderMore(btn, list, "Show " + left + " more");
    words.textContent =
      reason || number(list.rows.length) + " of " + number(list.total) + ".";
  }

  // Actions

  const selectName = (name, from) =>
    showMemories(() => {
      state.name = name;
    }, from);

  const selectDay = (id, from) =>
    showMemories(() => {
      state.day = id;
      state.channel = "all"; // A day has one channel.
    }, from);

  /** The control that had the focus is gone, so the line of the list gets it. */
  const focusLine = () =>
    (state.tab === "question" ? elAnswer : elReadout).focus({
      preventScroll: true,
    });

  /** Shows the memories for other filters, from the start. */
  function showMemories(change, from) {
    go(() => {
      // The question tool shows no filter, so a row of it brings none.
      if (state.tab === "question") Object.assign(state, START);
      change();
      state.tab = "memories";
    }, from);
    loadMemories();
    focusLine();
  }

  $("search-form").addEventListener("submit", (e) => {
    e.preventDefault();
    if (state.tab === "memories") loadMemories();
    else render();
  });

  elQ.addEventListener("input", () => {
    state.q = elQ.value;
    window.clearTimeout(typing);
    const inPage = state.tab !== "memories";
    if (inPage) render();
    typing = window.setTimeout(inPage ? () => writePlace() : loadMemories, 250);
  });

  // Not each browser clears the field itself.
  elQ.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || e.isComposing || !state.q) return;
    e.preventDefault();
    clearSearch();
  });

  elQuestion.addEventListener("input", () => {
    state.draft = elQuestion.value;
  });

  $("question-form").addEventListener("submit", (e) => {
    e.preventDefault();
    if (!elRun.disabled) runQuestion();
  });

  /** Puts the words of a search in the field of the question, and sends none. */
  $("ask-search").addEventListener("click", () => {
    go(() => {
      state.tab = "question";
    });
    state.draft = state.q.trim();
    clearAnswer();
    render();
    elQuestion.focus();
  });

  function selectTab(tab) {
    go(() => {
      state.tab = tab.id.slice("tab-".length);
    });
    fromStart = true;
    openTab();
  }

  elTabs.forEach((tab, i) => {
    tab.addEventListener("click", () => selectTab(tab));
    // The keys of the tabs of the kit.
    tab.addEventListener("keydown", (e) => {
      if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
      const to = {
        ArrowRight: (i + 1) % elTabs.length,
        ArrowLeft: i - 1,
        Home: 0,
        End: -1,
      }[e.key];
      if (to === undefined) return;
      e.preventDefault();
      selectTab(elTabs.at(to));
      elTabs.at(to).focus({ preventScroll: true });
    });
  });

  elKind.addEventListener("change", () => {
    state.type = elKind.value;
    loadMemories();
  });

  elChannel.addEventListener("change", () => {
    state.channel = elChannel.value;
    loadMemories();
  });

  function showAllChannels() {
    state.channel = "all";
    loadMemories();
    elChannel.focus();
  }

  function clearSearch() {
    state.q = "";
    if (state.tab === "memories") {
      loadMemories();
    } else {
      window.clearTimeout(typing);
      writePlace();
      render();
    }
    elQ.focus();
  }

  elAll.addEventListener("click", () =>
    showMemories(() => {
      state.name = null;
      state.day = "";
    }),
  );

  /** Reads the next rows. The focus goes from the button to the first new row,
   * but not from "Look further": it stays in view for the next press. */
  async function pressMore({ currentTarget: btn }) {
    const list = lists[state.tab];
    if (list.loading) return;
    const before = list.list.children.length;
    await readMore(list);
    if (list.failure || (btn === elFurther && !btn.hidden)) return;
    // The reader can be at another place now.
    if (![btn, document.body].includes(document.activeElement)) return;
    const first = list.list.children[before];
    const control = first && first.querySelector("summary, a");
    if (control) control.focus();
    else focusLine();
  }

  elFurther.addEventListener("click", pressMore);
  for (const list of Object.values(lists))
    if (list.box)
      list.more.lastElementChild.addEventListener("click", pressMore);

  // The kit puts its button in the part after a render.
  question.box.addEventListener("kit:state", renderRetry);

  // "Try again" of a part.
  document.addEventListener("kit:retry", ({ target }) =>
    tryAgain(parts.filter((part) => part.box === target)),
  );

  // The list has its rows after a read, so the browser cannot find the place.
  window.history.scrollRestoration = "manual";
  readPlace();
  if (Number.isInteger(window.history.state?.n)) here = window.history.state.n;
  writePlace();
  loadCount();
  // The buttons of the names in a memory need their ids.
  if (admin) loadNames();
  if (state.tab !== "names") openTab();
})();
