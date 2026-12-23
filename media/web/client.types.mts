import {
  createMediaClient,
  type LibraryPage,
  type MediaClient,
  type Resource,
} from "./media.mjs";
const client: MediaClient = createMediaClient();
const slot = { owner_type: "team", owner_id: "one", slot: "gallery" };
const rows: Promise<Resource[]> = client.listResources(slot);
const page: Promise<LibraryPage> = client.searchLibrary({
  order: "newest",
  unused: true,
  limit: 5,
});
page.then(({ items, next }) => {
  const image: string | undefined = items[0]?.variations.thumb?.url;
  // @ts-expect-error library pages contain items, not catalog assets
  void items[0]?.filename;
  void image;
  return client.searchLibrary({ order: "newest", after: next });
});
client.upload({ ...slot, filename: "example.png", body: new Blob() });
client.attach({ ...slot, body: { asset_id: "id", pin_revision: true } });
// @ts-expect-error a part requires an exact checksum
client.putPart({ session: "s", number: 1, body: new Blob() });
// @ts-expect-error the host supplies tenant scope
client.searchLibrary({ tenant: "another" });
// @ts-expect-error placements use an attachment identifier
client.detach({ ...slot, asset: "id" });
// @ts-expect-error unsupported sort
client.searchLibrary({ order: "random" });
void rows;
client.upload({
  ...slot,
  body: new File(["photo"], "photo.png"),
  pin_revision: true,
  deduplicate: false,
});
const asset = "asset-id";
client.replaceSource({ asset, expected_revision: 1, body: new Blob() });
// The form may carry the revision itself, or it can be a separate argument.
client.replaceSource({ asset, body: new FormData() });
client.replaceSource({ asset, expected_revision: 1, body: new FormData() });
// @ts-expect-error raw bytes require the revision being replaced
client.replaceSource({ asset, body: new Blob() });
