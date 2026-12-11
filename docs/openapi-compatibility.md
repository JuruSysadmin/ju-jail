# OpenAPI compatibility policy

The route paths remain `/v1`. The OpenAPI document version is `2.0.0` because
the protected API contract now requires Cloudflare Access Service Auth on the
existing sandbox operations. The original `1.0.0` contract allowed anonymous
requests on those routes; the new authenticated mode rejects them.

The reviewed comparison from commit
`9082e92e842eca396d77fcabccbfc33897af60a8` reported exactly eight breaking
changes, all `api-security-anonymous-access-removed`: create, lookup, stop,
command execution, small-file read/write, and streaming upload/download. No
other breaking changes were reported. Added `401`, `403`, and ownership-aware
`404` responses are additive.

`openapi-v2-reference.yaml` is the approved compatibility snapshot for this
one-time migration. CI uses it only when the comparison base is the exact
pre-migration commit above. It continues to run oasdiff with `--fail-on ERR`;
the snapshot contains no general ignore rule. Once the migration is based on
any later commit, CI compares against that commit's `docs/openapi.yaml` as
usual. Breaking changes such as removing a route therefore remain errors.

The SDK adds an optional `cloudflareAccess` client option and keeps its
existing local defaults and operation signatures, so this is additive for
existing SDK consumers. The package version advanced from `0.1.0` to `0.2.0`
under pre-1.0 semver. The public package name remains `@ju-jail2/sdk`.
