"use strict";

const params = new URLSearchParams(location.search);
const form = document.querySelector("form");
const statusLine = document.querySelector("#status");

// Discord names, captions, descriptions and tag paths are untrusted text.
function element(parent, kind, text) {
  const node = document.createElement(kind);
  if (text) node.textContent = text;
  parent.append(node);
  return node;
}

function filterLink(parent, label, key, value) {
  const next = new URLSearchParams(params);
  next.delete("before");
  next.delete(key);
  if (value) next.set(key, value);
  element(parent, "a", label).href = "?" + next.toString();
}

function showTags(children) {
  const trail = document.querySelector("#trail");
  const parts = (params.get("tag") || "").split("/").filter(Boolean);
  filterLink(trail, "All tags", "tag", "");
  for (let i = 0; i < parts.length; i++) {
    element(trail, "span", "/");
    filterLink(trail, parts[i], "tag", parts.slice(0, i + 1).join("/"));
  }
  trail.lastElementChild.setAttribute("aria-current", "page");
  const tags = document.querySelector("#children");
  for (const path of children || []) {
    filterLink(tags, path.split("/").pop(), "tag", path);
  }
}

function showPhoto(parent, photo) {
  const figure = element(parent, "figure");
  const link = element(figure, "a");
  link.href = photo.src;
  const img = element(link, "img");
  img.loading = "lazy";
  img.alt = photo.summary || photo.caption || "Image by " + photo.author;
  img.src = photo.src;
  const caption = element(figure, "figcaption");
  element(caption, "strong", photo.author);
  element(caption, "span", " · #" + photo.channel + " · " + photo.date);
  if (photo.caption) element(caption, "p", photo.caption);
  if (photo.summary) element(caption, "p", photo.summary).className = "summary";
  const tags = element(caption, "div");
  for (const path of photo.tags || []) filterLink(tags, path, "tag", path);
  element(caption, "a", "Open in Discord ↗").href = photo.jump;
}

async function loadGallery() {
  for (const name of ["q", "tag", "author", "from", "to"]) {
    form.elements[name].value = params.get(name) || "";
  }
  form.querySelector("details").open = ["author", "from", "to"].some((key) =>
    params.get(key),
  );
  const response = await fetch("api/images" + location.search);
  if (!response.ok) {
    statusLine.textContent =
      response.status === 400
        ? "Check the search filters and dates."
        : "Images are unavailable. Try again shortly.";
    return;
  }
  const data = await response.json();
  document.querySelector("h1").textContent = data.server;
  document.title = data.server + " · Image gallery";
  const select = form.elements.channel;
  for (const item of data.channels || []) {
    element(select, "option", "#" + item.name).value = item.id;
  }
  const filter = params.get("channel") || "";
  // Bot links can filter by name, including names shared by several channels.
  select.value = filter;
  if (filter && !select.value) {
    element(select, "option", filter).value = filter;
    select.value = filter;
  }
  showTags(data.children);
  const photos = document.querySelector("#photos");
  for (const photo of data.images || []) showPhoto(photos, photo);
  statusLine.textContent = "";
  if (!photos.childElementCount) {
    statusLine.textContent = location.search
      ? "No images match these filters."
      : "No images have been indexed in open channels yet.";
  }
  const pages = document.querySelector("#pages");
  if (params.has("before")) filterLink(pages, "Newest images", "before", "");
  if (data.next) filterLink(pages, "Older images →", "before", data.next);
}

loadGallery().catch(() => {
  statusLine.textContent = "Could not load the gallery. Reload to try again.";
});
