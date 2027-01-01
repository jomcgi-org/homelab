"use strict";

const FILTERS = ["q", "channel", "tag", "author", "from", "to", "before"];
const form = document.querySelector("form");
const statusLine = document.querySelector("#status");
const results = ["#trail", "#children", "#photos", "#pages"].map((id) =>
  document.querySelector(id),
);
const [trail, children, photos, pages] = results;
let params = clean(new URLSearchParams(location.search));
let channels = [];
let request;

// Keep only the filters that have a value, in a fixed order.
function clean(source) {
  const next = new URLSearchParams();
  for (const key of FILTERS) {
    const value = (source.get(key) || "").trim();
    if (value) next.set(key, value);
  }
  return next;
}

// Discord names, captions, descriptions and tag paths are untrusted text.
function element(parent, kind, text) {
  const node = document.createElement(kind);
  if (text) node.textContent = text;
  parent.append(node);
  return node;
}

function address(next) {
  return next.toString() ? "?" + next.toString() : "./";
}

function filterLink(parent, label, key, value) {
  const next = new URLSearchParams(params);
  next.delete("before");
  next.set(key, value);
  const link = element(parent, "a", label);
  link.href = address(clean(next));
  link.dataset.filterKey = key;
  link.dataset.filterValue = value;
  return link;
}

function showTags(paths) {
  const parts = (params.get("tag") || "").split("/").filter(Boolean);
  filterLink(trail, "All tags", "tag", "");
  for (let i = 0; i < parts.length; i++) {
    element(trail, "span", "/");
    filterLink(trail, parts[i], "tag", parts.slice(0, i + 1).join("/"));
  }
  trail.lastElementChild.setAttribute("aria-current", "page");
  for (const path of paths || []) {
    filterLink(children, path.split("/").pop(), "tag", path);
  }
}

function showPhoto(photo) {
  const figure = element(photos, "figure");
  const link = element(figure, "a");
  link.href = photo.src;
  const img = element(link, "img");
  img.loading = "lazy";
  img.alt = photo.summary || photo.caption || "Image by " + photo.author;
  img.src = photo.src;
  const caption = element(figure, "figcaption");
  element(caption, "strong", photo.author);
  element(caption, "span", " · ");
  filterLink(caption, "#" + photo.channel, "channel", photo.channel_id);
  element(caption, "span", " · " + photo.date);
  if (photo.caption) element(caption, "p", photo.caption);
  if (photo.summary) element(caption, "p", photo.summary).className = "summary";
  const tags = element(caption, "div");
  for (const path of photo.tags || []) filterLink(tags, path, "tag", path);
  element(caption, "a", "Open in Discord ↗").href = photo.jump;
}

function addOption(parent, label, value) {
  element(parent, "option", label).value = value;
}

// Bot links can filter by name. A name that several channels share, or that
// no open channel has, stays in the list as its own choice.
function selectChannel() {
  const select = form.elements.channel;
  const filter = params.get("channel") || "";
  select.value = filter;
  if (select.value === filter) return;
  const name = filter.replace(/^#/, "").trim();
  const wanted = name.toLowerCase();
  const matches = channels.filter((item) => {
    const full = item.name.toLowerCase();
    const split = full.indexOf(" / ");
    return (
      item.id === name ||
      full === wanted ||
      (split >= 0 && full.slice(split + 3) === wanted)
    );
  });
  if (matches.length === 1) {
    select.value = matches[0].id;
    return;
  }
  // The name of a channel ID is unknown until the list loads.
  const isID = /^\d{15,}$/.test(name);
  addOption(select, isID ? "Selected channel" : "#" + name, filter);
  select.value = filter;
}

function showChannels() {
  const select = form.elements.channel;
  select.replaceChildren();
  addOption(select, "All channels", "");
  const isThread = (item) => item.name.includes(" / ");
  for (const [label, items] of [
    ["Channels", channels.filter((item) => !isThread(item))],
    ["Threads", channels.filter(isThread)],
  ]) {
    if (!items.length) continue;
    const group = element(select, "optgroup");
    group.label = label;
    for (const item of items) {
      const count = item.count > 0 ? " (" + item.count + ")" : "";
      addOption(group, "#" + item.name + count, item.id);
    }
  }
  selectChannel();
}

function showFilters() {
  for (const name of ["q", "tag", "author", "from", "to"]) {
    form.elements[name].value = params.get(name) || "";
  }
  if (["author", "from", "to"].some((key) => params.has(key))) {
    form.querySelector("details").open = true;
  }
  selectChannel();
}

function fail(message) {
  channels = [];
  showChannels();
  for (const node of results) node.replaceChildren();
  statusLine.textContent = message;
}

function show(data) {
  document.querySelector("h1").textContent = data.server;
  document.title = data.server + " · Image gallery";
  for (const node of results) node.replaceChildren();
  channels = data.channels || [];
  showChannels();
  showTags(data.children);
  for (const photo of data.images || []) showPhoto(photo);
  statusLine.textContent = "";
  if (!photos.childElementCount) {
    statusLine.textContent = params.toString()
      ? "No images match these filters."
      : "No images have been indexed in open channels yet.";
  }
  if (params.has("before")) filterLink(pages, "Newest images", "before", "");
  if (data.next) filterLink(pages, "Older images →", "before", data.next);
}

// The previous results stay until the new ones arrive. A new request cancels
// the one before it, so a late reply cannot replace a newer choice.
async function load(scroll) {
  request?.abort();
  const current = new AbortController();
  request = current;
  showFilters();
  pages.replaceChildren();
  const slow = setTimeout(() => {
    statusLine.textContent = "Loading images…";
  }, 400);
  try {
    const query = params.toString();
    const response = await fetch("api/images" + (query ? "?" + query : ""), {
      signal: current.signal,
    });
    const data = response.ok ? await response.json() : null;
    if (current.signal.aborted) return;
    if (data) {
      show(data);
      if (scroll !== undefined) window.scrollTo(0, scroll);
    } else {
      fail(
        response.status === 400
          ? "Check the search filters and dates."
          : "Images are unavailable. Try again shortly.",
      );
    }
  } catch {
    if (current.signal.aborted) return;
    fail("Could not load the gallery. Reload to try again.");
  } finally {
    clearTimeout(slow);
  }
}

function navigate(source, scroll) {
  const next = clean(source);
  if (next.toString() !== params.toString()) {
    // Back returns to the same place in the list.
    history.replaceState({ scroll: window.scrollY }, "");
    history.pushState(null, "", address(next));
    params = next;
  }
  load(scroll);
}

// The form has no page cursor, so a new filter starts at the newest images.
form.addEventListener("submit", (event) => {
  event.preventDefault();
  navigate(new URLSearchParams(new FormData(form)));
});

form.elements.channel.addEventListener("change", () => {
  navigate(new URLSearchParams(new FormData(form)));
});

// Links stay real links, so a modified click can open a new tab.
document.addEventListener("click", (event) => {
  const link = event.target.closest("a");
  if (
    !link ||
    event.defaultPrevented ||
    event.button !== 0 ||
    event.metaKey ||
    event.ctrlKey ||
    event.shiftKey ||
    event.altKey ||
    link.origin !== location.origin ||
    link.pathname !== location.pathname
  ) {
    return;
  }
  event.preventDefault();
  if (link.dataset.filterKey && link.dataset.filterKey !== "before") {
    const next = new URLSearchParams(params);
    next.delete("before");
    next.set(link.dataset.filterKey, link.dataset.filterValue || "");
    navigate(next, 0);
    return;
  }
  navigate(new URLSearchParams(link.search), 0);
});

window.addEventListener("popstate", (event) => {
  params = clean(new URLSearchParams(location.search));
  load(event.state?.scroll ?? 0);
});

history.replaceState(history.state, "", address(params));
load();
