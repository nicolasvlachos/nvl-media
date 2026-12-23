# Laravel Go adapter

Native integration for go.laravel.com v0.4.0. See [the full guide](../../docs/laravel-go.md).

```sh
cd adapters/laravel
go test -race ./...
```

This is a nested module. Keep Laravel imports here. It requires a tagged core. The replacement line only affects work in this checkout, because Go ignores it in applications.

For the real application regression suite, run `make laravel-host` from the checkout root with a dedicated PostgreSQL database. The [application test guide](../../docs/laravel-go.md#application-tests) also covers the optional `make herd` run.
