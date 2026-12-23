// Run only with an empty disposable starter database and local disks.
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
const { chromium } = await import(
  process.env.MEDIA_PLAYWRIGHT
    ? pathToFileURL(resolve(process.env.MEDIA_PLAYWRIGHT))
    : "playwright"
);
const origin =
  process.env.STARTER_HERD === "1"
    ? "https://nvl-media.test"
    : "http://127.0.0.1:18496";
const { EDITOR_PASSWORD, MEDIA_STARTER_BIN, MEDIA_SHOTS } = process.env;
assert(
  EDITOR_PASSWORD &&
    MEDIA_STARTER_BIN &&
    process.env.STARTER_DISPOSABLE === "yes",
  "Use a disposable starter and follow README.md",
);
const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1280, height: 820 } });
page.setDefaultTimeout(8500);
const errors = [];
page.on("pageerror", (e) => errors.push(e.name));
page.on("response", (r) => {
  if (r.status() >= 400) console.log(r.status(), new URL(r.url()).pathname);
});
page.on("dialog", (dialog) => dialog.accept());
const button = (name) => page.getByRole("button", { name, exact: true });
const shot = async (label) => {
  if (MEDIA_SHOTS)
    await page.screenshot({
      path: resolve(MEDIA_SHOTS, label + ".png"),
      fullPage: true,
    });
};
const idle = () =>
  page.locator("#items[aria-busy=false]").waitFor({ state: "attached" });
async function fits() {
  assert(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  );
}
try {
  assert.equal(
    (await page.request.get(origin + "/manager/index.html")).status(),
    403,
  );
  assert.equal(
    (await page.request.get(origin + "/media/api/library")).status(),
    401,
  );
  await page.goto(origin);
  await page.getByLabel("Password").fill(EDITOR_PASSWORD);
  await button("Open gallery").click();
  await page.waitForURL(origin + "/manager/index.html");
  await idle();
  await page.getByText("No files attached").waitFor();
  await shot("empty");
  const file = await page.evaluate(() => {
    const canvas = document.createElement("canvas");
    canvas.width = 800;
    canvas.height = 600;
    const c = canvas.getContext("2d");
    c.fillStyle = "#f1c295";
    c.fillRect(0, 0, 800, 600);
    c.fillStyle = "#fcf3d9";
    c.beginPath();
    c.arc(540, 230, 110, 0, Math.PI * 2);
    c.fill();
    for (let j = 0; j < 3; j++) {
      c.fillStyle = ["#38755b", "#2e5e56", "#193345"][j];
      c.beginPath();
      c.moveTo(0, 600);
      for (let x = 0; x <= 800; x++)
        c.lineTo(x, 320 + 80 * j + Math.sin(x / 140 + j * 1.1) * 70);
      c.lineTo(800, 600);
      c.fill();
    }
    return canvas.toDataURL().split(",")[1];
  });
  const input = page.locator("#file");
  await input.setInputFiles({
    name: "empty.png",
    mimeType: "image/png",
    buffer: Buffer.alloc(0),
  });
  await page.getByText(/non-empty/).waitFor();
  await input.setInputFiles({
    name: "Sunrise.png",
    mimeType: "image/png",
    buffer: Buffer.from(file, "base64"),
  });
  await page.getByText("File uploaded.").waitFor();
  await page.locator("article img").evaluate((img) => img.decode());
  const queued = page.waitForResponse(
    (r) => r.status() === 202 && r.url().endsWith("/conversions/preview"),
  );
  await button("Generate preview").click();
  await queued;
  await promisify(execFile)(MEDIA_STARTER_BIN, ["nvl:media:drain"]);
  await page.getByText("Conversion ready.").waitFor();
  assert.deepEqual(
    await page.locator("article img").evaluate(async (img) => {
      await img.decode();
      return [img.naturalWidth, img.naturalHeight];
    }),
    [560, 420],
  );
  await shot("gallery");
  await button("Detach").click();
  await page.getByText("No files attached").waitFor();
  await button("Browse library").click();
  await page.getByText("Sunrise.png").waitFor();
  // The unattached asset still shows its generated preview in the library.
  assert.deepEqual(
    await page.locator("article img").evaluate(async (img) => {
      await img.decode();
      return [img.naturalWidth, img.naturalHeight];
    }),
    [560, 420],
  );
  await page.getByRole("searchbox").fill("none.jpg");
  await button("Search").click();
  await page.getByText("No matching files").waitFor();
  await button("Clear filters").click();
  await page.getByRole("searchbox").fill("SUN");
  await page.getByLabel("Unused").check();
  await button("Search").click();
  await idle();
  await page.getByLabel("Pin revision").check();
  await button("Attach").click();
  await page.getByText(/Pinned/).waitFor();
  await page.setViewportSize({ width: 375, height: 812 });
  await fits();
  await shot("mobile");
  await button("Library").click();
  await idle();
  await fits();
  await button("Clear filters").click();
  await page.getByText("Already attached").waitFor();
  await fits();
  assert.deepEqual(errors, []);
  console.log(
    "Starter passed: guest denial, sign in, empty file, upload, download, worker, detach, search, reuse, pin, mobile layout",
  );
} catch (error) {
  await shot("failure");
  console.error(
    "Page",
    new URL(page.url()).pathname,
    await page
      .locator("#notice")
      .textContent({ timeout: 300 })
      .catch(() => ""),
    errors,
  );
  throw error;
} finally {
  await browser.close();
}
