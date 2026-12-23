# Compatibility

The v1 modules follow [semantic versioning](https://go.dev/doc/modules/version-numbers). These surfaces stay compatible across v1 releases.

| Surface | Commitment |
|---|---|
| Go | Preserve documented exported types, functions, interfaces, sentinel errors and method signatures across v1 releases. Use keyed literals. Review changes to struct tags, comparability and promoted methods. Keep the core standard-library-only. |
| HTTP | Preserve the management paths, operation IDs, methods, body bounds, status codes, JSON shape and error codes in the default specifications and the opt-in profile. Treat host middleware differences explicitly. Keep file delivery, signed URL scope and range semantics under regression tests. |
| Data | Preserve existing migrations and ledger names. Use new forward migrations for changes. Preserve historical pins, persisted job payloads, upload replays and journal ownership across upgrades. Do not silently drop fields needed by existing workers. |
| Operations | Keep authorization, owner admission, immutable object writes and scanner checks mandatory. Document changes to queue behavior, cleanup deadlines, metric labels, storage readiness and toolchain requirements. |
| Scope | The host supplies identity, tenant isolation, quotas, storage policy, retention approval and monitoring. The legacy catalog is global. The optional library requires explicit host-supplied origins. Review this boundary before exposing catalog routes. |

## Checking a change

`make compatibility` compares the exported Go API, migration names, SQL and OpenAPI contracts with [the recorded baseline](compatibility.txt). Any difference needs a review, including additions. After reviewing an intended change, update the baseline:

```sh
GOWORK=off go run internal/scripts/compatibility.go > docs/compatibility.txt
```

The comparison cannot verify behavior, so run the [tests](testing.md) too.
