// Display rules for the media manager.
const office = "application/vnd.openxmlformats-officedocument.";
const open = "application/vnd.oasis.opendocument.";
const names = {
  "video/quicktime": "MOV",
  "audio/mpeg": "MP3",
  "audio/mp4": "M4A",
  "text/plain": "Text",
  [office + "wordprocessingml.document"]: "Word",
  [office + "spreadsheetml.sheet"]: "Excel",
  [office + "presentationml.presentation"]: "PowerPoint",
  [open + "text"]: "ODT",
  [open + "spreadsheet"]: "ODS",
  [open + "presentation"]: "ODP",
};
const shown = ["jpeg", "png", "gif", "webp", "avif"].map((x) => "image/" + x);

export function typeName(mime) {
  return (
    names[mime] ??
    mime
      .split("/")[1]
      .replace(/^x-/, "")
      .split(".")
      .at(-1)
      .toUpperCase()
  );
}

export function typeNames(mimes) {
  return [...new Set(mimes.map(typeName))].join(", ");
}

// previewURL picks the smallest thumbnail that is at least this wide, or the
// largest one. It returns null when the browser has nothing to show.
export function previewURL(asset, source, width) {
  const sizes = Object.values(source.variations).sort(
    (a, b) => a.width - b.width,
  );
  const best = sizes.find((v) => v.width >= width) ?? sizes.at(-1);
  return best?.url ?? (shown.includes(asset.mime) ? source.url : null);
}
