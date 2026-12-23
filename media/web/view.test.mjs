import { test } from "node:test";
import assert from "node:assert/strict";
import { previewURL, typeName, typeNames } from "./view.mjs";

test("file types have short names", () => {
  const names = {
    "image/jpeg": "JPEG",
    "image/heic": "HEIC",
    "video/quicktime": "MOV",
    "audio/mpeg": "MP3",
    "audio/mp4": "M4A",
    "text/plain": "Text",
    "application/pdf": "PDF",
    "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
      "Word",
    "application/vnd.oasis.opendocument.spreadsheet": "ODS",
    "application/msword": "MSWORD",
    "application/x-notes": "NOTES",
    "application/vnd.acme.plan": "PLAN",
  };
  for (const [mime, name] of Object.entries(names))
    assert.equal(typeName(mime), name);
  assert.equal(
    typeNames(["image/jpeg", "image/png", "image/jpeg"]),
    "JPEG, PNG",
  );
});

const sizes = (...widths) =>
  Object.fromEntries(
    widths.map((width) => ["w" + width, { width, url: "/w" + width }]),
  );

test("previews use the smallest thumbnail that is sharp enough", () => {
  const asset = { mime: "video/mp4" };
  const pick = (...widths) =>
    previewURL(asset, { url: "/original", variations: sizes(...widths) }, 600);
  assert.equal(pick(1280, 320, 640), "/w640");
  assert.equal(pick(320, 160), "/w320");
  assert.equal(pick(1280, 2000), "/w1280");
});

test("originals are previews only when browsers can show them", () => {
  const preview = (mime) =>
    previewURL({ mime }, { url: "/original", variations: {} }, 600);
  for (const mime of ["image/jpeg", "image/gif", "image/avif"])
    assert.equal(preview(mime), "/original");
  for (const mime of ["image/heic", "image/tiff", "video/mp4", "text/csv"])
    assert.equal(preview(mime), null);
});
