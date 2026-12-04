# Digest: Web Bot Auth + RFC 9421 (+ RFC 9530, 8941, 7517, 7638, 8037)

Engineering digest of the frozen primary sources only. Every fact cites `ALIAS:line`
(1-based line numbers of the frozen file). Identifiers are copied verbatim. Items marked
`DIFFERS FROM SPEC` disagree with `docs/SPEC.md`; items marked `OPEN QUESTION` are gaps or
contradictions in the sources. Values marked `[computed]` were derived locally by this
digest's verification run and do not appear verbatim in any frozen file.

## 0. Sources and aliases

All paths are relative to `testdata/specs/upstream/`.

| Alias | Path | Status / date |
|---|---|---|
| `P02` | `webbotauth/draft-meunier-webbotauth-httpsig-protocol-02.txt` | Standards Track, 18 August 2026 (`P02:7-9`). **Primary.** |
| `D00` | `webbotauth/draft-meunier-webbotauth-httpsig-directory-00.txt` | Standards Track, 26 June 2026 (`D00:7-9`) |
| `A05` | `webbotauth/draft-meunier-web-bot-auth-architecture-05.txt` | Informational, 2 March 2026 (`A05:7-9`) |
| `D05` | `webbotauth/draft-meunier-http-message-signatures-directory-05.txt` | Standards Track, 2 March 2026 (`D05:7-9`) |
| `R9421` | `rfc/rfc9421.txt` | HTTP Message Signatures |
| `R9530` | `rfc/rfc9530.txt` | Digest Fields |
| `R8941` | `rfc/rfc8941.txt` | Structured Field Values |
| `R7517` | `rfc/rfc7517.txt` | JWK |
| `R7638` | `rfc/rfc7638.txt` | JWK Thumbprint |
| `R8037` | `rfc/rfc8037.txt` | OKP / Ed25519 JOSE |

Lineage (why `P02` is primary):
- `A05` was renamed to `draft-meunier-webbotauth-httpsig-protocol` (`P02:2319-2321`).
- `D05` was renamed to `draft-meunier-webbotauth-httpsig-directory` (`D00:748-750`).
- `D00` was then folded into the protocol draft "with its IANA registrations" in `-01`
  (`P02:2277-2278`). `P02` is newer than `D00` (18 Aug vs 26 Jun 2026) and supersedes both.

**DIFFERS FROM SPEC (naming):** SPEC §5.1 item 5 cites
`draft-meunier-web-bot-auth-architecture`. That draft name is superseded by
`draft-meunier-webbotauth-httpsig-protocol` (`P02:2321`), and the separate directory draft
no longer exists as a separate document (`P02:2277-2278`).

**OPEN QUESTION (SF version):** `P02` normatively references Structured Fields as
**RFC 9651** (`P02:1386-1389`), but only RFC 8941 is frozen (`R8941`). `D00` still cites
RFC 8941 (`D00:457-460`). The differences between 9651 and 8941 cannot be checked from the
frozen sources. Everything Web Bot Auth needs (Dictionary, String, Token, Inner List,
Byte Sequence, Integer) is in `R8941`.

---

## 1. Web Bot Auth (primary: `P02`)

### 1.1 Identity model (affects what "verified" means)

- The identifier is the **HTTPS URL the verifier fetched**. For the `directory` type, that is
  the well-known URI, not the value the client sent (`P02:343-351`).
- An unresolved `Signature-Agent` is only a claim. Verifiers "MUST NOT attach policy to it"
  until it has been resolved and the key it provides verifies the request (`P02:353-357`).
- A verifier "MUST NOT attribute a request to a Signature-Agent URL unless it made this
  association". It makes the association by resolving the URL, at request time or ahead of
  it, or through §5.5.3 (redistributed material) (`P02:419-425`).
- If the same (URL, keys) pair comes from several sources, the newer one wins. The order is
  by when the pair was produced: a directory-response signature's `created`, or the fetch
  time for a directory the verifier resolved itself (`P02:427-432`).
- With no URL (discovery failed with nothing cached, redistributed material without proof,
  or the header absent), the identifier falls back to the **keyid thumbprint**. There is no
  rotation in this mode (`P02:397-408`).
- `keyid` cannot carry continuity across a key rotation, because it is derived from the key
  material (`P02:378-380`).

### 1.2 Signing profile: required covered components and parameters

| Requirement | Source |
|---|---|
| Cover **at least one** of `@authority` (RFC 9421 §2.2.3) or `@target-uri` (§2.2.2) | `P02:521-525` |
| `created` MUST be present | `P02:527-530` |
| `expires` MUST be present | `P02:527-532` |
| `keyid` MUST be "a base64url JWK SHA-256 Thumbprint", per RFC 7638 §3.2 for RSA and EC and per RFC 8037 Appendix A.3 for ed25519 | `P02:534-536` |
| `tag` "MUST be web-bot-auth" (exact value: `web-bot-auth`) | `P02:538` |
| Expiry RECOMMENDED to be no more than 24 hours | `P02:547` |
| A signed request MUST carry `Signature-Agent` | `P02:399`, `P02:621-622` |
| The `Signature-Agent` member "keyed to the signature label MUST be signed as a component" | `P02:622-624` |
| Resulting minimal covered set: `("@authority" "signature-agent";key="sig1")` | `P02:629-631` |
| Optional narrowing (SHOULD; omitting them stays conformant): `@method`, `@path`, `@target-uri`, `@query-param` | `P02:565-582` |
| No component covers the body. An Agent that needs body coverage MUST send and cover `Content-Digest` (RFC 9530). Not required by the draft. | `P02:584-587` |
| `nonce`: replay protection is deferred to RFC 9421 §7.2.2; "no additional nonce requirements" | `P02:683-685` |
| `alg`: not required by the profile. The test vectors include `;alg="rsa-pss-sha512"` / `;alg="ed25519"` | `P02:1886`, `P02:1998` |

Example request headers (`P02:705-713`):
```
Signature: sig=abc==
Signature-Input: sig=("@authority" "signature-agent";key="sig");created=1700000000;expires=1700011111;keyid="ba3e64==";tag="web-bot-auth"
Signature-Agent: sig="https://signer.example.com"
```
(The values are illustrative and not valid; `abc==` and `ba3e64==` are placeholders.)

The three headers of a signed request are `Signature`, `Signature-Input` and
`Signature-Agent` (`P02:715-721`).

**Scope warning:** a signature over `@authority` alone verifies against any method, path or
body sent to that authority until it expires (`P02:549-555`, `P02:1855-1862`).

### 1.3 Algorithms allowed

- Algorithms "should be registered with IANA as part of HTTP Message Signatures Algorithm
  registry" (`P02:540-542`). The RFC 9421 initial registry is `rsa-pss-sha512`,
  `rsa-v1_5-sha256`, `hmac-sha256`, `ecdsa-p256-sha256`, `ecdsa-p384-sha384`, `ed25519`
  (`R9421:2971-2993`).
- **HMAC is forbidden:** "Implementations MUST NOT use shared HMAC defined in Section 3.3.3"
  (`P02:1042-1046`). Effective set: `rsa-pss-sha512`, `rsa-v1_5-sha256`,
  `ecdsa-p256-sha256`, `ecdsa-p384-sha384`, `ed25519`.
- In the directory JWKS, "The alg parameter is restricted to algorithms registered in the
  HTTP Signature Algorithms section" of the IANA registry (`P02:888-891`).
- The test vectors exercise only `rsa-pss-sha512` and `ed25519` (`P02:1864-2141`).
- **OPEN QUESTION:** a JWK `alg` member normally carries JOSE names (for example `EdDSA`).
  `P02:888-891` instead requires HTTP-signature registry names (for example `ed25519`). No
  frozen example shows a JWK with `alg`. Recommendation: ignore JWK `alg`, derive the
  algorithm from `kty`/`crv` plus the `alg` signature parameter, and require them to agree
  (`R9421:2122-2126`).
- **OPEN QUESTION (key size):** the sources set no minimum RSA key size. RFC 9421 lists this
  as an application requirement (`R9421:2210-2211`).

### 1.4 `keyid` = JWK SHA-256 thumbprint

- RFC 7638 algorithm: build a JSON object with **only the required members**, no whitespace
  or line breaks, members ordered lexicographically by code point, then hash the UTF-8 octets
  (`R7638:132-145`, `R7638:367-370`).
- Required members: EC `crv`,`kty`,`x`,`y`; RSA `e`,`kty`,`n` (`R7638:287-305`). OKP
  (Ed25519): `crv`,`kty`,`x` (`R8037:157-159`). The thumbprint of a private JWK is the
  thumbprint of its public part (`R7638:316-320`).
- Characters MUST NOT be escaped (`R7638:372-376`). Integers are serialized without a fraction
  or exponent (`R7638:388-394`).
- Encoding is base64url without padding (`P02:534`; `R7638:265-268` example output has no `=`).
- Known-answer vectors:
  - RSA example JWK `R7638:180-191` gives `NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs`
    (`R7638:268`).
  - Ed25519 canonical input `R8037:489-490` gives
    `kPrK_qmxVWaYVA9wwBF6Iuo3vVzz7TxHCTwXBygrS4k` (`R8037:494-495`).
  - RFC 9421 `test-key-ed25519` (`R9421:4602-4608`) gives
    `poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U`. This is the `keyid` used in `P02:1997`;
    recomputed `[computed]` and it matches.
  - RFC 9421 `test-key-rsa-pss` (`R9421:4525-4556`) gives
    `oD0HwocPBSfpNy5W3bpJeyFGY_IQ_YpqxSjQ3Yd-CLA`, used in `P02:1885`; recomputed
    `[computed]` and it matches.
  - RFC 9421 `test-key-ecc-p256` (`R9421:4577-4584`) gives
    `ydQXMtvbsOsZyFir-Y7A8t7fKEM1gbKPvyFkdpu4fvI` `[computed]` (not present in any frozen file).
- A `kid` in a JWK served at the well-known URI is optional. If present it "MUST be set to the
  thumbprint", so verifiers match `keyid` against `kid` (`P02:871-876`). For `jwks_uri`/`cimd`
  key sets, `kid` is operator-chosen, and a verifier that cannot match it computes
  thumbprints instead (`P02:878-880`).
- **OPEN QUESTION (non-conformant example):** the directory example in `P02:915-925` (and the
  same JWK in `D00:516-526`, `A05:485-495`) uses `"kid": "NFcWBst6DXG-N35nHdzMrioWntdzNZghQSkjHNMMSjw"`
  with `"x": "JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"`. The thumbprint of that `x` is
  `poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U` `[computed]`, which `P02:2098` itself uses as
  `kid`. **Verifiers must compute the thumbprint and never trust `kid`.**
- **OPEN QUESTION (`nbf`/`exp` in JWK):** the examples carry `"nbf": 1712793600, "exp": 1715385600`
  (`P02:922-923`). RFC 7517 defines no such JWK members (`R7517:287-527` lists `kty`, `use`,
  `key_ops`, `alg`, `kid`, `x5u`, `x5c`, `x5t`, `x5t#S256`), and no draft defines their
  semantics. Unknown members are allowed. Recommended policy: if present, enforce
  `nbf <= now < exp`. This is local policy, not a spec requirement.

### 1.5 `Signature-Agent` header

- **Type:** a Dictionary Structured Field (RFC 8941 §3.2). Member values **MUST be String
  Items** containing a URI whose scheme **MUST be `https`**. If values are not valid
  URI-references, "the entire header field MAY be ignored" (`P02:591-595`).
- **`type` parameter:** a Token on each member naming the discovery mechanism. If absent, its
  value is `directory`. A verifier that does not support a `type` value MUST ignore that
  member and MUST NOT infer the mechanism from path, media type or body (`P02:597-602`).
  Defined types: `directory`, `jwks_uri`, `cimd` (`P02:823-836`).
- **Legacy sf-string form:** earlier versions used a bare String. A verifier **MAY** accept it
  and treat it as a single-member dictionary whose key is the label of the signature that
  covers it. **Signers MUST send the dictionary form.** The two forms are distinguishable
  because a String begins with `"` and a dictionary key does not (`P02:604-610`). Legacy
  vectors cover it as `"signature-agent"` with no `key` parameter (`P02:1935-1936`,
  `P02:2046-2047`).
- **It is a covered component:** the member keyed to the signature's label MUST be signed as a
  component (`P02:621-624`). Through RFC 9421 §2.1.2 that is `"signature-agent";key="<member-key>"`.
  The component value is the strictly re-serialized member value, for example
  `"https://signature-agent.test"` with quotes (`P02:1882`; `R9421:852-860`).
- Examples (`P02:882-884`):
  ```
  Signature-Agent: sig1="https://signature-agent.test"
  Signature-Agent: sig1="https://signature-agent.test/jwks.json";type=jwks_uri
  Signature-Agent: sig1="https://signature-agent.test/card";type=cimd
  ```
- **Multiple signatures:** each signer MUST provide a `Signature-Agent` member for its label.
  A verifier MUST NOT attribute a signature to a member that signature does not cover
  (`P02:635-639`). An outer signer that covers `"signature";key=X` MUST also cover
  `"signature-input";key=X` and every component listed there (`P02:641-645`). Verifiers MUST
  validate each signature independently (`P02:665-666`). Example: `P02:1816-1832`.
- **Relabeling:** intermediaries may relabel the `Signature` dictionary member
  (`R9421:3447-3453`), but "MUST NOT alter the key of a Signature-Agent member that is covered
  by a signature it is not able to recompute" (`P02:1083-1085`).
- **OPEN QUESTION (member key vs. label):** `P02:622-623` requires signing "its member keyed to
  the signature label", and the examples follow it (`sig`/`sig` at `P02:708,713`;
  `agent`/`agent` and `browser`/`browser` at `P02:1818-1826`). But **every `P02` test vector
  uses label `sig2` with member key `agent2`** (`P02:1911-1912`, `P02:2023-2024`). Since labels
  can also be relabeled in transit (`R9421:3452-3453`), a verifier cannot rely on
  key == label. Recommended verifier rule: accept only `signature-agent` members that are
  **actually covered** by the signature (`P02:638-639`). Require exactly one covered
  `"signature-agent";key=K` (or the legacy bare `"signature-agent"`), and do not require
  `K == label`.

### 1.6 Key directory

- **Well-known path:** `/.well-known/http-message-signatures-directory`. Suffix
  `http-message-signatures-directory` is registered as permanent (`P02:1250-1264`). Example:
  `GET /.well-known/http-message-signatures-directory` (`P02:908-910`).
- **`directory` type resolution:** the member value "MUST be the ASCII serialization of an
  origin" (RFC 6454 §6.2). A verifier MUST ignore a member carrying anything else, though an
  empty path `/` MAY be accepted. Resolve the well-known URI at that origin (`P02:825-830`).
- **`jwks_uri`:** resolve the member value as a JWK Set URI (`P02:832`). **`cimd`:** resolve
  it as an OAuth Client ID Metadata Document, which supplies `jwks` or `jwks_uri`
  (`P02:834-836`).
- **HTTP status / redirects:** every resource fetched "MUST be served with a 200 (OK)"
  status. All other statuses are discovery failures, and the verifier "MUST NOT automatically
  follow HTTP redirects" (`P02:845-848`). **OPEN QUESTION (internal inconsistency):**
  `P02:1110-1111` (SSRF section) still says "Verifiers SHOULD limit redirect depth". Follow the
  stricter rule (`P02:847-848`, and changelog `P02:2252`): no redirects.
- **Identifier normalization:** the identifier is the URL the verifier resolved, with query
  and fragment discarded. It is compared after RFC 3986 §6.2.2/§6.2.3 normalization, octet for
  octet (`P02:850-860`).
- **Media type:** HTTPS is mandatory. At the well-known URI the response MUST use
  `application/http-message-signatures-directory+json` (`P02:901-903`). Template: no required
  or optional parameters, encoding "binary" (`P02:1276-1307`). Example request
  `Accept: application/http-message-signatures-directory+json` (`P02:910`).
- **JSON format:** a JWK Set per RFC 7517 §5 (`P02:888-889`). The object MUST have a `keys`
  member whose value is an array of JWKs (`R7517:529-531`). Unknown members MUST be ignored
  (`R7517:539-540`). Implementations SHOULD ignore JWKs with unknown `kty`, missing required
  members or out-of-range values (`R7517:546-549`). The verifier SHOULD validate the format and
  reject malformed entries (`P02:905-906`). Example `P02:912-925`.
- **Key selection:** by the `keyid` parameter of `Signature-Input` (`P02:868-869`,
  `P02:625-627`). Key lookup "MUST be keyed on the (URL, key) pair, not on the key alone"
  (`P02:807-812`).
- **Rotation:** publish the new key, keep the old one until it expires, then remove it.
  Removing a key deactivates it once caches expire. There is no revocation mechanism
  (`P02:929-945`, `P02:1029-1034`).
- **Redistributed key material** (keys not fetched by the verifier): it MUST NOT be used to
  attribute to a URL unless it carries a valid directory-response signature (Appendix B) whose
  `expires` has not passed. Otherwise the identifier is the thumbprint. A control plane polling
  directories is resolving, not redistributing (`P02:964-977`).
- **DIFFERS FROM SPEC / OPEN QUESTION (built-in keys):** SPEC §5.1 allows "built-in keys from
  the configuration" next to `trusted_key_directories`. Under `P02:419-425` and `P02:964-970`,
  config-provided keys that AgentGate did not fetch can verify signatures, but the identifier
  is then the **thumbprint**, not the `Signature-Agent` URL, unless the config also carries a
  valid directory-response signature. The config schema needs either a thumbprint-keyed
  identity for built-in keys or a stored signed directory response.

### 1.7 Signing the directory response (possession proof), `P02` Appendix B

- It is OPTIONAL in practice: "RECOMMENDED that a directory server construct and include one
  HTTP Message Signature per key", and each key SHOULD provide one signature (`P02:1536-1544`).
  It is only needed for domain binding or redistributed material. A verifier that only needs
  the URL "can skip the whole appendix" (`P02:1525-1529`). The changelog says it is optional
  for directly resolved keys (`P02:2254-2255`).
- **MUST cover:** `@authority` with the `req` flag (that is `"@authority";req`), and
  `content-digest` (RFC 9530) (`P02:1546-1552`).
- **MUST include params:** `created`, `expires`, `keyid` (thumbprint as in §1.4), and
  `tag="http-message-signatures-directory"` (`P02:1554-1577`).
- **Verifier:** MUST validate the signature with the key provided by the directory, and MUST
  validate `Content-Digest` against the response body. If either fails, the proof is invalid
  (`P02:1579-1582`). It MUST reject a directory-response signature whose `created` is in the
  future (`P02:1585-1588`).
- Expiry guidance: set `expires` well beyond any republication interval (`P02:1719-1726`).
- Full worked example (Ed25519, deterministic): §3.4 below (`P02:2077-2141`).

### 1.8 Caching and failure handling

| Rule | Source |
|---|---|
| Use normal HTTP caching (Cache-Control, Expires, Date, ETag, Last-Modified). Do not fetch per request. Background refresh with jitter is allowed. | `P02:1652-1658` |
| Verifiers SHOULD cache directory contents and refresh on expiration | `P02:940-942` |
| Negative cache entries should expire after **no more than five minutes**. They are throttling state, not proof of invalidity. | `P02:1662-1665` |
| Network/TLS/5xx failures are transient. Use bounded exponential backoff with jitter and respect `Retry-After`. | `P02:1667-1671` |
| A directory that **resolves without the key** is evidence and replaces the cache (a removed key stops verifying). A directory that **fails to resolve** "MUST NOT evict a cached entry". | `P02:1160-1166` |
| On discovery failure the verifier MUST NOT attribute the request to that URL. It may still verify with a key held by other means (thumbprint identity); otherwise the request is unverified. | `P02:1149-1158` |
| Coalesce concurrent fetches; apply per-directory and per-origin concurrency limits | `P02:1645-1648` |
| SSRF: response byte limit after decoding, maximum key count, wall-clock timeout, redirect limit, block private, loopback and link-local ranges | `P02:1098-1115` |
| Three outcomes: `verified` / `invalid` / `unverified`. Treat `unverified` as a bot-management signal, not as success or failure. | `P02:1604-1617` |
| Fallback must not turn an unverifiable signature into a trusted identity | `P02:1748-1750` |
| An unsigned request is not evidence about the sender | `P02:1187-1196` |
| Origin SHOULD refuse `Signature` headers over an unsecured channel | `P02:1013-1014` |
| Test keys (including the RFC 9421 examples) MUST NOT be used in production. Verifiers SHOULD reject known test keys in directories or config. | `P02:1131-1134` |
| A precomputed signature MUST NOT be treated as a long-lived credential | `P02:1138-1141` |
| Proxies SHOULD NOT strip `Signature`/`Signature-Agent`. Verifying at a proxy and passing a local assertion is allowed (local policy). | `P02:1057-1060`, `P02:1759-1762` |

Status codes (all MAY/SHOULD):
- `400 Bad Request` MAY be sent if parsing `Signature`, `Signature-Input` or
  `Signature-Agent` fails in steps 1-3 (`P02:789-792`).
- `403 Forbidden` SHOULD be used when requesting a signature with `Accept-Signature`
  (`P02:757-764`).
- `429 Too Many Requests` MAY be sent when a signature or nonce is used more often than policy
  permits (`P02:766-769`).

`Accept-Signature` syntax: a Dictionary whose member values are Inner Lists of covered
components with requested params. `created`/`expires` carry no value in a request
(`R9421:2732-2778`).

### 1.9 Verifier procedure (AgentGate profile, composed from the sources)

1. Require TLS; refuse signatures received over plaintext (`P02:1013-1014`).
2. Parse `Signature-Input` and `Signature` as RFC 8941 Dictionaries, and `Signature-Agent`
   as a Dictionary (or as a legacy String when the value starts with `"`) (`R9421:2485-2491`,
   `R9421:2519-2525`, `P02:591-610`). On parse failure: MAY return 400 (`P02:789-792`). Each
   label MUST appear in both `Signature-Input` and `Signature` (`R9421:2479-2481`).
3. Select signatures whose `tag` is exactly `web-bot-auth`; others MAY be discarded
   (`P02:794-795`). Validate each selected signature independently (`P02:665-666`).
4. Check profile requirements (`R9421:2083-2087`, `R9421:2217-2221`):
   - `created`, `expires`, `keyid` and `tag` are present (`P02:527-538`).
   - `@authority` or `@target-uri` is covered (`P02:521-525`).
   - Exactly one covered `"signature-agent";key=K` member, or the legacy `"signature-agent"`,
     exists in the `Signature-Agent` header (`P02:621-624`; see the §1.5 OPEN QUESTION).
   - `expires > now`. `created` is not in the future beyond local skew, and the window is no
     longer than policy allows (24 h recommended) (`P02:547`, `P02:1697-1698`,
     `R9421:2192-2198`).
   - **OPEN QUESTION:** the sources set no clock-skew tolerance; choose a config value.
5. Resolve the URL from the covered `Signature-Agent` member. The scheme must be `https`
   (`P02:593`); `type` defaults to `directory` (`P02:600`).
   - For `directory`, the value must be an origin (`P02:825-829`).
   - **AgentGate (SPEC §5.1):** only URLs on the `trusted_key_directories` allowlist may be
     fetched. Others are `unverified` (allowed: fetching is MAY, `P02:801-805`).
6. Obtain the key set from the cache, or by fetching
   `https://<origin>/.well-known/http-message-signatures-directory`:
   - 200 only, no redirects (`P02:845-848`).
   - Content-Type `application/http-message-signatures-directory+json` (`P02:901-903`).
   - SSRF limits apply (`P02:1098-1115`).
   - Respect the caching and negative-caching rules (§1.8).
7. Select the key whose **computed thumbprint** equals `keyid`, scoped to that URL's key set
   (`P02:807-812`, `P02:871-876`). If none matches: re-fetch (subject to cache rules) or mark
   `unverified` (`P02:797-805`).
8. Determine the algorithm:
   - It must be in the allowed set, with no HMAC (`P02:1042`, `R9421:2104-2107`).
   - It must be consistent with the key type and with `alg` if present; a mismatch is a
     failure (`R9421:2122-2126`, `R9421:3685-3691`).
9. Rebuild the signature base with RFC 9421 §2.5 and verify with HTTP_VERIFY
   (`R9421:2128-2143`). Never compare by re-signing (`R9421:3656-3668`).
10. Optional nonce replay check: an atomic check-and-record within the enforcement scope
    (`P02:1687-1695`).
11. Outcome: `verified` with identifier = normalized well-known URL (`P02:343-351`,
    `P02:850-860`), `invalid`, or `unverified` (`P02:1604-1613`).

### 1.10 Differences: successor drafts (`P02`, `D00`) vs the `-05` drafts named in SPEC

| Topic | `-05` (`A05`/`D05`) | Successor (`P02`, and `D00` where noted) |
|---|---|---|
| `Signature-Agent` presence | RECOMMENDED; agent "MAY send" it (`A05:327-331`, `A05:413-420`) | **MUST** on every signed request (`P02:399`, `P02:621-622`, `P02:2232-2235`) |
| Member key | "RECOMMENDED that the key matches the signature label" (`A05:345`) | "member keyed to the signature label MUST be signed" (`P02:622-623`), contradicted by its own vectors (see §1.5) |
| `type` parameter | none (`D05:188-208`) | `directory` (default) / `jwks_uri` / `cimd` (`D00:194-213`, `P02:597-602`, `P02:823-836`) |
| URI schemes | `https` (RECOMMENDED), `http`, `data` (`D05:194-205`) | `https` only (`P02:593`); `D00` still allowed `http` and `data` (`D00:215-234`) |
| Directory over HTTPS | SHOULD (`D05:173`) | MUST (`P02:901`) |
| Discovery HTTP | not specified | 200 only, no redirects (`P02:845-848`) |
| Nonce | agents SHOULD send a base64url nonce; 64 bytes RECOMMENDED; unique within the validity window (`A05:354-361`) | deferred to RFC 9421, no extra rules (`P02:683-685`, `P02:2257-2258`) |
| Directory response signature components | `@authority;req` only, SHOULD (`D05:245-262`) | `@authority;req` + `content-digest`, MUST once a signature is produced (`P02:1546-1552`); `D00` added `content-digest` as SHOULD (`D00:267-273`) |
| Keys without a valid directory signature | clients SHOULD ignore them (`D05:264-266`, `D00:297-298`) | signature optional for directly resolved keys (`P02:2254-2255`, `P02:1582-1584`) |
| Identity | key-centric | URL-centric, (URL, key) lookup, thumbprint fallback (`P02:341-432`, `P02:2280-2290`) |
| Relabeling guidance | an intermediary changing the member key MUST update the components; the example reuses an unchanged signature (`A05:646-678`) | MUST NOT alter a covered member key (`P02:1083-1085`); the old guidance was corrected (`P02:2308`) |
| Human-tied keys | "MUST NOT be tied to a specific human" (`A05:692-696`) | non-normative guidance (`P02:1211-1215`, `P02:2249-2250`) |
| Directory example | `"keys": { ... }`, an object and not an array, so not a valid JWKS (`A05:485-495`) | `"keys": [ ... ]` (`P02:915-925`) |
| Test vectors without `Signature-Agent` | present (`A05:798-829`, `A05:935-980`) | dropped (`P02:2232-2235`) |

**OPEN QUESTION (`A05` vector quality):** `A05`'s dictionary-form vectors A.1.2
(`A05:849-872`) and A.2.2 (`A05:991-1023`) **do not verify** against their own bases with
the RFC 9421 test keys `[computed]`. Even the deterministic Ed25519 signature does not match.
The A.1.1, A.1.3, A.2.1 and A.2.3 vectors do verify `[computed]`. Use only `P02` vectors for
dictionary-form tests. `A05:357` says the nonce is "base64url encoded", but its vectors use
standard base64 with `+` and `/` (for example `A05:814`).

---

## 2. RFC 9421 (HTTP Message Signatures)

### 2.1 Component identifiers

- A component identifier is a name (an HTTP field name or a registered derived name) plus
  parameters (`R9421:603-609`).
- Each identifier MUST occur only once per covered list. Parameter order must be preserved,
  but is not significant for equality (`R9421:611-623`).
- Component values MUST NOT contain `\n` (`R9421:626-627`).

**HTTP fields** (`R9421:641-800`):
- The name is lowercased (`R9421:643-647`). The value comes from the named header of the
  target message (`R9421:649-653`).
- Non-ASCII values MUST be encoded to ASCII first (`R9421:655-659`).
- Multiple instances are joined with `", "` (comma + single space) (`R9421:661-665`).
  Canonical algorithm: in message order, strip leading/trailing whitespace, replace obs-fold
  with a single space, join with `", "` (`R9421:696-718`). Example:
  `"cache-control": max-age=60, must-revalidate` (`R9421:747`).
- An empty field is allowed; its value is the empty string, so the line is
  `"x-empty-header": ` with a trailing SP (`R9421:750-761`).
- A missing field, or a value that cannot be obtained, is an error (`R9421:1837-1842`).

**Component parameters** (registry `R9421:3255-3275`):

| Param | Meaning | Source |
|---|---|---|
| `sf` | strict SF re-serialization of the field value (the application must know the SF type; otherwise error). Example `"example-dict";sf: a=1, b=2;x=1;y=2, c=(a b c)` | `R9421:767-769`, `R9421:802-840` |
| `key` | one Dictionary member, value = strict serialization of member value + its params (no key). Example `"example-dict";key="d": ?1`. A missing key is an error. | `R9421:771-772`, `R9421:842-889` |
| `bs` | each field instance wrapped as a Byte Sequence, then serialized as an SF List. Example `"example-header";bs: :dmFsdWUsIHdpdGgsIGxvdHM=:, :b2YsIGNvbW1hcw==:` | `R9421:774-776`, `R9421:891-961` |
| `req` | value taken from the **request** that triggered this response. Applies to fields and request-targeting derived components. MUST NOT be used when the target is a request (error). | `R9421:778-782`, `R9421:1530-1554`, `R9421:1748-1749`, `R9421:1820-1821` |
| `tr` | value taken from trailers | `R9421:784-788`, `R9421:963-1003` |
| `name` | REQUIRED for `@query-param`; the encoded parameter name | `R9421:1316-1319` |

Incompatible combinations: `bs` with `sf` or `key` (`R9421:790-797`). An unknown parameter
or incompatible parameters are errors (`R9421:1813-1818`).

### 2.2 Derived components (registry `R9421:3149-3197`)

Derived names start with `@`. Values must be printable characters and spaces, with no
newline and no leading or trailing whitespace (`R9421:1014-1018`, `R9421:1070-1072`).

| Identifier | Target | Value rule | Example base line | Source |
|---|---|---|---|---|
| `@method` | request | method as-is, case-sensitive, not transformed | `"@method": POST` | `R9421:1074-1094` |
| `@target-uri` | request | full target URI | `"@target-uri": https://www.example.com/path?param=value` | `R9421:1096-1114` |
| `@authority` | request | host[:port]; host lowercased, default port omitted. Use it instead of `host`. | `"@authority": www.example.com` | `R9421:1116-1143`, `R9421:3441-3445` |
| `@scheme` | request | lowercase scheme | `"@scheme": http` | `R9421:1145-1164` |
| `@request-target` | request | request-target as in the HTTP/1.1 request line; NOT RECOMMENDED for other HTTP versions | `"@request-target": /path?param=value` | `R9421:1166-1235` |
| `@path` | request | absolute path, no query, no `?`; empty path becomes `/`; no percent-decoding | `"@path": /path` | `R9421:1237-1260` |
| `@query` | request | entire query **including the leading `?`**, not decoded; an absent query gives `?` | `"@query": ?param=value&foo=bar&baz=bat%2Dman`, `"@query": ?` | `R9421:1262-1306` |
| `@query-param` | request | `;name="..."` REQUIRED. Value is decoded then re-encoded per HTML URL form serialization. A missing param is an error. A name occurring more than once MUST NOT be included. | `"@query-param";name="baz": batman` | `R9421:1308-1409` |
| `@status` | response | 3-digit code; MUST NOT be used in a request | `"@status": 200` | `R9421:1411-1432` |
| `@signature-params` | both | reserved; always the last line; MUST NOT be listed as a covered component | see §2.3 | `R9421:1434-1450`, `R9421:2005-2009` |

### 2.3 Signature parameters and the `@signature-params` line

- Parameters (`R9421:1455-1474`):
  - `created`: Integer UNIX time, no sub-seconds, RECOMMENDED.
  - `expires`: Integer.
  - `nonce`: String.
  - `alg`: String from the registry.
  - `keyid`: String.
  - `tag`: String.
- Parameter order is chosen by the signer and must not change afterwards (`R9421:1477-1480`,
  `R9421:1502-1503`).
- Serialization: an Inner List of String component identifiers (each with its own parameters)
  in signature-base order, followed by the signature params (`R9421:1482-1515`). Example
  `("@target-uri" "@authority" "date" "cache-control");keyid="test-key-rsa-pss";alg="rsa-pss-sha512";created=1618884475;expires=1618884775`
  (`R9421:1522-1524`).
- The `Signature-Input` member value MUST be the same serialized value used for
  `@signature-params` (`R9421:2500-2504`). When verifying, the `@signature-params` value is
  the `Signature-Input` value **without the label**, serialized per §2.3 (`R9421:2128-2134`).

### 2.4 Signature base construction (`R9421:1751-1942`)

ABNF (`R9421:1777-1785`):
```
signature-base = *( signature-base-line LF ) signature-params-line
signature-base-line = component-identifier ":" SP ( derived-component-value / *field-content )
component-identifier = component-name parameters
component-name = sf-string
derived-component-value = *( VCHAR / SP )
signature-params-line = DQUOTE "@signature-params" DQUOTE ":" SP inner-list
```

Algorithm (`R9421:1793-1868`):
1. For each covered component in order:
   - A duplicate identifier is an error.
   - Append the serialized identifier (name in double quotes, params outside the quotes), then
     `:`, then one SP, then the canonical value, then `\n`.
2. Append `"@signature-params": ` + the inner list.
3. Non-ASCII output is an error.

There is **no trailing newline** after the last line (`R9421:1940-1942`). Any unresolvable
component is an error, and no base is produced (`R9421:1870-1899`).

### 2.5 `Signature-Input` / `Signature` fields (RFC 8941)

- `Signature-Input`: a Dictionary. The key is the label; the value is an Inner List with
  signature params (`R9421:2485-2498`).
- `Signature`: a Dictionary. The key is the label; the value is a **Byte Sequence**
  `:base64:` (`R9421:2519-2534`).
- Both fields MUST be used, with the same set of labels. A label present in only one is an
  error (`R9421:2479-2481`).
- Labels are unique across all field instances (`R9421:2513-2515`, `R9421:2543-2544`).
- Trailers are allowed but NOT RECOMMENDED (`R9421:2506-2511`, `R9421:2536-2541`).
- Labels carry no semantics and may be relabeled. Use `tag` instead (`R9421:3447-3461`).

### 2.6 Creation and verification

- Create (`R9421:1962-2025`):
  - Choose the algorithm and key; set `created` (and `expires` if wanted).
  - Build the ordered covered set; signers of requests SHOULD cover `@method`, `@authority`
    or `@target-uri` (`R9421:1998-2000`).
  - Build the base, apply HTTP_SIGN, then base64 the bytes into `Signature`.
- Verify (`R9421:2058-2146`):
  1. Parse both fields and pick the signature by policy; error if none applies or if the
     `Signature-Input` label is missing.
  2. Parse the Inner List.
  3. Decode the Byte Sequence.
  4. Check application requirements.
  5. Resolve the key. An unknown or untrusted key MUST fail (`R9421:2097-2100`).
  6. Determine the algorithm: it must be in the allowed set, and every source must agree or
     the verification MUST fail (`R9421:2104-2126`).
  7. Rebuild the base.
  8. Run HTTP_VERIFY.
  Any error means failure.
- Applications MUST enforce their extra requirements (`R9421:2217-2225`). Example extra
  requirements: max age from `created`, reject past `expires`, forbid `alg`, unique nonce,
  required `tag` (`R9421:2186-2215`).
- Security notes:
  - Use the proper verify function for non-deterministic algorithms; never re-sign and
    compare (`R9421:3656-3668`).
  - Prevent key/algorithm downgrade (RSA-PSS vs v1.5, HMAC keyed with a public key)
    (`R9421:3670-3691`).
  - Use a strict SF parser (`R9421:3942-3962`).
  - Nonce and replay (`R9421:3366-3391`).

### 2.7 Algorithms (exact rules)

| Name (`alg`) | Sign / verify rule | Deterministic? | Source |
|---|---|---|---|
| `rsa-pss-sha512` | RSASSA-PSS (RFC 8017), hash SHA-512, MGF1 with SHA-512, **salt length 64 bytes** | no | `R9421:2260-2291` |
| `rsa-v1_5-sha256` | RSASSA-PKCS1-v1_5 with SHA-256 | yes (PKCS#1 v1.5) | `R9421:2293-2314` |
| `hmac-sha256` | HMAC (RFC 2104) with SHA-256 over the base; verification compares the bytes | yes | `R9421:2316-2334` |
| `ecdsa-p256-sha256` | ECDSA P-256 over SHA-256(base). Output is **raw `r‖s`, each big-endian, zero-padded to 32 octets: 64 octets total** (not DER) | no | `R9421:2336-2372` |
| `ecdsa-p384-sha384` | ECDSA P-384 over SHA-384. Raw `r‖s`, 48 + 48 = **96 octets** | no | `R9421:2374-2410` |
| `ed25519` | Ed25519 (RFC 8032 §5.1.6/5.1.7) over the base with **no prehash**. Signature is the 64-octet `R‖S`. | yes | `R9421:2412-2433` |
| JWS algorithms | allowed, but JOSE names are **not** used as `alg`; the base is the whole JWS Signing Input; never `none` | n/a | `R9421:2435-2459` |

Registry status for all six names is `Active` (`R9421:2971-2993`). Metadata params registry
(`R9421:3049-3070`): `alg`, `created`, `expires`, `keyid`, `nonce`, `tag`.

---

## 3. Test vectors: exact line ranges

### 3.0 Extraction rules (verified, see §3.5)

- `R9421` contains **no page breaks or form feeds**, so ranges are contiguous. Draft files
  (`P02`, `A05`) do have page breaks, but none fall inside the ranges listed below.
- Unwrap RFC 8792 single-backslash wrapping (announced by `NOTE: '\' line wrapping per RFC 8792`):
  if a line ends in `\`, drop the `\` and append the next line **with its leading whitespace
  removed**.
  - `R9421:5019-5024` (the B.4 base) contains such a wrap **without** a NOTE line. Unwrap it
    the same way.
- Indentation: strip **3 leading spaces** from `R9421` lines. In `P02`/`A05`, base, header and
  JSON blocks start at **column 0** (continuation lines start with 1 space), except
  `P02:2098-2100` (the JSON body, 3-space indent) and `P02:2104` (2-space indent).
- Base = lines joined with `\n`, **no trailing `\n`** (`R9421:1940-1942`).
- `test-request` body is `{"hello": "world"}` (18 bytes, no trailing LF; `R9421:4636-4638`).
  `test-response` body is `{"message": "good dog"}` (23 bytes; `R9421:4649-4651`). The
  `Content-Digest` values at `R9421:4634-4635` and `R9421:4647-4648` equal sha-512 of these
  exact bytes `[computed]`.
- RSA-PSS private key PEM: the RFC warns "some systems cannot produce or use all of these keys
  directly" (`R9421:4391-4394`). The PSS private key uses a PKCS#8 header
  (`MIIEvgIBADALBgkqhkiG9w0BAQo…`, `R9421:4493`) that differs from the `rsaEncryption` public
  key (`MIIBIjANBgkqhkiG9w0BAQEFAAOC…`, `R9421:4483`). If the Go PKCS#8 parser rejects it, load
  the private key from the JWK (`R9421:4525-4556`). Verification needs only the public key.

### 3.1 Appendix B.1 keys (`R9421`)

| Key | PEM public | PEM private | JWK | Unique anchor (line) |
|---|---|---|---|---|
| `test-key-rsa` (RSA 2048, `-----BEGIN RSA PUBLIC KEY-----` PKCS#1) | `4402-4409` | `4411-4437` (`-----BEGIN RSA PRIVATE KEY-----`) | `4443-4474` (wrapped) | `MIIBCgKCAQEAhAKYdtoeoy8zcAcR874L8cnZxKzAGwd7v36APp7Pv6Q2jdsPBRrw` (4403); `MIIEqAIBAAKCAQEAhAKYdtoeoy8zcAcR874L8cnZxKzAGwd7v36APp7Pv6Q2jdsP` (4412); `"kid": "test-key-rsa",` (4445) |
| `test-key-rsa-pss` (RSA 2048, PKCS#8) | `4482-4490` | `4492-4519` | `4525-4556` (wrapped) | `MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAr4tmm3r20Wd/PbqvP1s2` (4483); `MIIEvgIBADALBgkqhkiG9w0BAQoEggSqMIIEpgIBAAKCAQEAr4tmm3r20Wd/Pbqv` (4493); `"kid": "test-key-rsa-pss",` (4527) |
| `test-key-ecc-p256` | `4564-4567` | `4569-4573` (`-----BEGIN EC PRIVATE KEY-----`) | `4577-4584` | `MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEqIVYZVLCrPZHGHjP17CTW0/+D9Lf` (4565); `MHcCAQEEIFKbhfNZfpDsW43+0+JjUr9K+bTeuxopu653+hBaXGA7oAoGCCqGSM49` (4570); `"kid": "test-key-ecc-p256",` (4580) |
| `test-key-ed25519` | `4592-4594` | `4596-4598` | `4602-4608` | `MCowBQYDK2VwAyEAJrQLj5P/89iXES9+vFgrIy29clF9CC/oPPsw3c5D0bs=` (4593); `MC4CAQAwBQYDK2VwBCIEIJ+DYvh6SEqVTm50DFtMDoQikTmiCqirVv9mWG9qfSnF` (4597); `"kid": "test-key-ed25519",` (4605) |
| `test-shared-secret` (64 bytes, base64; **wrapped over 2 lines**) | — | `4617-4618` | — | `uzvJfB4u3N0Jy4T7NZ75MDVcr8zSTInedJtkgcu46YW4XByzNJjxBdtjUkdJPBt` (4617) |

PEM ranges include the `-----BEGIN/END-----` lines. Every anchor above occurs exactly once in
`R9421` `[computed: grep -c]`.

### 3.2 Appendix B.2 messages and cases (`R9421`)

Messages:
- `test-request`: `4630-4638`. Headers `4630-4636` (Content-Digest wrapped `4634-4635`), blank
  line `4637`, body `4638`. Anchor: `For requests, this test-request message is used:` (4626).
- `test-response`: `4644-4651`. Headers `4644-4649` (Content-Digest wrapped `4647-4648`),
  body `4651`. Anchor: `For responses, this test-response message is used:` (4640).

| Case | Alg / key | Message | Signature base | `Signature-Input` | `Signature` | Deterministic? | Anchors (unique) |
|---|---|---|---|---|---|---|---|
| B.2.1 minimal | `rsa-pss-sha512` / `test-key-rsa-pss` | test-request | `4664-4665` | `4672-4673` | `4674-4679` | **no** (verify only) | `"@signature-params": ();created=1618884473;keyid="test-key-rsa-pss"\` (4664); `Signature-Input: sig-b21=` (4672); `Signature: sig-b21=` (4674) |
| B.2.2 selective | `rsa-pss-sha512` / `test-key-rsa-pss`, `tag="header-example"` | test-request | `4708-4715` | `4722-4724` | `4725-4730` | **no** | `"@query-param";name="Pet": dog` (4711); `Signature-Input: sig-b22=` (4722); `Signature: sig-b22=` (4725) |
| B.2.3 full coverage | `rsa-pss-sha512` / `test-key-rsa-pss` | test-request | `4750-4761` | `4768-4770` | `4771-4776` | **no** | `"@signature-params": ("date" "@method" "@path" "@query" \` (4759); `Signature-Input: sig-b23=` (4768); `Signature: sig-b23=` (4771) |
| B.2.4 response | `ecdsa-p256-sha256` / `test-key-ecc-p256` | test-response | `4802-4808` | `4815-4817` | `4818-4819` | **no** | `"@signature-params": ("@status" "content-type" "content-digest" \` (4807); `Signature-Input: sig-b24=` (4815); `Signature: sig-b24=` (4818) |
| B.2.5 HMAC | `hmac-sha256` / `test-shared-secret` | test-request | `4837-4841` | `4848-4849` | `4850` | **yes** (byte-exact) | `"@signature-params": ("date" "@authority" "content-type")\` (4840); `Signature-Input: sig-b25=` (4848); `Signature: sig-b25=` (4850) |
| B.2.6 Ed25519 | `ed25519` / `test-key-ed25519` | test-request | `4864-4872` | `4879-4881` | `4882-4883` | **yes** (byte-exact) | `"@signature-params": ("date" "@method" "@path" "@authority" \` (4870); `Signature-Input: sig-b26=` (4879); `Signature: sig-b26=` (4882) |

No `alg` parameter appears in any B.2 case. The algorithm is implied by the key
(`R9421:1920-1922`, `R9421:4380-4384`).

### 3.3 Appendix B.3 / B.4 and in-body examples (`R9421`)

| Item | Lines | Deterministic? | Anchor (unique) |
|---|---|---|---|
| B.3 client request (mTLS, unsigned) | `4900-4906` | — | `The client makes the following request to the TLS-terminating proxy` (4897) |
| B.3 proxy's unsigned request with `Client-Cert` | `4915-4930` | — | `the following unsigned request:` (4911) |
| B.3 signature base (`ecdsa-p256-sha256` / `test-key-ecc-p256`) | `4942-4956` | **no** | `"client-cert": :MIIBqDCCAU6gAwIBAgIBBzAKBggqhkjOPQQDAjA6MRswGQYDVQQ\` (4946) |
| B.3 raw signature (plain base64, not an SF) | `4962-4963` | no | `xVMHVpawaAC/0SbHrKRs9i8I3eOs5RtTMGCWXm/9nvZzoHsIg6Mce9315T6xoklyy0y\` (4962) |
| B.3 signed request | `4970-4989`: `Signature-Input` `4984-4985`, `Signature` `4986-4987` | no | `Signature-Input: ttrp=` (4984); `Signature: ttrp=` (4986) |
| B.4 original signed request (`ed25519` / `test-key-ed25519`) | `5007-5015`: `Signature-Input` `5012-5013`, `Signature` `5014-5015` | **yes** | the first `GET /demo?name1=Value1&Name2=value2 HTTP/1.1` (5007; the string occurs 4×, use the first) |
| B.4 signature base | `5019-5024` (contains an unannounced `\` wrap at 5023) | yes | `"accept": application/json, */*` (5022) |
| B.4 variant: header + query added, **still valid** | `5033-5042` | — | `GET /demo?name1=Value1&Name2=value2&param=added HTTP/1.1` (5033) |
| B.4 variant: Date removed, Referer added, Accept collapsed, **still valid** | `5054-5061` | — | `Referer: https://developer.example.org/demo` (5056) |
| B.4 variant: field order changed, **still valid** | `5069-5077` | — | `The following message has been altered by reordering the field values` (5063) |
| B.4 variant: method and authority changed, **NOT valid** | `5086-5094` | — | `POST /demo?name1=Value1&Name2=value2 HTTP/1.1` (5086) |
| B.4 variant: Accept instances swapped, **NOT valid** | `5104-5112` | — | `The following message has been altered by changing the order of the` (5096) |
| §2.5 example base (`rsa-pss-sha512` / `test-key-rsa-pss`) | `1927-1936` | no | `Figure 1: Non-normative Example Signature Base` (1938) |
| §3.1 signature value for that base (raw base64) | `2035-2040` | no | `HIbjHC5rS0BYaa9v4QfD4193TORw7u9edguPh0AW3dMq9WImrlFrCGUDih47vAxi4L2\` (2035) |
| §3.2 signed message for that base | `2154-2171`: `Signature-Input` `2161-2163`, `Signature` `2164-2169` | no | `Signature: sig1=:HIbjHC5rS0BYaa9v4QfD4193TORw7u9edguPh0AW3dMq9WImrl\` (2164) |
| §2.4 signed response #1 (uses `req`; `ecdsa-p256-sha256`) | request `1560-1568`; base `1600-1611`; response `1617-1629`, `Signature` `1626-1627` | no | `Signature: reqres=:dMT/A/76ehrdBTD/2Xx8QuKV6FoyzEP/I9hdzKN8LQJLNgzU\` (1626) |
| §2.4 signed response #2 (to a signed request) | request `1655-1672`; base `1679-1694`; response `1700-1713`, `Signature` `1710-1711` | no | `Signature: reqres=:C73J41GVKc+TYXbSobvZf0CmNcptRiWN+NY1Or0A36ISg6ym\` (1710) |
| §4.3 proxy signature (`rsa-v1_5-sha256` / `test-key-rsa`, with `expires`) | base `2619-2630`; raw signature `2636-2641`; combined message `2653-2677` (`Signature-Input` `2661-2667`, `Signature` `2668-2675`) | **yes** (PKCS#1 v1.5) | `"forwarded": for=192.0.2.123;host=example.com;proto=https` (2626); `S6ZzPXSdAMOPjN/6KXfXWNO/f7V6cHm7BXYUh3YD/fRad4BCaRZxP+JH+8XY1I6+8Cy\` (2636) |
| §4.3 client `sig1` | message `2564-2577` (`Signature` `2574-2575`); the base is not printed, but it is derivable from `Signature-Input` `2571-2573` | no | — |

**OPEN QUESTION (RFC text inconsistency):** `R9421:2646-2650` says the client's original
signature "was made using the key test-key-rsa-pss and an RSA-PSS signature algorithm". The
`Signature-Input` says `keyid="test-key-ecc-p256"` (`R9421:2573`), and the 64-byte value
verifies with `test-key-ecc-p256` `[computed]`. Trust the `keyid`.

The §4.2 example `Signature` at `R9421:2529-2534` has no stated base. **Do not use it as a
vector.**

### 3.4 Web Bot Auth vectors (`P02` Appendix E; preferred)

All use the RFC 9421 test-request (Host `example.com`) plus a `Signature-Agent` header, label
`sig2`, `created=1735689600` (`P02:1853-1862`).

| Case | Alg / key (`keyid`) | Signature base | `Signature-Agent` | `Signature-Input` | `Signature` | Deterministic? | Anchor (unique) |
|---|---|---|---|---|---|---|---|
| E.1.1 dictionary form | `rsa-pss-sha512` / test-key-rsa-pss (`oD0HwocPBSfpNy5W3bpJeyFGY_IQ_YpqxSjQ3Yd-CLA`), `expires=4889289600` | `P02:1881-1889` | `P02:1911` | `P02:1912-1918` | `P02:1919` | no | `Signature: sig2=:gHzpLNeH` (1919) |
| E.1.2 legacy sf-string | `rsa-pss-sha512`, `expires=1735693200` (**already expired**) | `P02:1934-1942` | `P02:1967` | `P02:1968-1974` | `P02:1975` | no | `Signature: sig2=:I1QWNzGX` (1975) |
| E.2.1 dictionary form | `ed25519` / test-key-ed25519 (`poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U`), `expires=4889289600` | `P02:1993-2001` | `P02:2023` | `P02:2024-2030` | `P02:2031` | **yes** | `Signature: sig2=:RdNFx5Bj` (2031) |
| E.2.2 legacy sf-string | `ed25519`, `expires=1735693200` (**already expired**) | `P02:2045-2053` | `P02:2060` | `P02:2061-2067` | `P02:2068` | **yes** | `Signature: sig2=:jdq0SqOw` (2068) |
| E.2.3 signed directory response | `ed25519`, label `binding`, `tag="http-message-signatures-directory"`, covers `("@authority";req "content-digest")` | `P02:2110-2116` | n/a (request `P02:2089-2091`) | `P02:2136-2140` | `P02:2141` | **yes** | `Signature-Input: binding=` (2136); `"@authority";req: signature-agent.test` (2110) |

- E.2.3 response body: `P02:2098-2100`, signed "exactly as shown, with no trailing newline"
  (`P02:2093-2094`). After unwrapping it is
  `{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`.
  Its `Content-Digest: sha-256=:CADMT2aBdV/rqQr/NIru64ERQkCobVvllA4V0fLFDu0=:` (`P02:2104`,
  repeated at `P02:2135`) matches `[computed]`.
- Expiry note for tests: E.1.2/E.2.2 use `expires=1735693200` (2025-01-01T01:00Z). A verifier
  enforcing `expires` will reject them with a real clock. Inject a fixed clock (for example
  `1735689600`) for these tests.
- Nonce lines appear twice each (base and Signature-Input), for example
  `wcfPQPh7SzkvrIVvhD00` at `P02:1888,1917`.
- `A05` equivalents (for regression only): A.1.1 base `A05:808-815`, SI `822-828`, sig `829`;
  A.1.2 base `849-857`, SA `864`, SI `865-871`, sig `872` (**does not verify**); A.1.3 base
  `903-911`, SA `918`, SI `919-925`, sig `926`; A.2.1 base `959-966`, SI `973-979`, sig `980`;
  A.2.2 base `991-999`, SA `1015`, SI `1016-1022`, sig `1023` (**does not verify**); A.2.3 base
  `1038-1046`, SA `1071`, SI `1072-1078`, sig `1079`. The legacy vectors A.1.3/A.2.3 are
  byte-identical in signature to `P02` E.1.2/E.2.2.

### 3.5 Verification run of the ranges above

On 2026-12-04 a throwaway script (outside the repo; Python `cryptography` 41.0.7) extracted
**exactly** the ranges above with the rules in §3.0. Results:

- These verified: B.2.1-B.2.6, B.3, B.4, §2.5/§3.2, §2.4 #1 and #2, §4.3 `sig1` (with
  test-key-ecc-p256), and `P02` E.1.1, E.1.2, E.2.1, E.2.2, E.2.3.
- These re-signed **byte-identically** (deterministic): B.2.5, B.2.6, B.4, §4.3 proxy
  (`rsa-v1_5-sha256`), E.2.1, E.2.2, E.2.3.
- These failed: `A05` A.1.2 and A.2.2.

The script is not committed. The Go tests should repeat these checks.

---

## 4. RFC 9530: `Content-Digest`

- `Content-Digest` is computed over the actual message **content** (after content coding; not
  the representation) (`R9530:284-286`).
- It is an RFC 8941 **Dictionary**: the key is the algorithm and the value is a **Byte
  Sequence** of the raw digest (`R9530:287-295`).
  - Example `Content-Digest: sha-512=:YMAam51Jz/...==:` (`R9530:301-303`).
  - Multiple digests are allowed, for example `sha-256=:d435Qo+nKZ+gLcUHn7GQtQ72hiBVAgqoLsZnZPiTGPk=:, sha-512=:...:`
    (`R9530:313-316`).
- A recipient MAY ignore any digest, and a sender MAY send unsupported ones
  (`R9530:318-327`). It may be sent as a trailer (`R9530:329-331`).
- Algorithm keys (`R9530:735-770`): `sha-512` **Active**, `sha-256` **Active**; `md5`, `sha`,
  `unixsum`, `unixcksum`, `adler`, `crc32c` are **Deprecated**.
- Known answers for input `{"hello": "world"}` (no LF) (`R9530:1577-1588`):
  - sha-512 `:WZDPaVn/7XgHaAy8pmojAkGWoRx2UFChF41A2svX+TaPm+AbwAgBWnrIiYllu7BNNyealdVLvRwEmTHWXvJwew==:`
    (`R9530:1585-1586`, wrapped).
  - sha-256 `:X48E9qOokqqrvdts8nOJRJN3OWDUoyWxBf7kbu9DBPE=:` (`R9530:1588`).
  - With a trailing LF, sha-256 is `RK/0qy18MlBSVnWgjwz6lZEWjP/lF5HF9bvEF8FabDg=`
    (`R9530:1099-1113`).
- Preference fields: `Want-Content-Digest: sha-512=3, sha-256=10, unixsum=0` (Dictionary of
  Integers) (`R9530:462-477`).
- Signatures: sign representation metadata (`Content-Type` and others) together with the
  digest (`R9530:607-614`). Mangling of digest fields breaks signatures (`R9530:626-628`).
  Limit validation work to avoid resource exhaustion (`R9530:693-698`).

---

## 5. RFC 8941 essentials used above

- `key = ( lcalpha / "*" ) *( lcalpha / DIGIT / "_" / "-" / "." / "*" )`: **lowercase only**
  (`R8941:404-406`). This applies to `Signature-Agent` member keys and signature labels.
- Dictionary:
  - `dict-member = member-key ( parameters / ( "=" member-value ))` (`R8941:444-447`).
  - Serialization separator is `", "` (`R8941:791-829`).
  - A Boolean true value is serialized with the value omitted (`R8941:459-461`).
  - **Duplicate keys: the last instance wins** (`R8941:1212-1213`).
- Inner List: `"(" *SP [ sf-item *( 1*SP sf-item ) *SP ] ")"` (`R8941:368`). Serialized with
  single SP separators and the params appended (`R8941:723-745`).
- Parameters: `*( ";" *SP parameter )`. A Boolean true parameter is serialized as the bare key,
  for example `;req` (`R8941:401-407`, `R8941:415-416`, `R8941:746-769`).
- Integer: at most 15 digits, range ±999,999,999,999,999 (`R8941:532-538`).
- String: `DQUOTE *chr DQUOTE`, printable ASCII, escapes only `\"` and `\\`
  (`R8941:589-592`).
- Token: `( ALPHA / "*" ) *( tchar / ":" / "/" )` (`R8941:621`).
- Byte Sequence: `":" *(base64) ":"`, standard base64 (`R8941:640-645`). Parsing rules
  `R8941:1442-1460`.
- Parsing: combine all field lines with commas, then parse. Trailing garbage means failure
  (`R8941:1018-1050`).
