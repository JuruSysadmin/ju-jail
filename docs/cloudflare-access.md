# Cloudflare Access for the Ju-Jail API

For the permanent installation and staged Cloudflare rollout on the
operator's host, see [Runtime deployment](runtime-deployment.md).

The Go frontend accepts the Access assertion only in `cloudflare-access`
mode. It verifies RS256 against the Cloudflare team's JWKS, then sends the
verified Service Token Client ID to the supervisor through the private Unix
socket. The supervisor maps that ID to an operator-chosen principal and
scopes. Service Token secrets and JWTs never reach the supervisor or guest.

The API origin stays on loopback. A Tunnel does not itself authenticate the
origin, so keep Go-side JWT verification enabled even when `cloudflared`
also checks Access. The local unauthenticated mode is only for a trusted
development host and must be explicitly selected in both processes.

The route paths stay at `/v1`; the OpenAPI contract advances to `2.0.0` to
record the intentional authentication break. The [compatibility migration](openapi-compatibility.md)
documents the one-time oasdiff reference. The TypeScript SDK remains
`@ju-jail2/sdk` v0.2.0, published with the optional Access client settings.

## Access application and Service Token

1. In Cloudflare Zero Trust, create a self-hosted Access application for the
   public API hostname.
2. Add a **Service Auth** policy that includes only the intended Service
   Tokens. Do not add a Bypass policy. Record the application's AUD tag and
   the team's `https://<team>.cloudflareaccess.com` origin.
3. In **Access controls → Service credentials → Service Tokens**, create a
   token with an expiry that matches the operator's rotation policy. Cloudflare
   displays the Client Secret only at creation. Store it in the consuming
   Next.js server's secret store, never in the Ju-Jail runtime or browser.
4. To rotate, create a replacement token, update the consumer's secret, verify
   requests, then revoke the old token from the same Service Tokens page.
   Revoke a compromised token immediately. The stable Ju-Jail principal is
   configured from the token's Client ID, not its rotating secret or display
   name.

Cloudflare documents Service Token application JWTs as `type: "app"`, with
`common_name` equal to the `CF-Access-Client-Id` and an empty `sub`. Ju-Jail
uses that signed `common_name` as the lookup key; it does not treat user
`sub`, email, or unsigned forwarded headers as the service identity. The
JWT's `iss`, `aud`, `exp`, optional `nbf`, and RS256 signature are also
verified. See Cloudflare's [application token claims](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/application-token/)
and [JWT validation guidance](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/).

The Go verifier uses `golang-jwt/jwt/v5` for registered-claim validation
and the explicit algorithm allowlist, plus `MicahParks/keyfunc/v3` for JWKS
caching, refresh, and unknown-`kid` throttling. This keeps signature
verification and key handling in established libraries; the local HTTP
transport adds redirect refusal, timeout, and a 64 KiB response bound.
`jwt/v5` is MIT-licensed; `keyfunc/v3` and its `jwkset` storage are
Apache-2.0. `jwkset` and `x/time` are transitive dependencies. The selected
pair avoids a broader JOSE API for this RS256-only contract.

## Runtime configuration

Keep the supervisor's operator configuration root-owned and private. For
Cloudflare mode, set `auth_mode` and an explicit identity-to-principal map:

```json
{
  "auth_mode": "cloudflare-access",
  "access_principals": [
    {
      "service_identity": "<service-token-client-id>.access",
      "principal": {
        "id": "nextjs-agents",
        "scopes": [
          "sandbox:create",
          "sandbox:read",
          "sandbox:exec",
          "sandbox:files:read",
          "sandbox:files:write",
          "sandbox:stop"
        ]
      }
    }
  ],
  "socket": "/run/ju-jail/supervisor.sock",
  "workspace": "/var/lib/ju-jail/workspaces",
  "cgroup": "/sys/fs/cgroup/ju-jail",
  "manifest": "/var/lib/ju-jail/artifacts/agent.json",
  "kernel": "/var/lib/ju-jail/artifacts/vmlinux",
  "rootfs": "/var/lib/ju-jail/artifacts/guest.ext4",
  "firecracker": "/opt/ju-jail/firecracker/v1.17.0/firecracker",
  "jailer": "/opt/ju-jail/firecracker/v1.17.0/jailer",
  "frontend_uid": 944,
  "frontend_gid": 944,
  "guest_uid": 943,
  "guest_gid": 943,
  "max_sandboxes": 2,
  "default_ttl_seconds": 120,
  "max_ttl_seconds": 300
}
```

Run the non-root API frontend with the same auth mode and the application's
Cloudflare settings. The AUD tag and team domain are public identifiers, not
secrets:

```bash
runner supervisor --config /etc/ju-jail/supervisor.json
runner api --listen 127.0.0.1:8080 \
  --supervisor-socket /run/ju-jail/supervisor.sock \
  --auth-mode cloudflare-access \
  --access-team-domain https://<team>.cloudflareaccess.com \
  --access-audience <application-audience-tag>
```

Both processes reject an absent or invalid mode. The frontend and supervisor
compare the mode on each private request and fail closed if they disagree.
For trusted local development, set `"auth_mode": "local"` in the supervisor
configuration and pass `--auth-mode local` to the loopback frontend. A
Cloudflare configuration is rejected in local mode.

Scopes are operator-owned and deny by default. `sandbox:read` covers state
lookups; file reads and writes, execution, creation, and stop each require
their matching scope. The supervisor returns `404` for another principal's
sandbox so its existence is not disclosed. Idempotency keys are namespaced
by stable principal ID, and ownership survives Service Token rotation when
the replacement Client ID is mapped to the same principal.

## Tunnel configuration

Create and configure the Tunnel and DNS route in the Cloudflare dashboard.
Do not open a public host port or expose the supervisor socket. A local
`cloudflared` ingress can route only the public hostname to the loopback API:

```yaml
ingress:
  - hostname: sandbox-api.example.com
    service: http://127.0.0.1:8080
    originRequest:
      access:
        required: true
        teamName: <team>
        audTag:
          - <application-audience-tag>
  - service: http_status:404
```

`Protect with Access` on the origin is defense in depth. Cloudflare's
[origin parameters](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/origin-parameters/)
describe `access.required`, `teamName`, and `audTag`; the Go frontend still
validates the assertion itself. Do not add DNS, firewall, Tunnel, or Access
resources through this repository's commands.

## SDK use

Pass credentials only from server-side Next.js code. Do not use a
`NEXT_PUBLIC_` variable or call the SDK from a browser.

```ts
const sandbox = await Sandbox.create({
  baseUrl: process.env.JU_JAIL_BASE_URL,
  cloudflareAccess: {
    clientId: process.env.CF_ACCESS_CLIENT_ID!,
    clientSecret: process.env.CF_ACCESS_CLIENT_SECRET!,
  },
  templateId: "base",
  ttlSeconds: 300,
});
```

The SDK sends both Service Token headers on JSON, small-file, upload, and
download requests. With credentials it requires HTTPS for a remote origin;
HTTP is allowed only for loopback development. Fetch redirects are manual,
and the streaming transport does not follow redirects. Mutations are not
retried automatically.

## Revocation and key rotation

Cloudflare rotates Access signing keys automatically. Ju-Jail caches JWKS,
refreshes hourly, and refreshes at most once per five seconds for an unknown
`kid`; network operations have a five-second timeout and refresh errors are
logged without credentials. It never accepts a token whose signing key is
unknown or cannot be refreshed. Cloudflare retains a rotated key for seven
days; the assertion's own `exp` bounds acceptance of already-issued JWTs.
Revoking a Service Token prevents its future use at Access, but does not
invalidate an assertion that has already been issued before that JWT expires.
The actual window therefore depends on the Access application's token
validity and key-retention behavior; do not treat revocation as instantaneous.

## Local validation and Cloudflare smoke

The local tests use generated RSA keys and a controlled JWKS server; they do
not need a Cloudflare account. A real deployment still needs the manual smoke
below. Use an isolated test hostname, policy, and Service Tokens. Do not route
production traffic through the Tunnel or count local tests as Cloudflare
validation before every smoke check passes.

1. Start the configured supervisor and frontend, then configure one Service
   Auth policy and one Tunnel origin as above.
2. From a Node.js server with the published SDK, create a sandbox, run a
   command, upload and download a 30 MiB file, compare SHA-256, cancel a
   download, and stop the sandbox.
3. Repeat with a second Client ID mapped to another principal. Verify lookup,
   execution, file access, and stop against the first sandbox return `404`;
   verify a missing scope returns `403`.
4. Verify invalid credentials, no credentials, and direct access to the Go
   origin without a valid Access assertion are rejected. Check the systemd
   unit, cgroups, workspaces, and capacity after stop.
5. Confirm `Ju-Jail-Result` trailers survive the actual Cloudflare path. If
   the proxy drops them, downloads fail closed; do not publish the destination
   file. A local HTTP smoke cannot establish trailer behavior through the
   Cloudflare edge.

No real Cloudflare token, DNS change, privileged command, or account resource
was created or used during implementation.
