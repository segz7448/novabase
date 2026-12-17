# App firewall, rule simulator, service tokens and API discovery

These features are built into the NovaBase server. They do not contact an external security, identity, analytics, or routing service. All are optional. The IP firewall and normal NovaBase authorization stay in force. The App Firewall is not a replacement for app authentication or a way to prove a client owns a host or header.

## Configure a local rule file

Set `NOVABASE_REQUEST_POLICY` to a local JSON file and restart NovaBase. A configured policy that fails validation stops startup rather than silently serving without protection. Keep server access to change or remove the file and restart if a rule locks out Studio or a health check. First simulate a draft from Studio under **Access > Request policy**. For an existing public cache, purge previously cached protected responses when activating a rule. Config is read once at startup. No HTTP endpoint commits policy changes.

```json
{
  "firewall": [
    {"id":"note-catalog-edits","action":"log","match":{"hosts":["shop.example.test"],"paths":["/catalog/*"],"methods":["POST"]}},
    {"id":"read-catalog","action":"allow","match":{"hosts":["shop.example.test"],"paths":["/catalog/*"],"methods":["GET"]}},
    {"id":"block-catalog-other","action":"block","match":{"hosts":["shop.example.test"],"paths":["/catalog/*"]}}
  ]
}
```

Rules run in file order. `log` records a match and continues. The first `allow` or `block` ends app firewall evaluation. No match means allow; firewall allow means continue through all other access checks. Missing selector fields do not restrict matching. Values within `hosts`, `paths` or `methods` are alternatives; all header conditions must match. Hostnames are case-insensitive, ports are ignored, and `*.example.test` matches subdomains but not the apex. No forwarding header is trusted as the host. Paths are decoded and case-sensitive; `/catalog/*` covers `/catalog` and its descendants, not `/catalogue`. GET rules also match HEAD. Noncanonical paths and escaped slash/backslash are rejected while any application firewall or service gate is configured. A native collection selector matches the trusted collection name and ID aliases as well as the request URL spelling.

Header conditions are `{ "name": "X-Example", "op": "present" }`, `absent`, `equals`, or `prefix`; the last two take a `value` and match only a single field value. Never put secrets in a firewall condition. Header names are case-insensitive and values are case-sensitive. Rule hits are counted in memory; `log` and `block` emit a rule ID and action at most once per minute per rule. Headers, body, host, URL and token are not included in those firewall events. Shared caching is disabled for paths under a rule or service gate, even if a specific request would not match the header or method conditions.

## Preview without sending a request

Studio's simulator takes a synthetic `host`, `path`, `method`, optional `headers` and `query` (objects of arrays), and an optional `firewallDraft`. A draft replaces the active firewall for this preview only. The same firewall evaluator is used live. The simulator reports ordered hits, the terminal match and any service gate IDs. It does not authenticate the sample, update counters, run target routes, talk to a remote host or change configuration. App firewall preview is separate from the IP firewall and normal app authorization. Use fake header/query values. Optional cache/redirect adapters may take `site` and `sitePath`; their output is a preview, not a guarantee a cache or redirect will be served. No header/rewrite rule system is installed by this module.

## Require a service JWT on chosen routes

Add an `issuers` array with entries like `{"issuer":"https://issuer.example.test","keys":[{"kid":"service-2026","algorithm":"EdDSA","publicKeyPem":"-----BEGIN PUBLIC KEY-----\n...\n-----END PUBLIC KEY-----\n"}]}`. Use real public keys only. Use PKIX `PUBLIC KEY` PEM, never a private key or shared secret. Supported algorithms are Ed25519 (`EdDSA`), P-256 (`ES256`) and RSA 2048–4096 (`RS256`). Keys are pinned by exact `iss` and `kid`, with their algorithm fixed. There is no remote JWKS lookup. During rotation configure old and new public keys, switch the signer, then remove the old key; configuration changes require a restart.

Add `serviceRoutes` such as `[{"id":"import-service","paths":["/api/integrations/import"],"methods":["POST"],"issuers":["https://issuer.example.test"],"audience":"nova-import"}]`. All matching gates apply. `Authorization: Bearer <JWT>` must have a valid signature, configured issuer, exact audience membership and unexpired `exp`. A present `nbf` or `iat` must not be in the future. A missing or invalid token returns 401. Use TLS and short-lived, audience-specific tokens. Do not log token text. Use independent signing keys and audiences per trust boundary. The gate does not revoke already signed tokens before expiration, other than by removing the trusted key. It does not replace collection authorization and does not log in a NovaBase user or superuser. Custom Go handlers can obtain the issuer and subject with `requestpolicy.ServiceIdentity(e.Request.Context())`. Do not accept a corresponding claim from a client-supplied header.

Internal HTTP operations (such as collection batch operations) also run the gate and application firewall on the effective operation with inherited Authorization. These are HTTP controls, not a guard around direct database access or independently exposed protocols or custom handlers not using NovaBase's server. Test all intended entry points.

## Find undocumented routes in use

Set `NOVABASE_DISCOVERY_OPENAPI` to the OpenAPI 3 JSON contract you publish. Expand referenced path items first, and use full paths as deployed (including `/api`). The server reads the file once at startup, or leaves discovery disabled when it is not set. Studio shows successful registered `/api/...` operations that are missing from that contract, including method, route template, hits and first/last seen. It does not include generic 404s, blocked or failed requests, or the request-policy admin endpoints. Paths with placeholders are compared without their placeholder names. Built-in collection routes use the known canonical name so the existing `openapi export` file works; no record IDs or live path captures enter the catalog. Do not put secrets in registered route names.

The discovery table is in memory, capped at 2,048 missing operations and reset on restart. It does not retain bodies, raw paths, headers, query strings, tokens, client identifiers or IP addresses. NovaBase's separate existing request logger is unchanged. This reports traffic actually observed, not a static listing of every route in the codebase.
