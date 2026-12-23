# Run the Laravel Go gallery

This is a complete loopback application with a Laravel session, a single editor, a product gallery, PostgreSQL, local disks, ClamAV and a separate conversion worker. Start with a checkout of the package, Go 1.27+, an empty PostgreSQL database owned by your test login, and a trusted ClamAV daemon with current signatures on loopback. Keep the demo off public networks.

## Start the application

In the root of the checkout, set `DATABASE_URL` to your disposable database URL. The example below uses an existing local login and database called `media_starter`. Adjust the login and port for your environment. Use the same shell for the commands below.

```sh
export DATABASE_URL="postgres://$(id -un)@127.0.0.1:5432/media_starter?sslmode=disable"
export CLAMD_ADDRESS=127.0.0.1:3310
export APP_KEY="base64:$(openssl rand -base64 32)"
export EDITOR_PASSWORD="$(openssl rand -hex 16)"
export MEDIA_ROOT="$(mktemp -d)"
export MEDIA_STARTER_BIN="$MEDIA_ROOT/starter"
(cd adapters/laravel && GOWORK=off go build -o "$MEDIA_STARTER_BIN" ./examples/starter)
"$MEDIA_STARTER_BIN" migrate --force
"$MEDIA_STARTER_BIN" nvl:media:doctor
"$MEDIA_STARTER_BIN" serve --host 127.0.0.1 --port 18496 &
starter_pid=$!
```

Check each step before continuing. Use the generated `EDITOR_PASSWORD` in a private local terminal. Open [Studio](http://127.0.0.1:18496/) in a modern browser and sign in. Browser mutations require same-origin fetch metadata and the framework's web CSRF checks. Session cookies use local HTTP in this example. The example never serves the storage directory as a static route.

## Try a real workflow

1. Upload a PNG or JPEG up to 8 MiB. The gallery holds 12 placements.
2. Select **Generate preview** and run `"$MEDIA_STARTER_BIN" nvl:media:drain` in the same shell. The manager polls briefly. Use **Refresh** after a later drain. A 4∶3 source at 800 × 600 fits the 640 × 420 preview box at 560 × 420.
3. Select **Detach**. In **Library**, search by filename, select **Unused** and choose **Search**. Check **Pin revision** before attaching the image again.
4. Stop the local server with `kill -INT "$starter_pid"`. Keep the database and storage directory together for subsequent sessions. Reset both together if discarding the demo.

## Repeat the browser regression

On a fresh, **empty** demo, use Node 22+ with Playwright and its Chromium executable available. The script uploads synthetic content and leaves a pinned fixture. For an external Playwright install, point `MEDIA_PLAYWRIGHT` to its `index.mjs` entry point.

```sh
STARTER_DISPOSABLE=yes node adapters/laravel/examples/starter/browser.mjs
```

For the local [Herd proxy](../../../../docs/laravel-go.md#herd-over-https), use the starter port 18496 instead of the integration fixture port. Set `STARTER_HERD=1` on both the server and browser regression to select the documented HTTPS hostname and secure session cookie. Supply `NODE_EXTRA_CA_CERTS` with the local Herd CA for Node. Preserve certificate verification. Remove the temporary proxy after testing.

## Adapt it

Replace [the example user provider](users.go), the single product resolver, the action policy and the tenant origins callback in [main.go](main.go). Use your own login routes, secure session settings, persistent keys, quotas, storage policy, and supervised worker. Permission to browse a tenant library is separate from permission to list the global catalog. The demo intentionally denies global catalog, administrative deletion and shared-source edits. Read the [cookbook](../../../../docs/cookbook.md) and [deployment checklist](../../../../docs/operations.md#operational-checklist).
