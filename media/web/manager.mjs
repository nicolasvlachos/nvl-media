import { createMediaClient } from "./media.mjs";
import { previewURL, typeName, typeNames } from "./view.mjs";

const $ = (id) => document.getElementById(id);
const { api, type, owner, slot } = document.body.dataset;
const scope = { owner_type: type, owner_id: owner, slot };
const client = createMediaClient(api, {
  headers() {
    const token = document.cookie
      .split("; ")
      .find((x) => x.startsWith("XSRF-TOKEN="));
    return token ? { "X-XSRF-TOKEN": decodeURIComponent(token.slice(11)) } : {};
  },
});
const items = $("items");
const picker = $("file");
const filters = $("filters");
const sizes = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });
const size = (n) =>
  n >= 1048576
    ? sizes.format(n / 1048576) + " MiB"
    : n >= 1024
      ? sizes.format(n / 1024) + " KiB"
      : n + " B";
let library = false,
  limits,
  next,
  busy = false,
  query = {},
  placed = [];
function notice(message = "", error = false) {
  $("notice").textContent = message;
  $("notice").className = error ? "error" : "";
}
function report(err) {
  const messages = {
    401: "Sign in again to continue.",
    403: "You do not have permission for this action.",
    404: "The file or placement has changed. Refresh and try again.",
    409: "This slot changed or is full. Refresh and check its contents.",
    413: "The upload exceeds a configured limit.",
    503: "Media is temporarily unavailable. Try refreshing.",
  };
  notice(
    messages[err.status] ??
      (err.status === 400
        ? "Check the " + (err.field ?? "request") + " and try again."
        : "Unable to reach the media service. Try refreshing."),
    true,
  );
}
async function run(action) {
  if (busy) return;
  busy = true;
  items.setAttribute("aria-busy", "true");
  notice();
  document.querySelectorAll("button").forEach((b) => (b.disabled = true));
  try {
    await action();
  } catch (e) {
    report(e);
  } finally {
    busy = false;
    items.setAttribute("aria-busy", "false");
    document.querySelectorAll("button").forEach((b) => (b.disabled = false));
    $("upload").disabled = !limits || full();
    $("upload-label").textContent = replace() ? "Replace file" : "Upload file";
  }
}
function full() {
  return limits?.slot.max_files > 1 && placed.length >= limits.slot.max_files;
}
function replace() {
  return limits?.slot.max_files === 1 && placed.length > 0;
}
function node(tag, text) {
  const n = document.createElement(tag);
  n.textContent = text;
  return n;
}
function button(parent, label, fn, quiet = true) {
  const b = node("button", label);
  b.type = "button";
  if (quiet) b.className = "quiet";
  b.onclick = () => run(fn);
  parent.append(b);
  return b;
}
function href(path) {
  const u = new URL(path, location.origin);
  if (u.origin !== location.origin || !path.startsWith("/"))
    throw new TypeError("Expected local delivery");
  return u.href;
}
function card(asset, source, row) {
  const article = node("article", "");
  const preview = node("a", "Open original");
  preview.className = "preview";
  preview.href = href(source.url);
  preview.target = "_blank";
  preview.rel = "noopener";
  // Cards are about 300 CSS pixels wide, on screens with double density.
  const picture = previewURL(asset, source, 600);
  if (picture) {
    const img = new Image();
    img.alt = "Open " + asset.filename;
    img.loading = "lazy";
    img.onerror = () => {
      preview.textContent = "Preview unavailable · Open original";
    };
    img.src = href(picture);
    preview.replaceChildren(img);
  }
  article.append(preview);
  const meta = node(
    "p",
    [
      typeName(asset.mime),
      size(asset.size),
      "Revision " + asset.revision,
      row?.attachment.pinned_revision ? "Pinned" : "",
    ]
      .filter(Boolean)
      .join(" · "),
  );
  meta.className = "meta";
  const actions = node("div", "");
  actions.className = "actions";
  article.append(node("h2", asset.filename), meta, actions);
  if (!row) {
    if (placed.some((r) => r.asset.id === asset.id))
      actions.append(node("p", "Already attached"));
    else if (full()) actions.append(node("p", "Slot full"));
    else {
      const check = node("input", "");
      check.type = "checkbox";
      const pin = node("label", "Pin revision");
      pin.prepend(check);
      actions.append(pin);
      button(
        actions,
        replace() ? "Replace" : "Attach",
        async () => {
          if (
            replace() &&
            !confirm(
              "Replace this placement? The existing asset will stay in storage.",
            )
          )
            return;
          await client.attach({
            ...scope,
            replace: replace(),
            body: { asset_id: asset.id, pin_revision: check.checked },
          });
          await show(false);
          notice("File attached.");
        },
        false,
      );
    }
  } else {
    const attachment = row.attachment.id;
    for (const [label, v] of Object.entries(row.variations)) {
      const a = node("a", label + " ↗");
      a.href = href(v.url);
      a.target = "_blank";
      a.rel = "noopener";
      actions.append(a);
    }
    for (const label of limits.slot.conversion_labels ?? []) {
      if (
        !limits.slot.conversion_mimes.includes(asset.mime) ||
        Object.hasOwn(row.variations, label) ||
        row.attachment.pinned_revision
      )
        continue;
      button(actions, "Generate " + label, async () => {
        const job = await client.queueConversion({ asset: asset.id, label });
        for (let i = 0; i < 12; i++) {
          const { state } = await client.conversionStatus({
            ...scope,
            attachment,
            job: job.job_id,
          });
          if (state === "ready") {
            await refresh();
            notice("Conversion ready.");
            return;
          }
          if (["failed", "obsolete"].includes(state)) {
            notice(
              "Conversion " + state + ". Refresh to check the latest revision.",
              true,
            );
            return;
          }
          notice(
            state === "pending"
              ? "Waiting for the worker…"
              : "Making the thumbnail…",
          );
          await new Promise((resolve) => setTimeout(resolve, 750));
        }
        notice("Still waiting for the worker. Refresh to check again.");
      });
    }
    button(actions, "Detach", async () => {
      if (
        !confirm(
          "Detach " + asset.filename + "? The asset will stay in storage.",
        )
      )
        return;
      await client.detach({ ...scope, attachment });
      await refresh();
      notice("File detached. The stored asset is unchanged.");
    });
  }
  return article;
}
function empty() {
  const view = $("empty").content.cloneNode(true);
  view.querySelector("h2").textContent = library
    ? "No matching files"
    : "No files attached";
  view.querySelector("p").textContent = library
    ? "Try another filename or clear the search filters."
    : "Upload a file or choose an existing asset from the library.";
  const b = view.querySelector("button");
  b.textContent = library ? "Clear filters" : "Browse library";
  b.onclick = () => {
    if (library) filters.reset();
    run(() => show(true));
  };
  items.append(view);
}
async function refresh(append = false) {
  if (!append) {
    const [budget, rows] = await Promise.all([
      client.uploadLimits(scope),
      client.listResources(scope),
    ]);
    limits = budget;
    placed = rows;
    const info = budget.slot;
    picker.accept = info.mimes.join(",");
    $("limits").textContent =
      typeNames(info.mimes) +
      " · " +
      size(budget.max_raw_bytes) +
      " per file" +
      (info.max_files
        ? " · " + rows.length + " of " + info.max_files + " attached"
        : "");
    $("count").textContent = rows.length;
    items.replaceChildren();
    $("more").hidden = true;
  }
  if (library) {
    const page = await client.searchLibrary({
      ...query,
      after: append ? next : undefined,
      limit: 18,
    });
    items.append(...page.items.map((item) => card(item.asset, item)));
    next = page.next;
    $("more").hidden = !next;
  } else items.append(...placed.map((r) => card(r.asset, r, r)));
  if (!items.childElementCount) empty();
}
async function show(browse) {
  library = browse;
  filters.hidden = !library;
  $("placed").setAttribute("aria-pressed", String(!library));
  $("browse").setAttribute("aria-pressed", String(library));
  const q = new FormData(filters);
  query = {
    q: q.get("q"),
    tag: q.get("tag"),
    order: q.get("order"),
    unused: q.has("unused"),
  };
  await refresh();
}
$("refresh").onclick = () => run(() => refresh());
$("placed").onclick = () => run(() => show(false));
$("browse").onclick = () => run(() => show(true));
$("more").onclick = () => run(() => refresh(true));
filters.onsubmit = (e) => {
  e.preventDefault();
  run(() => show(true));
};
$("upload").onclick = () => picker.click();
picker.onchange = () => {
  const file = picker.files[0];
  picker.value = "";
  if (!file) return;
  run(async () => {
    if (!file.size || file.size > limits.max_raw_bytes) {
      notice(
        "Choose a non-empty file up to " + size(limits.max_raw_bytes) + ".",
        true,
      );
      return;
    }
    if (
      replace() &&
      !confirm(
        "Replace this placement? The existing asset will stay in storage.",
      )
    )
      return;
    notice("Uploading " + file.name + "…");
    await client.upload({
      ...scope,
      mode: replace() ? "replace" : "attach",
      body: file,
    });
    await show(false);
    notice("File uploaded.");
  });
};
run(() => show(false));
