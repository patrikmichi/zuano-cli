# Gateway contracts zuano assumes

zuano is built against these gateway routes and response shapes. The gateway
does not serve all of them yet; each section says where its shape comes from
(a spec, or a decision of this client where the spec leaves the shape open).
The gateway's contract tests should produce the documents in
`internal/cli/testdata/contracts/`, which zuano's own tests read.

## Gateway route list

`internal/cli/testdata/contracts/gateway-routes.txt` lists every method and
path of the gateway's API tree; a test holds each `/api/` path in the CLI's
source to it. CI cannot reach the gateway's repository, so the list is
refreshed by hand from a gateway checkout:

```
make gateway-routes GATEWAY=<gateway checkout>        # rewrite the list
make gateway-routes-check GATEWAY=<gateway checkout>  # fail if it is out of date
```

A route the CLI calls that the gateway does not serve yet goes in
`pendingGatewayRoutes` in `gateway_route_literals_test.go`; the test fails once
the list contains it, so the entry is removed with the gap.

## Contract fixtures

zuano's tests read each gateway document from a file. By default that is the
vendored copy in `internal/cli/testdata/contracts/`. Set
`ZUANO_CONTRACT_FIXTURES` to a directory of the gateway's own fixtures
(`gateway/contract-fixtures`) and the tests read every file from there
instead; a file missing from that directory fails the test. The CI job
`gateway-contract` lays the gateway's fixtures over the vendored ones (the
gateway's win), points the OpenAPI and policy-schema checks at the gateway's
copies and runs every test. It compares with the repository variable
`GATEWAY_REPO` (default `patrikmichi/zuano`) at `GATEWAY_REF` (default `main`),
reading it with the secret `GATEWAY_REPO_READ_TOKEN`. On this repository's own
branches a missing token, a failed checkout or missing fixtures fail the job;
only a pull request from a fork, which gets no secrets, skips it.

The documents the contract tests read from the gateway's own fixtures:
`approval-preview.json`, `approval-full.json`, `approval-args-gone.json`,
`approvals-list.json`, `mcp-pending-approval.json`, `refusals.json` (every
billing and suspension refusal, which must end with the exit code the registry
gives it), the `plugin-*.json` documents and `skill-requirements.json`. Ids and
timestamps are stable placeholders,
so a fixture changes only when a route's shape does. The `billing-*.json` documents are the gateway's own
(`gateway/contract-fixtures/`, which also names the request each answers); so are the `chat-*.json`
documents of the chat and approval-route routes, with `chat-cli-requests.json` naming the requests. The compliance bundle, its tampered copy and the public evidence key
in `internal/evidence/testdata/` come from the gateway's `compliance:fixture` script and hold no private key.

The gateway's OpenAPI document (`gateway/openapi/v1.json`) is vendored as
`internal/cli/testdata/contracts/openapi-v1.json`; `ZUANO_GATEWAY_OPENAPI`
names the gateway's own copy. The vendored copy is the integration branch's
document as it stood at 81fba9cf2, unedited (`make gen-openapi` copies it): the run, firewall, knowledge base,
approval, billing, chat, approval-route, agent-to-agent and SDK session routes are all in it, so nothing is merged in by
hand. Regenerate it by copying `gateway/openapi/v1.json` from the integration
branch. An operation names its own `servers` entry when it is not under
`/api/v1`, and the test follows it. The contract tests send every
auth-config, connected-account, connect-link, `zuano runs`, `zuano market`,
`zuano firewall`, `zuano kb` and `zuano builder sessions files` command to a
recording server and check each request's method and path against the
document, its query parameters against the declared ones, and its body against
the request schema (unknown fields where the schema is closed, missing required
fields), and that every refusal code the CLI gives a hint is in the document's
refusal codes. The knowledge base test also fails for any `/kb` operation no
command sends, except the capture and HTML render routes, which have no
command. Two sets of routes the CLI calls are on feature branches and not in
the integration document yet: `GET /kb/spaces/{space}/export` and
`POST /kb/spaces/{space}/import` (events and plugins branch), and `/domains`
(core branch). A test fails when they appear in the vendored document, so the
contract tests get extended with them.

The recipe lifecycle routes (activate, rollback, override) are session-only: the gateway accepts them from a browser session and not from an API key, so the CLI has no command for them and must not call them.

A signing vector for the publisher signature is written by the gateway's own
signing code: `scripts/publisher-signing-vector.ts` regenerates
`internal/signing/testdata/publisher-signature.json`, and the Go side must
reproduce its payload bytes and signature exactly.

`zuano docs gen --out DIR` (hidden) writes one Markdown page per command, for
the gateway's docs site to pull in.

Conventions: a field name in `snake_case` follows the approvals and runtime
routes, `camelCase` follows the billing, evals and entitlement types. A field
zuano does not read may be added at any time; a field zuano reads must not
change its meaning.

## Refusals every command understands

Any gateway response, on any route, may be one of these. zuano maps them in
its HTTP client, so no route needs to handle them separately.

| Response | Client behaviour | Exit |
|---|---|---|
| `402` `{"error": CODE, "message", "feature"?, "limit"?, "meter"?, "current"?, "max"?, "current_plan", "required_plan", "upgrade_url", "reason"?, "resets_at"?}` with CODE `plan_required`, `limit_reached` or `verification_required` | prints the message, plans and `upgrade_url` | 30 |
| `402` with CODE `quota_exceeded` or `spend_cap_reached`; `reason` says which (`daily_cap`, `allowance_exhausted`, `meter_cap_reached`) | same, with the reason and when it resets | 31 |
| `503` `{"error": "billing_unavailable", "message"}` with `Retry-After` | prints the message and the wait | 32 |
| `403` `{"error": "org_suspended" \| "seat_suspended", "message"}` | prints the message | 33 |
| `429` `{"error": "rate_limited", "message"}` with `Retry-After` | prints the message and the wait | 13 |
| `429` `{"error": "quota_exceeded", "message", "metric", "limit", "resets_at"}` | prints metric, limit and reset | 31 |
| `401` or `403` `{"error": "step_up_required", "step_up": {"action", "digest"}}` | names the action, points to the console and sends the same request again once, see below | 14 when nobody can |
| `401` `{"error": "reauth_required"}`, or any other `401` | the credential is not accepted: `zuano login`, or a valid `ZUANO_API_KEY` | 5 |
| `503` with `Retry-After` and `{"network": {"error": "network_offline" \| "target_not_served" \| "egress_unavailable"}}` | prints the message and the wait | 34 |
| `200`/`403` body or MCP `structuredContent` `{"reason": "policy_off", "message"}` | prints the message | 10 |

Source: billing plan section 5.8 (codes, statuses, JSON, exit 30 to 33),
scalability plan sections 5.9 and 8 (`429` quota, exit 31), risk policy plan
sections 5.2 and 5.14 (`policy_off`, exit 10; `step_up_required`, exit 14).
A plan quota is `402` `quota_exceeded` (exit 31); a rate limit is `429`
`rate_limited` (exit 13, never a quota). A metered `429` `quota_exceeded` is
also accepted and exits 31. `limit` is a limit key (text) in a plan refusal and a number in a
quota refusal; zuano reads either.

Every response may carry `X-Request-Id: req_<ulid>`. zuano sends its own
`X-Request-Id: cli_<ulid>` on every request as client correlation, and adds the
gateway's id to each refusal and failed-call message as `request id: req_...`.
`--debug` prints the id of every response.

## CLI exit codes

One table for every status a command can end with. A test checks it against
the constants in the code, both ways.

| Code | Name | Notes |
|---|---|---|
| 0 | `ok` | |
| 1 | `error` | unclassified failure; `approvers_unavailable` (503: the approvers could not be looked up, so repeat the call); also `spec_fetch_blocked`, `federated_mode_unsupported` and the market refusals without a status of their own, such as `submission_not_found` (`404`) and `submission_not_decidable` (`409`) of the staff-only platform moderation routes, with the code in the JSON |
| 2 | `usage` | bad flags or unreadable input; `policy plan --detailed-exitcode` also returns 2 for "changes present" |
| 4 | `signature_invalid` | any signature or content-hash verification failure, including `signature_invalid` from the gateway when a publisher's signature does not match; never a timeout |
| 5 | `not_signed_in` | any `401` the gateway answers with a credential it does not accept (an expired or revoked session, a stored API key it no longer knows, `reauth_required`): the message points to `zuano login` or a valid `ZUANO_API_KEY` and never shows the credential. The retired shared `GATEWAY_API_KEY` and a token without an organisation end here too |
| 10 | `denied` | `policy_off`, DLP block, `meta_executor_blocked`, `source_not_preferred`, `agent_not_allowed`, `denied_by_policy`, `tool_not_pinned`, and the agent-to-agent refusals `agent_not_pinned`, `a2a_dlp_blocked`, `a2a_agent_identity_required`, `a2a_delegate_scope_missing`, `a2a_skill_denied`, `approval_refused`, `approval_undecidable` (no approver is allowed to decide it), `key_not_tied_to_member` |
| 11 | `approval_expired` | |
| 12 | `pending_approval` | held call |
| 13 | `rate_limited` | `429` only; never a quota |
| 14 | `step_up_required` | non-interactive session |
| 15 | `plan_stale` | the organisation changed since the plan was made |
| 16 | `invalid_manifest` | `422` `invalid_manifest` or `manifest_invalid` |
| 17 | `wait_timeout` | a `--wait` or request time limit passed |
| 18 | `input_invalid` | `422` `input_invalid`: a workflow run's input does not match its input schema |
| 20 | `run_failed` | an eval, export or workflow run ended failed |
| 21 | `eval_regression` | |
| 22 | `session_too_large` | `413` on capture |
| 23 | `eval_inconclusive` | |
| 24 | `eval_threshold_not_met` | |
| 25 | `draft_conflict` | `409` `draft_conflict`: the workflow draft changed since the revision the edit was made on; also `409` `version_conflict`: a knowledge base page changed since the version the write was made on |
| 30 | `plan_required` | also `limit_reached`, `verification_required` |
| 31 | `quota_exceeded` | also `spend_cap_reached`, daily caps |
| 32 | `billing_unavailable` | |
| 33 | `suspended` | `org_suspended`, `seat_suspended`, `ip_not_allowed`, `identity_suspended`, `identity_revoked`, `identity_expired`, `identity_refused` |
| 34 | `network_offline` | REST `503` with `Retry-After` and `{"ok": false, "error": text, "network": {"error": "network_offline" \| "target_not_served" \| "egress_unavailable", "network"?}}`; also the `reason`/`error` codes of an MCP result |
| 40 | `policy_invalid` | also DLP policy documents; the gateway lists the problems as `diagnostics` (`code`, `message`, `file`, `line`, `path`), and every diagnostic code ends here, such as `policy_unknown_category` (a data category the catalog does not have), `policy_widening` or `secret_in_policy`; a refusal with only a sentence (`message`, or `problems`) is printed as it is |
| 41 | `policy_conflict` | |
| 42 | `policy_managed_in_git` | |
| 43 | `tool_definition_changed` | |
| 44 | `upstream_quarantined` | also `registry_server_deleted` |
| 45 | `evidence_bundle_invalid` | `compliance verify` |
| 46 | `evidence_keys_missing` | `compliance verify` |
| 47 | `scan_pending` | `409` `scan_pending` on `sites/{id}/activate` or `sites/{id}/sharing`: the release's data protection scan has not finished, so it cannot go live or public yet; retry shortly |
| 50 | `a2a_chain_refused` | `a2a_loop`, `a2a_depth_exceeded`, `a2a_chain_limit`, `a2a_scope_exceeded`, `a2a_edge_denied`, `a2a_token_invalid`: the chain may not take another hop |
| 51 | `chain_killed` | |
| 52 | `chain_budget_exhausted` | |
| 53 | `agent_card_changed` | |
| 60 | `spec_invalid` | |
| 61 | `spec_unsupported` | |
| 62 | `connector_conflict` | `connector_slug_taken`, `connector_version_conflict` |
| 63 | `quality_gate_failed` | |
| 64 | `signature_required` | `422` `signature_required`: the publisher registered a signing key, so the submission must carry a signature |
| 65 | `publisher_key_missing` | `422` `publisher_key_missing`: a signature was sent but no signing key is registered |
| 66 | `publisher_not_verified` | `409` or `403` `publisher_not_verified`: only a verified publisher submits or registers a signing key |
| 67 | `review_not_eligible` | `403` `review_not_eligible`: the organisation has fewer than three successful live runs, is not an admin or the installer, or is the publisher |
| 68 | `notice_too_short` | `422` `notice_too_short`: an end-of-life date needs 7 days of notice for a free listing, 90 for a paid one, and must be in the future |
| 69 | `version_not_withdrawable` | `409` `version_not_published` (on a deprecate or yank) or `version_already_yanked` |
| 70 | `verification_failed` | `400` `invalid_token` or `409` `verification_expired` on the publisher verification routes, or a domain check that found no proof; also `409` `domain_unverified` on an organisation domain's verify |
| 71 | `handle_unavailable` | `409` `handle_taken` or `handle_reserved` |
| 72 | `account_not_connected` | `-32042` whose link is `/api/fw/oauth/start?upstream=<slug>`: the person has not connected their own account to a firewalled server, and no `--wait` was given or the wait ended first |
| 73 | `not_configured` | `503` `not_configured`: the gateway has no provider set up for what was asked, such as a chat integration; an operator has to configure the deployment, retrying does not help |

The agent-to-agent refusals that say nothing about the caller (`a2a_agent_unavailable`,
`a2a_skill_unknown`, `a2a_part_unsupported`, `a2a_dispatch_unavailable`,
`a2a_chain_unavailable`) end with 1 and keep the code in the JSON.

SDK builder and catalog refusal codes map onto these by class: `400`, `409` and
`422` end with 1 and keep the code in the JSON, `403` with 10, `402` with 30
or 31. The run refusals `not_running` and `message_limit_reached` (`409`) and
the 15 firewall refusals (see [firewall.md](firewall.md#refusals)) are of that
class and take no number of their own: `member_requests_off` (`403`) ends with
10, the others with 1. So do the knowledge base refusals `space_exists`,
`page_exists` and `under_hold` (`409`), `not_found`, `validation_error` and
`payload_too_large`; `version_conflict` ends with 25. The organisation domain
refusals `invalid_domain`, `domain_exists`, `domain_limit`,
`domain_verified_elsewhere` and `dns_unavailable` end with 1 and
`domain_unverified` with 70. A call through a private network that is too big
is refused with `request_too_large` (`413`, nothing was sent) or
`response_too_large` (`502`, never a cut-short answer); both end with 1 and
replace the earlier `transfer_too_large`. The marketplace refusals
`purchase_not_found`, `flag_not_found` (`404`), `refund_refused` and
`refund_unavailable` (`409`) end with 1, and so does a `409` `conflict` whose
`reason` is `four_eyes_required` (the person who edited a mined recipe cannot
activate it): each prints the gateway's sentence and keeps the code in the JSON.
The approval decision refusals
(`browser_session_required`, `expired`, `already_decided`, `challenge_invalid`,
`digest_mismatch`, `passkey_verification_failed`, `passkey_required`) belong to
the browser and no command meets them; by class a `403` ends with 10 and the
rest with 1. A write by an agent credential to the knowledge base is held for
approval and ends with 12 (`pending_approval`). An agent run that stops at `output_limit` or
`cost_budget` is a failed run and ends `zuano runs wait` with 1. A
passkey step-up, including `firewall_pin_approve` and `firewall_release`, ends
with 14 when nobody can give it.

## Login

| Request | Carries |
|---|---|
| `GET /api/cli/authorize` | `principal=cli_personal` or `cli_agent`, with the existing PKCE parameters; no `agent` parameter |
| `POST /api/cli/device/code` | `{"principal": "cli_personal" \| "cli_agent"}`; no `agent` field |
| `POST /api/cli/token`, `POST /api/cli/device/token`, `POST /api/cli/refresh` | no principal: it is fixed at issue |

Device binding (risk policy plan 5.5): the token requests also carry a `DPoP`
proof header (no `ath`) and `dpop_key_type` (`hardware` or `software`, form
field or JSON field). The response's `token_type` is `DPoP` when the session is
bound to the key and `Bearer` otherwise; `400 {"error": "hardware_key_required"}`
refuses a software key. `POST /api/cli/refresh` carries a proof too. Bound
requests use `Authorization: DPoP <token>` and a `DPoP` proof with `htm`,
`htu`, `iat`, `jti`, `ath`. `dpop_key_type` and the refusal code are this
client's decision.

`GET /api/me/passkeys` returns `{"passkeys": [{"id", "name", "created_at",
"last_used_at": null|text, "backed_up"}]}` (fixture `passkeys.json`) and
`GET /api/cli/whoami` may add `"strict_mode": true`; `zuano doctor` reads both.

Source: risk policy plan 5.1 and 5.14. A credential without a principal is
answered `401 {"error": "reauth_required"}`; zuano does not refresh such a
session and tells the person to run `zuano login`.

## File store

Auth is the usual bearer; the organisation comes from the credential.
Fixtures: `file-create.json`, `file-meta.json`, `files-list.json`,
`mcp-file-result.json`.

| Route | Request and response |
|---|---|
| `POST /api/v1/files` | `{"name", "content_type", "size", "sha256", "share_with_org"}` answers `{"file_id": "fil_...", "upload": {"url", "method": "PUT", "headers": {}, "expires_at"}}`; over a limit: `402 quota_exceeded`, or `402 limit_reached` for a file over the plan's size cap (it was `413`) |
| `PUT {upload.url}` | the object store, not the gateway: zuano sends the bytes, the listed headers and no credential |
| `POST /api/v1/files/{id}/complete` | `{}` answers `{"file": FILE}` |
| `GET /api/v1/files/{id}` | `{"file": FILE}`; `404` for a file the caller may not read |
| `GET /api/v1/files?state=&created_via=&cursor=` | `{"files": [FILE], "next_cursor": null\|text}` |
| `GET /api/v1/files/{id}/download` | `302` to a signed address (zuano does not send its credential there), or `200` with the bytes |
| `DELETE /api/v1/files/{id}` | `200` or `204` |

```json
FILE = {"id": "fil_...", "name", "content_type", "size_bytes", "sha256": null|hex,
        "state": "pending|uploaded|scanning|ready|quarantined|failed|deleted",
        "created_via", "shared_with_org", "expires_at", "created_at",
        "scan": {"verdict": "clean|warn|blocked"}}
```

A tool takes a file argument as the string `file:fil_...`. A tool result may
carry `{"type": "resource_link", "uri", "name", "mimeType", "size"}` content
blocks and `structuredContent.files[]` of `{"file_id", "name", "mime_type",
"size", "sha256", "download_url", "expires_at"}`; zuano downloads by `file_id`
through the route above and ignores `download_url`.

Source: file store plan, sections "Lifecycle", "Surfaces" and "relay CLI
changes". The plan names the routes, the upload target and the result blocks;
the `{"file": ...}` and `{"files": ...}` wrappers and the `snake_case` fields
of FILE are this client's decisions, following the table columns.

## Webhooks

All under `/api/v1/webhooks/` (triggers, webhooks and event streams, including `GET /api/v1/triggers/stream`, live under `/api/v1`), bearer auth, organisation from the credential. A
write by an agent session may answer `202` with the held-call document (exit
12). Fixtures: `webhooks-endpoints.json`, `webhooks-endpoint-create.json`,
`webhooks-triggers.json`, `webhooks-subscriptions.json`, `webhooks-subscriptions-project.json`,
`webhooks-deliveries.json`, `webhooks-events.json`.

| Route | Request and response |
|---|---|
| `GET endpoints`, `GET triggers`, `GET subscriptions` | `{"items": [ROW], "next_cursor": null}`, `{"triggers": [ROW]}`, `{"items": [ROW], "next_cursor": null}`; an endpoint's `event_types` are `{"type", "description"}`, a subscription's names (`eventTypes` or `event_types`) |
| `POST endpoints` | `{"source_kind": "connector", "service", "description"}` or `{"source_kind": "generic", "signature": {"scheme": "hmac", "algorithm", "header", "encoding", "timestampHeader"?, "timestampFormat"?}, "description"}` answers `{"endpoint": ROW with "url", "secret": "<signing secret>"}` |
| `POST subscriptions` | `{"url", "event_types": [text], "description"}` answers `{"subscription": ROW, "secret"}` |
| `POST triggers` | the definition file as given (source, filter, action, run-as) answers `{"trigger": ROW}` |
| `POST endpoints/{id}/test`, `POST subscriptions/{id}/test` | `{}`; any `2xx` JSON |
| `POST endpoints/{id}/rotate-secret`, `POST subscriptions/{id}/rotate-secret` | `{}` answers `{"secret"}` |
| `GET subscriptions/{id}/deliveries?status=` | `{"deliveries": [DELIVERY], "next_cursor"}` |
| `POST deliveries/{id}/redeliver` | `{}`; any `2xx` JSON |
| `GET endpoints/{id}/events` | `{"events": [EVENT], "next_cursor"}` |

```json
ROW      = {"id": "whe_|wtr_|whs_...", "status"?, "enabled"?, "service"?, "source_kind"?, "url"?,
            "event_types"?: [text], "name"?, "description"?, "action"?: {"kind"}}
DELIVERY = {"id": "whd_...", "subscription_id", "event_id", "event_type", "attempt",
            "status": "pending|succeeded|failed|dead", "response_status": null|int,
            "response_ms", "response_excerpt", "last_error", "next_attempt_at", "created_at"}
EVENT    = {"id": "wev_...", "endpoint_id", "delivery_id", "event_type", "received_at",
            "verify": "ok|fail", "status": "received|processed|partially_failed|failed|dropped_quota"}
```

Source: file store and webhooks plan, "API" and "relay CLI changes (E)". The
plan names the routes and ids; the wrapper keys, the `snake_case` row fields
and the request bodies of the two create routes are this client's decisions.

## Artifact pages

Under `/api/artifacts/`, bearer auth, organisation from the credential. A write
by an agent session may answer `202` with the held-call document (exit 12).
The operations are in the vendored OpenAPI document (`artifacts.*`), and a test
runs every `zuano drop` command against it. Fixtures: `artifact-upload-create.json`,
`artifact-release-ready.json`, `artifact-release-entry-required.json`,
`artifact-sites.json`, `artifact-site-detail.json`, `artifact-releases.json`,
`artifact-share-proposal.json`, `artifact-share-applied.json`,
`artifact-org.json`, `artifact-path-invalid.json`. Path rules and their vectors:
`internal/drop/testdata/paths.json`, the gateway's own file, copied with
`make gen-artifact-paths`.

| Route | Request and response |
|---|---|
| `POST uploads` | `{"site": {"slug", "title"?, "routing"?: "spa"}, "files": [{"path", "size", "sha256"}], "entry"?, "idempotency_key": "cli_..."}` answers `{"upload_id": "aup_...", "files": [SLOT], "excluded": [text]}`; `excluded` lists the paths the gateway left out (dependency folders, operating system metadata), which zuano prints as warnings. A new slug creates the site |
| `PUT {slot.upload.url}` | the object store: the bytes, the listed headers, no credential |
| `POST uploads/{id}/finalize` | `{"activate": bool}` answers `200` `{"release_id", "status": "preparing"\|"ready"\|"failed"}` |
| `GET releases/{id}` | `{"release": RELEASE, "site": SITE}`; `state` is `preparing`, `ready`, `failed` or `deleted` |
| `POST releases/{id}/preview-session` | `{"url"}`: an address that signs the caller in on the release's preview host and opens it, once, within a minute. `zuano drop open --preview` uses it (operation `artifacts.releases.preview_session`, browser-session auth, so an API key is refused), and then the release's `preview_url` |
| `GET sites[?status=deleted]` | `{"sites": [SITE]}` |
| `GET sites/{id}` | `{"site": SITE, "grants": [GRANT], "role": "viewer\|editor\|owner"}`; `role` is what the caller may do with the site |
| `GET sites/{id}/releases` | `{"releases": [RELEASE]}` |
| `POST sites/{id}/activate` | `{"release_id", "expected_content_revision"}` answers `{"release", "site"}`; `412 revision_conflict` (exit 25), `409 audience_changed`, `409 scan_pending` (exit 47) |
| `PUT sites/{id}/sharing?mode=propose` | `{"grants": [GRANT_IN], "public": {"enabled", "expires_at"?}, "source_download", "expected_policy_revision"}` answers `{"diff": {"gain": [DIFF], "lose": [DIFF], "public": {"before", "after"}}, "policy_revision"}` |
| `PUT sites/{id}/sharing?mode=apply` | the same body with the revision from the proposal; answers `{"site", "grants", "role"}`, as `GET sites/{id}` does; `412 revision_conflict` (exit 25) when the sharing changed meanwhile, `409 scan_pending` (exit 47), and `step_up_required` (exit 14) for going public, which zuano points to the dashboard for |
| `DELETE sites/{id}`, `POST sites/{id}/restore` | `204`, and `200` `{"site"}` |
| `GET org`, `PUT org` | admins: `{"enabled", "label": null\|text, "public_sharing", "allow_remote", "storage_bytes", "storage_limit": null\|number}`; `PUT` takes any of `enabled`, `label`, `public_sharing`, `allow_remote`. Setting the label is final and needs a passkey (`step_up_required`, exit 14, pointing to the dashboard's artifact settings) |

`path_invalid` (`400`) lists every refused path at once:
`{"error": "path_invalid", "message", "paths": [{"path", "reason", "detail"?}]}`.
`reason` is `empty`, `invalid_utf8`, `backslash`, `control`, `encoded_separator`
(a `%2f`, `%5c` or `%2e` in a name), `absolute`, `drive_prefix`, `too_deep`,
`empty_component`, `traversal`, `reserved`, `too_long`, `denied` (a credential or
repository internals, with `detail`), or a collision (`duplicate`, `case`,
`file_and_directory`, with both paths in `detail`). zuano refuses the same
paths before it uploads anything.

The preview address of a release is
`https://<release key>--preview--<label>.<domain>/`, the release key being the
release id without its prefix, in lower case. A browser that opens a private
site or preview without a session is sent to the dashboard's
`/api/artifacts/auth/start?host=...&return=...&state=<16 to 64 URL-safe
characters>` and back with a one-time code; that route takes the dashboard's own
session and never a token, so zuano does not call it.

```json
SLOT    = {"path", "file_key", "status": "present"}  or  {"path", "file_key", "upload": {"url", "method": "PUT", "headers": {}, "expires_at"}}
RELEASE = {"id": "arl_...", "site_id", "state", "entry_path", "total_bytes", "file_count", "created_at", "ready_at",
           "preview_url", "warnings": [{"kind", "path", "line"?, "message"}],
           "failure": null | {"code", "message", "candidates": [text], "files": [{"path", "error"}]}}
SITE    = {"id": "ast_...", "slug", "title", "url", "routing", "status", "audience", "active_release_id": null|text,
           "active_release_at", "total_bytes", "content_revision", "policy_revision", "public_read",
           "public_expires_at": null|text, "source_download"}
GRANT   = {"principal_type": "user|group|org", "principal_id", "principal_label", "role": "viewer|editor|owner", "expires_at": null|text}
DIFF    = {"principal_type", "principal_label", "role"}
```

`GRANT_IN` is a `GRANT` in a sharing request. A new user grant names the person
by `principal_email`, among the organisation's members, instead of
`principal_id`; `principal_label` is ignored on the way in. A viewer cannot
change the sharing, and an editor can only add viewers.

## Plugin feeds

Documents on `/m/{feed}/...` need `Authorization: Bearer <feed token>`; the
other routes take the usual session bearer. Fixtures: none yet (the plugin tests
build signed packages).

| Route | Request and response |
|---|---|
| `GET /api/org/plugin-feeds` | `{"feed": {"slug", "base_url": "https://gateway/m/{slug}", "npm_scope", "git_mirror": bool, "channels": ["stable", "beta"]}}`; `base_url` must be on the gateway's own origin under `/m/` |
| `POST /api/cli/feed-token` | `{}` answers `{"token", "expires_in"}` (`feeds:read`, an hour); `{"kind": "api_key", "name"}` answers `{"token"}`, a long-lived key shown under Settings, API keys. `402 plan_required` when the plan lacks private feeds |
| `GET /m/{feed}/claude/{channel}/marketplace.json`, `GET /m/{feed}/agent-plugins/{channel}/marketplace.json` | `{"name", "owner": {"name", "email"?}, "plugins": [{"name", "version", "description"?, "displayName"?, "source": {"source": "archive", "url", "sha256"}}]}`; `source.url` is on the gateway's origin |
| `GET {source.url}` | the package: `.zip`, or `.tgz` for npm (members under `package/`), carrying `SIGNATURE.json` |
| `GET /api/plugins/{name}/packages?version=` | `{"packages": [{"platform", "state", "sha256", "url"}]}` for the platforms the marketplaces do not list (`gemini`, `opencode_npm`, `cline`) |
| `GET /api/plugins/{name}/requirements` | `{"missing": [connector slug]}`; warnings only |
| `POST /api/plugins/installs` | `{"plugin", "version", "agent", "method", "cli_version"}` answers `{"install": {"id"}}` |
| `DELETE /api/plugins/installs/{id}` | `200` or `204` |
| `GET /m/{feed}/git/{channel}.git`, `GET /m/{feed}/git/{plugin}.git` | read-only smart HTTP; git authenticates with `username=zuano`, `password=<feed token>` |
| `GET /m/{feed}/npm/` | the registry for the feed's npm scope |

`SIGNATURE.json` is `{"schema": "plugin-signature/1", "plugin", "version",
"platform", "files": {path: sha256 hex}, "kid", "alg": "ed25519",
"signature": base64}`; the signature covers the canonical JSON of the document
without `signature`, with the keys at `/.well-known/zuano-signing-keys`.

Source: plugin bundles plan, "Builders", "Feeds", "Feed tokens" and "relay CLI
changes". The plan names the feed routes, the signature document and the token
endpoint. The `api/org/plugin-feeds` document, the long-lived key request, the
package list route (the plan's package list is the dashboard's), the
requirements route taking a name, the git path per plugin for Gemini, and the
install report are this client's decisions.

## Approvals

| Route | Use |
|---|---|
| `GET /api/approvals?status=S` | unchanged: `{"approvals": [...]}` |
| `GET /api/approvals/{id}` | `{"approval": {...}, "args_preview": ...}`; Bearer allowed. The approval carries `decided_via` once decided: `{"method", "session"?: "dashboard\|approval", "channel"?: "slack\|teams"}` (a passkey, with the kind of browser session it was made in or the chat channel, or an answer given inside the agent session). zuano shows it as `Via:` and in the summary `zuano approvals approve --wait` prints |
| `POST /api/approvals/{id}/await` | unchanged |
| page `GET /approvals/{id}?decision=approve\|deny` | where a person decides with a passkey; zuano opens it and never posts a decision |

`POST /api/approvals/{id}/approve` and `/deny` are gone (404). `POST
/api/approvals/{id}/challenge` and `/decide` refuse any request that carries an
`Authorization` header with `403` `browser_session_required`, so a token cannot
decide; they answer only a signed-in browser, which is the approval page.
`POST /api/approvals/link` (the emailed link) takes only `decision=review`: it
opens a read-only review for the person the link was sent to, and a decision is
made on the approval page. zuano calls none of these routes, and a test fails
if a command starts to. The refusals of the decision routes (`expired`,
`already_decided`, `challenge_invalid`, `digest_mismatch`,
`passkey_verification_failed`, `passkey_required`, `browser_session_required`)
are the browser's; if a command met one, a `403` would end with 10 and the
others with 1, by class.

## MCP sessions and URL elicitation

| Exchange | Detail |
|---|---|
| `POST /api/{service}/mcp`, `/api/mcp`, `/api/fw/{slug}/mcp` `initialize` | request `params`: `protocolVersion: "2025-11-25"`, `capabilities: {"elicitation": {"url": {}}}`, `clientInfo: {"name": "zuano", "version"}`. The response may carry `Mcp-Session-Id` (the firewall endpoint issues `fws_...`, valid for 24 hours and only for the identity that opened it). zuano then sends `notifications/initialized` and echoes the header on every later request to that path. `404` for a known session id means the session is gone: zuano initializes again, once. Fixture: none (the document is the request) |
| every request to those endpoints | `MCP-Protocol-Version: 2025-11-25` and `Accept: application/json, text/event-stream`. Without the version header the gateway reads a request as 2025-03-26, the revision before URL elicitation, and answers a call that needs a connection with an error result instead of `-32042` |
| `tools/call` error `-32042` for a held call | `data.elicitations[]` with `mode: "url"`, `elicitationId`, `url` (`/approvals/<id>?e=<elicitationId>`), `message`; `data.approval.approval_id` (read; the `/approvals/<id>` path of `url` is the fallback), `expires_at`, `next`. Fixture: `mcp-url-elicitation.json` |
| `tools/call` error `-32042` for an account that is not connected | the same envelope with one `elicitations[]` entry whose `url` is `/api/fw/oauth/start?upstream=<slug>` and no `approval`; `message` is `Connect your account to "<slug>" to use it.` Fixture: `mcp-connect-elicitation.json`. zuano opens the page (same origin only), polls `GET /api/fw/oauth/pending` (`{"connections": [{"slug", "title", "connectUrl"}]}`, the servers still to connect) until the slug is gone, then repeats the call once; exit 72 when it does not wait |
| `tools/call` answered as `text/event-stream` | sent only when the request accepts it and the upstream reports progress or asks the client something; frames are `event: message` with `data:` one JSON-RPC message, `: waiting` comments between them. `notifications/progress` carries the `progressToken` of the request (zuano sends `_meta.progressToken: "zuano-call"`), `progress`, `total?` and `message?`, and zuano prints it as a line on stderr; the last frame is the call's own result or error. Fixture: `mcp-firewall-stream.txt` |
| a request in that stream (`"id": "fwr_..."`, `elicitation/create`, `sampling/createMessage`, `roots/list`, `ping`) | answered by a `POST` to the same endpoint and session with `{"jsonrpc": "2.0", "id": "fwr_...", "result": ...}` (`202`); the id must be the one sent. zuano declines an elicitation (`{"action": "decline"}`), answers `roots/list` with no roots and `ping` with `{}`, and refuses sampling with `-32601` |
| held call result (`structuredContent`) | `status: "pending_approval"`, `approval_id`, `service`, `tool`, `risk`, `args_digest` and `expires_at`; the gateway names no page, so zuano builds it from the gateway's origin and the id (`/approvals/<id>`) when it opens one. The text names `await_approval` and `check_approval`. Fixture: `mcp-pending-approval.json` |
| `GET /api/approvals/{id}` | polled for the decision, as for `approvals wait` |
| `GET /api/org/{org}/connect-links` | `{"claude_ai": {"url", "directory_url"?, "endpoint", "steps": [text]}, "chatgpt": {"endpoint", "auth": text, "admin_url": null\|text, "steps": [text]}}`; org admins only. Fixture: `connect-links.json` |

Source: connectors plan sections 4.9, 4.11, 4.12 and 4.13, and the gateway's
`lib/approvals/{channel,result,check}.ts` and `lib/mcp-firewall/{endpoint,stream,session,relay-store}.ts`.
The layout of the connect-links document, and the 300 second default wait, are
this client's decisions; the plan names the endpoint and the two targets. The
in-call wait for a held call (`Prefer: wait` on REST, a stream with progress
while the approval is open, `held_seconds`) is not on any gateway branch yet;
zuano already sends the progress token and prints what the stream carries, and
a held call still ends as above.

## Step-up

The gateway refuses a change that needs a passkey with `401` (or `403` from the
workflow routes) `step_up_required` and `step_up: {"action", "digest"}`, the digest
covering this exact change. The passkey is used only in a signed-in browser
(`POST /api/v1/step-up/options` and `/verify` need a browser session), and the
confirmation it produces is spent by the next request for the same change from the
same member, so the CLI sends nothing extra: it asks the person to confirm in the
console, then sends the same request again once. There is no polling route, no
confirmation id and no `X-Step-Up` header.

Source: the gateway's `lib/auth/step-up-route.ts` and `docs/reference/` on the
integration branch.

## Sessions

| Route | Response |
|---|---|
| `GET /api/me/sessions` | `{"sessions": [{"id", "kind": "admin\|viewer", "createdAt", "expiresAt", "ipPrefix": null\|text, "userAgent": null\|text, "current"}]}`. Fixture: `sessions.json` |
| `DELETE /api/me/sessions?id=` | `{"ended": 1}`; `404` for a session that is not the person's |
| `DELETE /api/me/sessions` | `{"sessions", "families", "keys"}`: every session, refresh family and CLI key of the person ends; the sessions of the cookie that made the request are kept unless `?include=current` |

The routes accept a bearer token as well as a browser cookie. zuano sends the
bearer token and never a cookie, so no session is "current" for it and no
`X-Requested-With` is sent; a `401` is an expired or revoked token like on any
other route. `zuano sessions end` and `end-all` (aliases `revoke` and
`revoke-all`) use the routes above and need no passkey. `end-all` always sends
`?include=current`, which ends the keys of this login too. The fixture is
written by this client; the gateway's route tests do not produce one yet.

Source: the gateway's `app/api/me/sessions/route.ts` and `lib/sessions`. The
route does not list CLI sessions, which the risk policy plan asked for.

## Audit

| Route | Response |
|---|---|
| `GET /api/admin/audit/verify?from=&to=` | `{"ok", "from", "to", "events", "checkpoints", "unsignedHours", "firstBadSeq": null\|int, "reason": null\|text}`. Fixtures: `audit-verify-ok.json`, `audit-verify-broken.json` |

Source: risk policy plan 5.10 and 5.13. The verify document is this client's
decision. Exporting events uses the paged route under Observability below;
zuano no longer calls `/api/admin/audit/export`.

## Observability

In these routes `{org}` is an organisation id or the literal `current`, meaning
the organisation the credential belongs to. All need an organisation admin or
owner; a member gets `403`. Fixture: `trace-lookup.json`.

| Route | Response |
|---|---|
| `GET /api/org/{org}/observability/lookup?id=` | `{"id", "matched": "request\|trace\|approval", "request_id", "trace_id", "spans": [SPAN], "audit": [EVENT], "errors": [ERROR]}`; `404` when the id is unknown or older than the retention |
| `GET /api/org/{org}/observability/audit?from=&to=&user=&service=&tool=&outcome=&limit=&cursor=` | `{"events": [EVENT], "next_cursor": null\|text}`; `limit` is at most 200; events come in a stable order, so a saved `next_cursor` can be used later |
| `GET /api/health` | public; `200` ready, optionally `{"degraded": [check names]}`; `503` not ready; `404` is read as "no health endpoint" |
| `GET /api/version` | public; `{"version", "statusPageUrl"?: text}` |

```json
SPAN  = {"span_id", "parent_span_id": null|text, "kind", "name", "start_ts", "duration_ms",
         "status", "service", "tool", "outcome"}
EVENT = {"ts", "event", "user_email", "service", "tool", "outcome", "risk", "duration_ms",
         "approval_id": null|text, "request_id", "trace_id"}   // other fields may be added
ERROR = {"ts", "level", "route", "message", "exception_type", "fingerprint"}
```

Source: observability plan sections 4.16 and 6 name the routes, filters and
cursor paging. The `current` organisation, the document layouts and paging the
export through the search route (instead of the streamed export route, which
cannot be resumed) are this client's decisions. zuano sends `X-Request-Id:
cli_<ulid>` and reads the gateway's `X-Request-Id`.

## Risk policy preview

`POST /api/v1/risk-policy/preview` with `{"service", "tool", "params"?, "principal"?}`;
the principal is a credential kind and the gateway's default is `browser`, the CLI sends
`cli_personal` or `cli_agent` for its own session. An unknown key is a `400`.
Fixtures: `policy-preview-off.json`, `policy-preview-approval.json`,
`policy-preview-platform.json`.

```json
{"service", "tool", "risk", "principal",
 "decision": {"mode": "off|approval|allowed",
              "source": "platform_block|org_tool_override|org_matrix|default",
              "ruleId": null|text, "predicate": null|text,
              "changeableBy": "platform|org_admin"}}
```

Source: risk policy plan 5.2 (`RiskDecision`) and 5.13 (the preview route). The
`principal` parameter and the wrapper are this client's decision; the plan says
the preview "explains the decision for a principal".

## Billing

`GET /api/v1/billing/status` (Bearer, any member). Fixture:
`billing-status.json`, `billing-status-simulated.json`. Amounts are nano-euros.
Source: the gateway's `lib/billing/status.ts`.

```json
{"plan": {"key", "display_name", "source": "default|stripe|admin|simulated",
          "status": "active|trialing|past_due|canceled|none"},
 "period": {"start", "end"}, "trial": {"ends_at": null|text, "used"},
 "cancel_at_period_end", "scheduled_plan": null|text,
 "verified", "verification": {...}, "suspended", "past_due",
 "dunning": null|{"started_at", "day", "grace_ends_at"},
 "payment_action_url": null|text, "overage_enabled", "spend_cap_nano": null|int,
 "credit": {"granted_nano", "source", "expires_at": null|text},
 "over_limit": {"<limit>": {"since", "grace_ends_at"}}, "billing_configured"}
```

`GET /api/v1/billing/usage?meter=&by=member|service|tool|source` (Bearer; `meter`
picks the meter of the daily series, `by` the grouping of the tool calls).
Fixture: `billing-usage.json`, `billing-usage-by-service.json`. Source:
`lib/billing/usage-report.ts`.

```json
{"period": {"start", "end"},
 "meters": [{"meter", "unit", "used", "included": null|number, "overage": "block|bill|none",
             "percent": null|number, "projected", "projected_cost_nano", "meter_cap": null|number}],
 "spend": {"billable_nano", "credit_nano", "credit_used_nano", "credit_remaining_nano",
           "credit_source", "credit_expires_at": null|text, "beyond_credit_nano",
           "cap_nano": null|int, "overage_enabled"},
 "meta_tool_calls", "app_split": [...], "daily": {"meter", "days": [{"day", "quantity"}]},
 "breakdown": {"by", "scope": "organization|member", "rows": [{"key", "label", "quantity"}]},
 "over_limit": [{"key", "since", "grace_ends_at"}]}
```

`GET /api/v1/billing/credits` (Bearer, a personal session of an owner or
administrator; an agent credential gets `403`). Fixture: `billing-credits.json`.
Amounts are nano-euros (1 EUR is 1,000,000,000).

```json
{"balance_nano": int, "held_nano": int,
 "buckets": [{"id", "kind": "purchase|grant", "remaining_nano", "granted_nano", "expires_at": null|text}],
 "entries": [{"id", "kind": "topup|grant|refund|adjustment|expiry|reversal|dispute", "amount_nano": int, "created_at"}]}
```

`balance_nano` is what can be spent, `held_nano` what calls in flight hold back.
`buckets` lists only credit that is still usable, soonest to expire first;
`entries` are the latest 50 movements of money, without per-call usage. The
checkout, promo code and auto top-up routes under the same path need a browser
session and a passkey and are not offered by the CLI.

Source: billing plan sections 5.1 (entitlement types), 3.1 (meter keys) and 9
(what the commands print), and the gateway's `app/api/v1/billing/credits/route.ts`. The field layout is this client's reading of those
types; `micros` are millionths of the currency unit.

## Jobs and runs

| Route | Response |
|---|---|
| `POST /api/runtime/run`, or a tool that starts background work | `202` `{"run_id", "job_id", "status": "queued"}`, or the same object as an MCP tool result's `structuredContent`. Fixture: `run-accepted.json` |
| `GET /api/v1/jobs?kind=&status=&cursor=&limit=` | `{"items": [JOB], "nextCursor"?: text}`; `limit` is 1 to 200; the key is absent on the last page. Fixture: `jobs.json` |
| `GET /api/v1/jobs/{id}` | `{"job": JOB}`. Fixture: `job.json` |
| `POST /api/v1/jobs/{id}/cancel`, `POST /api/v1/jobs/{id}/retry` | `{"job": JOB}`; cancel of a finished job returns it unchanged; retry is admin-only and for `failed` or `dead` jobs (`409` `conflict` otherwise) |
| `GET /api/runtime/runs/{id}` | `{"run": RUN, "job_id", "job_status"}`; `RUN` is `{"id", "status": "running\|succeeded\|failed\|timed_out\|killed\|cancelled\|pending_approval", "kind": "script\|agent\|prompt", "origin", "userEmail", "durationMs", "createdAt", "endedAt", "error", "exitCode", "contentHidden", "job_id", "job_status", "transcript": null\|{"model", "steps": [{"n", "cutOff"?, "calls": [{"tool", "args", "outcome", "result"}]}], "compactions"?: [{"beforeStep", "summary"}], "messages"?: [{"afterStep", "mode", "author", "text", "delivered"}], "usage": {"inputTokens", "outputTokens"}, "stop": null\|"completed\|max_steps\|timeout\|token_budget\|cancelled\|pending_approval\|model_error\|approval_denied\|approval_expired\|output_limit", "pending": [{"approvalId", "tool"}]}, "calls"}`. A run's own status wins over its job's, except a run still `running` whose job is finished; a failure stop (everything but `completed`, `cancelled`, `timeout` and `pending_approval`; also `cost_budget`, which the gateway does not send yet) makes the run failed. Another member's run is `contentHidden` for an administrator |
| `POST /api/runtime/runs/{id}/cancel` | `{"cancelled": true}`; `409` `not_running` when it ended |
| `POST /api/runtime/runs/{id}/messages` | `{"mode": "steer\|follow_up", "text"}` (at most 4 KB); `201` `{"message": {"id", "mode"}}`; `409` `not_running` or `message_limit_reached` (20 per run); `403` for an agent credential; `429` above 30 a minute |

```json
JOB = {"id": "job_<ulid>", "kind", "status": "queued|running|succeeded|failed|cancelled|dead",
       "attempts", "progress": {name: number}, "error": null|text,
       "createdAt", "startedAt": null|text, "finishedAt": null|text}
```

Source: the gateway's `lib/jobs/member-view.ts` and `lib/api/contract/jobs.ts`,
and `gateway/openapi/v1.json`, which the contract test checks every `zuano runs`
request against; read again against the core branch at 547f201. The statuses
are the gateway's six: a job that will be retried is `queued` again, not
`retrying`. The job routes take a CLI login as well as a browser session;
a member sees the jobs they started, an administrator all of them, and no job
input is returned. zuano treats an id that starts with `job_` as a job.

The run routes are read against the workflows branch at ae0cbec
(`lib/api/contract/runs.ts`, `lib/runtime/run-view.ts`,
`lib/agent-runs/transcript.ts`); they answer with the v1 refusal documents.

## Quota usage

`zuano usage` reads `GET /api/v1/billing/usage` (Bearer; no query), the route
and fixture described under billing above (`billing-usage.json`). It prints
`meters[]` (`meter`, `unit`, `used`, `included`, `overage`) and the period end.
The gateway has no `/api/org/usage`, no date range and no soft or hard limits.

## Signed documents

A document zuano acts on without a person reading it first carries an ed25519
signature, checked against the keys pinned for the gateway (the same keys as
signed downloads). The headers are `X-Content-Signature` (base64) and
`X-Content-Signature-Key-Id`; the signature covers the canonical JSON of the
response body (keys sorted at every depth, no whitespace). A body that is
unsigned, signed by an unpinned key or altered ends the command with exit 4
and nothing is used. Fixtures: none yet (the tests sign with a generated key).

## Starter packs

Admin routes need an owner or admin session and refuse the agent profile; a
refusal by the plan is a `402` as described above. Responses marked *signed*
carry the signature headers.

| Route | Request and response |
|---|---|
| `GET /api/packs?category=&source=installed` | `{"packs": [{"slug", "displayName", "version", "category", "source": "platform\|org", "summary", "installed", "fit"}]}` |
| `GET /api/packs/{slug}?version=` | `{"pack": {"slug", "displayName", "version", "summary", "category", "versions": [text], "connectors": [{"slug", "required", "credentialScope", "why"}], "skills": [name], "bundles": [name], "rules": [name], "readme"}}` |
| `POST /api/packs/{slug}/plans` | `{"version"?, "params": {}, "mode": "install\|update"}` answers a *signed* PLAN |
| `POST /api/packs/installs/{id}/plans` | `{"mode": "uninstall\|rollback", "toVersion"?, "disableConnectors"?}` answers a *signed* PLAN |
| `POST /api/packs/plans/{planId}/apply` | `{"planHash", "decisions": {"<seq>": "keep\|take"}}` answers `202` `{"installId", "jobId"}`; `409` `{"error": "plan_stale"}` when the organisation changed since the plan; `401 step_up_required` when the plan loosens a control |
| `GET /api/packs/installs`, `GET /api/packs/installs/{id}` | `{"installs": [INSTALL]}`, `{"install": INSTALL}` |
| `POST /api/packs/validate` | `{"manifest"}` answers `{"errors": [{"path", "message"}]}`, empty when every reference resolves |
| `POST /api/packs`, `POST /api/packs/{slug}/publish` | `{"manifest"}` answers `{"pack": {"slug"}}`; `{"version", "channel"}` publishes it |
| `GET /api/cli/sync/assignments` | the member's ASSIGNMENTS, *signed*, with `ETag: "<revision>"`; `If-None-Match` answers `304` |

```json
PLAN = {"planId", "planHash", "mode", "pack": {"slug", "version", "name"}, "params": {},
        "ops": [{"seq", "kind", "target": {}, "before", "after",
                 "status": "apply|noop|conflict|skipped_plan|skipped_platform|skipped_missing",
                 "loosens", "requires"?: {"feature"?, "limit"?, "requiredPlan"?}, "reason"?}],
        "credentialPrompts": [{"slug", "name", "scope": "org|personal", "status": "connected|missing|expired",
                               "neededBy": [text], "cliCommand", "connectUrl"}],
        "summary": {"apply", "noop", "conflict", "skipped", "loosening"}, "expiresAt"}
INSTALL = {"id", "status", "channel", "installedAt", "updateAvailable"?, "pack": {"slug", "version"},
           "ops": [{"applySeq", "seq", "kind", "target", "status", "reason"?}]}
ASSIGNMENTS = {"revision", "profiles": [{"id", "source": "pack", "name", "pack": {"slug", "version"},
               "rules": [{"name", "description"?, "alwaysApply", "globs"?, "agents": ["all"|agent], "body", "sha256"}],
               "skills": [{"resourceId", "versionId", "name", "version"}],
               "bundles": [{"name", "version", "channel"}]}],
               "connectRequired": [{"slug", "scope", "reason"}]}
```

Operation kinds: `connector.enable`, `connector.prompt`, `group.create`,
`group.map`, `resource.enable`, `resource.assign`, `risk.cell`,
`risk.override`, `approvals.approver_group`, `approvals.grant_max`,
`workflow.create`, `sync_profile.upsert`. A plan is applied only with the
`planHash` of the plan the person was shown.

Source: starter packs plan (manifest, planner, apply, member delivery and CLI
sections). The plan names the routes, the plan and assignments documents and
the exit statuses; the `{"pack": ...}`, `{"installs": ...}` wrappers, the
`validate` route, the `version` field of a delivered skill (the CLI installs
by version) and the signature headers are this client's decisions. The plan
asks for exit 20 on `plan_stale`; 20 is taken by a failed eval, so a stale
plan exits 15 with the message to run `zuano pack plan` again.

## Skills from sessions

Routes under `/api/skills/from-session` (Bearer, personal session).

| Route | Request and response |
|---|---|
| `GET /consent` | `{"version", "text"}`: the words a person accepts before an upload |
| `POST /captures` | one of `{"source": "agent_run", "run_id"}`, `{"source": "mcp_session", "session_ref", "goal"}`, or `{"source": FORMAT, "session": SESSION, "turn_range": {"from", "to"}}`; each with `"consent": {"statement_version"}` and optional `"redact_terms"`. Answers `201` `{"capture": CAPTURE, "extraction": null}`; `413` too large (exit 22); `422` unparseable with a message (exit 2) |
| `POST /captures/{id}/extract` | `{"mode": "new_skill\|eval_cases", "target_resource_id"?}` answers `202` with the extraction (`{"id", "status", ...}`) |
| `GET /extractions/{id}` | `{"id", "capture_id", "mode", "status": "queued\|running\|succeeded\|failed\|cancelled\|superseded", "proposal": {"name", "title", "description", "instructions", "requires": {"connectors": [{"slug"}]}, "cases": [], "warnings": [{"code", "detail"}], "provenance"}\|null, "error", "error_class"}` |
| `POST /extractions/{id}/accept` | `{"proposal", "mode", "target_resource_id"?, "set_id"?, "then"?: "evals\|evals_optimize"}` answers `201` `{"mode", "resource_id", "version_id", "set_id", "cases_added", ...}` |
| `GET /captures`, `GET /captures/{id}`, `DELETE /captures/{id}` | `{"captures": [CAPTURE]}`; `{"capture": CAPTURE, "session", "extraction"}`; `CAPTURE` is `{"id", "source", "via", "status", "goal", "bytes", "turns", "tool_calls", "redaction": {"counts", "placeholders"}, "injection_flagged", "consented", "intended_mode", "intended_skill_id", "expires_at", "created_at"}` |

`SESSION` is `zuano.session/v1`: `{"format", "source", "agent"?, "title"?,
"startedAt"?, "endedAt"?, "cwdHint"?, "turns": [{"i", "role": "user\|assistant\|tool",
"text", "toolCalls"?: [{"id"?, "name", "service"?, "tool"?, "kind":
"gateway\|mcp_other\|builtin", "argsPreview", "resultPreview"?, "outcome"?}],
"sidechain"?}], "stats", "redaction": {"rulesVersion", "clientRedacted",
"counts", "placeholders"}}`. The CLI sends it already redacted; the gateway
redacts again and its report is the one shown. A turn is at most 8,000
characters, arguments 1,000 and results 1,500, and a session at most 400 turns.

The redaction rules are the file `internal/redact/redaction-rules.json`
(`zuano.redaction/v1`). The gateway's copy must be byte-identical; with
`ZUANO_CONTRACT_FIXTURES` set to the gateway's fixtures, a test fails when
`redaction-rules.json` there differs.

Personal skills (this client's decisions; the plan names the scope and the
flags only): `POST /api/marketplace/publish` takes an optional multipart field
`scope` (`personal` or `org`) and answers `scope` and, for a skill awaiting
review, `reviewUrl`; `GET /api/marketplace/skills?scope=personal` answers
`{"skills": [{"id", "slug", "name", "version", "sizeBytes", "createdAt",
"promotion": {"state"}?}]}`; `POST /api/marketplace/resources/{id}/promote`
answers `202` `{"versionId", "state", "reviewUrl"}`; and the signed assignments
document gains `"personalSkills": [{"resourceId", "versionId", "name",
"version"}]`, which `zuano sync` installs for the member's devices.

Source: session-to-skill plan (normalized session, privacy, surfaces and CLI
sections). The plan names the capture, extract, accept and list routes and the
session shape; the `consent` route, the response wrappers, `turnRange` and the
extraction document are this client's decisions. The shape of each agent's
session file is read from the formats as currently documented and may need
adjusting against real files from newer agent versions.

## Data loss prevention

| Route | Request and response |
|---|---|
| `GET /api/admin/dlp/policy[?format=yaml]` | `{"policy": {"version", "spec": {"mode", "rules": []}}}`, or the YAML document as it is |
| `PUT /api/admin/dlp/policy[?dryRun=true]` | the document as `application/yaml` or `application/json`; answers `{"version"}`, or with `dryRun` `{"diff": {"changes": [CHANGE]}, "impact": {"days", "wouldBlock", "wouldHold", "wouldMask", "wouldTokenize", "byRule": [{"rule", "count"}]}}`; `422` `{"error": "policy_invalid", "errors": [DIAG]}` (exit 40); `401 step_up_required` |
| `GET /api/admin/dlp/policy/versions` | `{"versions": [{"version", "createdAt", "actor", "mode", "source"}]}` |
| `POST /api/admin/dlp/test` | `{"text" \| "json", "service"?, "tool"?, "direction": "inbound\|outbound"}` answers `{"findings": [{"class", "detector", "confidence", "count", "masked"}], "decision": {"action", "rule"}}`; nothing is logged |
| `GET /api/admin/dlp/findings?from=&class=&service=` | `{"findings": [{"id", "at", "class", "detector", "service", "tool", "outcome", "enforced", "count"}]}`; never a value |
| `GET /api/admin/dlp/stats?from=&groupBy=` | `{"stats": [{"key", "count"}]}` |
| `POST /api/dlp/findings/{id}/feedback` | `{"verdict": "false_positive\|true_positive", "scope": "value\|tool\|path"}` |
| `POST /api/admin/dlp/hash` | `{"detector", "value"}` answers `{"key": "vk1_..."}`; the value is not stored |
| `GET /api/admin/connectors/data-profiles`, `PUT .../{slug}/data-profile` | `{"profiles": [{"service", "category", "residency", "basis"}]}`; `{"residency", "basis"}` |

Source: DLP and compliance packs plan (Part 1 APIs and CLI). The plan names the
routes and commands; the wrappers, `dryRun`, the impact fields and the
`direction` spellings are this client's decisions.

## Compliance packs

| Route | Request and response |
|---|---|
| `GET /api/compliance/packs?from=&to=` | `{"packs": [{"id", "name", "version", "coverage": {"covered", "partial", "gaps", "total"}}]}` |
| `GET /api/compliance/packs/{pack}/controls?from=&to=` | `{"controls": [{"id", "title", "status": "covered\|partial\|gap\|manual", "sources", "records", "gapNote"?}]}` |
| `POST /api/compliance/exports` | `{"pack", "from", "to"}` answers `202` `{"export_id", "job_id"}` |
| `GET /api/compliance/exports`, `.../{id}`, `DELETE .../{id}` | `{"exports": [...]}`, `{"export": {...}}` |
| `GET /api/compliance/exports/{id}/download` | `{"links": [{"volume", "url", "filename"}]}`: one short-lived address per volume, https or on the gateway; no hash |
| `GET\|POST /api/compliance/schedules`, `DELETE .../{id}` | `{"schedules": [...]}`; `{"pack", "frequency": "weekly\|monthly\|quarterly", "rangeDays", "recipients"}` answers `{"schedule": {"id"}}` |
| `POST /api/compliance/exports/{id}/shares` | `{"to", "expiresInDays"}` answers `{"share": {"url", "expiresAt"}}` |
| `GET\|POST /api/compliance/incidents`, `GET .../{id}` | `{"incidents": [...]}`, `{"incident": {...}}`; create `{"title", "severity", "detectedAt", "description"}` answers `{"incident": {"id"}}` |
| `GET\|POST /api/compliance/dsr`, `POST .../{id}/execute` | `{"requests": [...]}`; create `{"kind", "subject"}` answers `{"request": {"id"}}` |
| `POST /api/compliance/access-reviews`, `GET .../{id}`, `POST .../{id}/apply` | `{"scope", "dueDays"}` answers `{"review": {"id"}}`; `{"review": {...}}` |
| `GET /.well-known/zuano-evidence-keys` | `{"keys": [{"kid", "alg": "ed25519", "publicKey"}]}` |
| `GET /.well-known/zuano-audit-keys` | `{"keys": [...]}`: the keys that sign the hourly audit checkpoints. `compliance verify` does not fetch them; it reads the audit keys from the bundle's signed key file, or from the `audit` list of a `--keys` file |

A bundle (format 1) is one zip, or numbered volumes of a large one (the manifest
is in the last). Its files: `manifest.json`, `manifest.sig`, `controls.csv`,
`summary.pdf`, `README.txt`, `evidence/`, `customer-evidence/`,
`audit/events.part-NNN.jsonl`, `audit/checkpoints.jsonl`,
`audit/verification.json` and `keys/public-keys.json`
(`{"audit": [key], "evidence": [key]}`). The manifest is `{"format": 1,
"exportId", "pack": {"id", "version"}, "mapping", "org": {"id", "slug"},
"range": {"from", "to"}, "auditRange": {"from", "to"}, "generatedAt",
"generator", "requestedBy", "volumes", "files": [{"path", "sha256", "size",
"volume"}], "coverage", "disclaimer", "evidenceKeyId"}` and does not list itself
or its signature. `manifest.sig` is `{"purpose": "compliance-manifest", "kid",
"alg": "ed25519", "signature"}` with the base64 Ed25519 signature over the
canonical JSON (keys sorted by UTF-16 code unit, no spaces) of
`{"purpose":"compliance-manifest","document":<manifest>}`. An audit row is one
canonical JSON object per line with at least `id`, `orgId` and `ts`; its leaf is
`SHA-256(0x00 || canonical JSON of the row without its null columns)`. A
checkpoint line is `{"orgId", "hourStart", "rowCount", "firstId", "lastId",
"root", "kid", "signature"}` (the root hex, one per UTC hour with rows) with the
base64 Ed25519 signature over the canonical JSON of `{"purpose":
"audit-checkpoint", "orgId", "hourStart", "rowCount", "firstId", "lastId",
"root"}`. `audit/verification.json` (`{"hours", "verified", "unsigned",
"failures", "ok"}`) is the gateway's own result and is compared with the one
recomputed. `internal/evidence/evidencetest` writes a bundle of this shape with
test keys; with `ZUANO_GATEWAY_BUNDLE` (the volume files, separated like a PATH)
and `ZUANO_GATEWAY_EVIDENCE_KEYS` (the published key document) set, a test
verifies a bundle the gateway built.

Source: the gateway's `lib/compliance/export/{bundle,manifest,audit,verify,zip}.ts`
and `docs/reference/compliance-bundle.md` on the integration branch.

## Agent inventory and access reviews

| Route | Request and response |
|---|---|
| `POST /api/agents/devices/report` | the device report, personal session only: `{"installId", "cliVersion", "os", "arch", "hostLabel", "agents": [{"id", "version"?, "gatewayMcp", "mcpServers": [{"name", "transport": "http\|stdio", "host"?, "command"?, "firewall"}]}]}`; never arguments, environment values or headers |
| `GET /api/agents?kind=&status=&owner=&label=k=v&stale=true&exposure=&can=&risk=&mode=` | `{"agents": [{"id", "name", "kind", "owner", "status", "lastActivity", "exposure", "labels", "reviewDue"}]}` |
| `GET /api/agents/{id}` | `{"agent": {...row, "credentials": [{"kind", "createdAt", "expiresAt"}], "device": {"hostLabel", "os"}, "access": [{"service", "risk", "mode", "source"}], "exposureFactors": [text]}}` |
| `GET /api/agents/{id}/activity?from=&to=` | `{"activity": {"calls": [{"service", "count"}], "approvals", "refusals"}}` |
| `POST /api/agents/{id}/suspend`, `/revoke` | `{"reason"}`; `POST .../resume` `{}`; `401 step_up_required` for resume and revoke |
| `GET /api/agents/devices`, `GET /api/agents/shadow-mcp` | `{"devices": [{"hostLabel", "os", "cliVersion", "owner", "lastReportAt", "agents": [{"id", "gatewayMcp"}]}]}`, `{"servers": [{"name", "transport", "host"?, "command"?, "devices"}]}` |
| `GET /api/access-reviews`, `GET /api/access-reviews/{id}`, `GET .../{id}/export?format=csv\|json` | `{"reviews": [{"id", "name", "status", "dueAt", "progress": {"decided", "total"}}]}`; `{"review", "items": [{"identityId", "name", "reviewer", "decision"}]}`; the export body as it is |
| `GET /api/cli/whoami` | gains `"identityId"` and `"identityStatus"`; carries `"orgId"` (null when the credential has none), the organisation it acts in. `zuano whoami` prints it as `Org:`, and `recipes show` uses it for an organisation recipe when no `--org` is given |
| login: `POST /api/cli/token`, `POST /api/cli/device/code` | the request gains `install_id` (32 hex characters, an identifier and not a credential) |

A request from a suspended, revoked or expired identity answers `403` with
`{"error": "identity_suspended" | "identity_revoked" | "identity_expired",
"message"}`; zuano exits 33. A workflow run resumed under an identity that may
no longer run it answers `403` `identity_refused`, which exits 33 as well. The
check that cannot read an identity's status answers `503` `identity_check_failed`
and is an ordinary failure (exit 1): retry it. The gateway's MCP entry written by `zuano sync`
carries `X-Zuano-Install: <install id>` for the agents whose config takes
headers.

Source: agent inventory and policy as code plan (identity model, device report,
surfaces). The plan names the routes and commands; the response wrappers, the
`whoami` fields and the `host`/`command` split of the device report are this
client's decisions.

## Policy as code

| Route | Request and response |
|---|---|
| `GET /api/v1/policy/document` | `{"releaseId", "contentHash", "files": [{"path", "content"}]}`: the live policy as the files it consists of |
| `POST /api/v1/policy/validate` | `{"files": [{"path", "content"}]}` answers `200` `{"valid", "sections", "kinds"}`, or `422` `{"error": "policy_invalid", "diagnostics": [DIAG]}` |
| `POST /api/v1/policy/plan` | `{"files", "base"?: "live"\|<release id>}` answers `{"id", "plan": PLAN, "markdown", "createdAt", "expiresAt"}` or the `422` above |
| `POST /api/v1/policy/releases` | `{"files", "expectedParentId"?}` answers `200` `{"changed", "release": {"id", "seq", "source", ...}, "classification", "changes"}`; `202` `{"pendingApplyId", "url", "classification", "expiresAt"}` when an approval is required; `409` `policy_conflict` (exit 41) or `policy_managed_in_git` (exit 42) |
| `GET /api/v1/policy/pending/{id}` | `{"id", "status": "pending\|approved\|applied\|denied\|expired\|superseded", "releaseId", "url", ...}`; `410` `policy_pending_expired` |
| `GET /api/v1/policy/status` | `{"management": "dashboard\|git", "activeRelease": {"id", "seq", "source", "createdAt"}\|null, "repo": {"repo", "branch", ...}\|null, "breakGlass": {"until", "by", "reason"}\|null, "drift": {"live", "repo", "integrity"}, "pendingApplies"}` |
| `GET /api/v1/policy/releases/{id}/diff?against=<release id>\|live` | `{"changes": [{"path", "kind", "before", "after"}]}` from `against` (default: the parent) to the release. The CLI shows `releases diff <a> <b>` as a to b (it asks for `{b}` against `a`) and `diff --live` as active release to live policy, by turning the gateway's live-to-release answer around: before and after swap, added and removed swap, loosening and tightening swap; `before` or `after` is `null` for an entry added or removed; `409 policy_release_unverified`, `503 policy_signing_unavailable` |
| `GET /api/v1/policy/releases?limit=&cursor=`, `GET .../{id}` | `{"items": [{"id", "seq", "source", "createdAt", "active", "actorRef", "reason"}], "nextCursor"?}`, `{"release": {..., "changedSections", "skippedUpstreams", "rolledBackTo"}}` |
| `POST /api/v1/policy/releases/{id}/rollback` | `{}` answers `{"changed", "release": {"id", ...}, "classification", "changes", "skippedUpstreams"}`; `401 step_up_required` |
| `POST /api/v1/policy/freeze` | `{}`; `{"changed", "release"}`; `401 step_up_required` |
| `POST /api/policy/ci/token` | `{"provider": "github\|gitlab", "idToken"}` answers `{"token", "expiresIn"}`: a workload token that is sent as the bearer of the policy routes that accept it (validate, plan, apply, pending and freeze) |

The document, status, release and rollback routes answer `403`
`browser_session_required` to a token, the CLI's included; the CLI says so and
points to the dashboard.

```json
DIAG   = {"code"?, "message", "file"?, "line"?}
CHANGE = {"path", "kind": "loosening|tightening|neutral", "file"?, "line"?, "before"?, "after"?}
PLAN   = {"baseReleaseId", "classification": "tightening|loosening|mixed|neutral",
          "changes": [CHANGE], "loosening": [CHANGE],
          "decisions": [{"service", "risk", "before", "after", "direction", "identities", "tools"}], ...}
```

The JSON Schema of the document is `internal/policyfile/schema/policy-v1.json`;
the gateway serves the same file at `/schemas/policy/v1.json`, and a test
compares them when `ZUANO_CONTRACT_FIXTURES` holds the gateway's
`policy-v1.json`. In a CI job, zuano exchanges the job's OIDC token (GitHub's
Actions token, or the GitLab variable `ZUANO_ID_TOKEN`) for the workload token.

Source: agent inventory and policy as code plan (file format, plan, apply, CI
and CLI sections). The plan names the routes, the CLI commands and exit codes
40 to 42; the shapes above are the gateway's own (`openapi-v1.json`). The
embedded schema is this client's reading of the file format and is replaced by
the gateway's when it publishes one.

## Chat approvals

| Route | Request and response |
|---|---|
| `GET /api/me/chat-identities` | `{"identities": [{"id", "provider": "slack\|teams", "tenantId", "workspace", "externalUserId", "method": "chat_link", "dmOptOut", "linkedAt"}]}`; fixture `chat-identities.json` |
| `GET /api/admin/chat/installations` | `{"installations": [{"id", "provider", "tenantId", "displayName": null\|text, "status", "statusDetail": null\|text, "enterpriseInstall", "scopes", "settings", "createdAt"}], "configured": {"slack", "teams"}}`; `403` for a member; fixture `chat-installations.json` |
| `GET /api/admin/chat/reachability` | `{"approvers": [{"email", "role", "reachable", "providers", "optedOut"}], "reachable", "total"}`: approvers and how many can be reached in chat; fixture `chat-reachability.json` |
| `GET /api/chat/link/{provider}/start[?tenant=]` | a browser redirect (`303`, the provider's address in `Location`) for the signed-in member to prove which chat account is theirs; the CLI opens it and never follows it |
| `GET /api/admin/approval-routes[/{id}]` | `{"routes": [ROUTE]}`, `{"route": ROUTE}`; readable by a personal CLI session |
| `POST /api/admin/approval-routes/test` | `{"service", "tool", "risk", "source"?, "requester"?, "routeHint"?}` answers `{"route": {"id", "name", "isDefault"}, "restrictDeciders", "fourEyes", "detail", "recipients": [{"email", "via", "groupId"?, "status": "mapped\|unmapped\|opted_out"}], "channels": [{"installationId", "conversationId"}], "droppedGroups": [id]}`; sends nothing; fixture `chat-approval-route-test.json` |
| `GET /api/approvals/{id}` | the approval object also carries `"notified": [{"channel": "slack\|teams\|email\|inbox", "target"?, "state": "pending\|delivered\|failed", "at"?}]` |

```json
ROUTE = {"id", "name", "priority", "match": {"services", "tools", "risks", "sources", "routeHints", "requesterGroups"},
         "targets": [{"kind": "dm_requester\|dm_group\|channel", "groupId"?, "installationId"?, "conversationId"?}],
         "restrictDeciders", "fourEyes", "detail": null\|"preview\|keys\|digest", "reminders": [number], "escalation": null\|{...},
         "enabled", "isDefault", "stored", "updatedBy", "updatedAt"}
```

The built-in default route has the id `apr_builtin_default`, priority 1000 and `stored: false`. (`GET /api/admin/approval-routes` lists it after the stored routes; fixture `chat-approval-routes.json`.)

Source: chat approvals plan (routes, identity mapping, REST and CLI sections).
The plan names the routes and the CLI commands; the `{"routes": ...}` wrappers,
the shape of `notified`, `reachability`, the identities list and the link start
path are this client's decisions.

## Workflows

Everything is under `/api/v1/workflows`. `{installation}` is a `wfi_` id or the
installation's MCP tool name.

| Route | Request and response |
|---|---|
| `GET /installations` | `{"installations": [INSTALLATION]}` |
| `GET /installations/{id}` | `INSTALLATION` |
| `POST /installations` | `{"name", "resourceId"?, "version"?, "customManifestId"?, "params"?, "runAs"?: "fixed\|caller", "runAsUserId"?, "invocations"?, "invokers"?, "mcpToolName"?, "listing"?: "handle/slug", "channel"?}` answers `201` `INSTALLATION`, a draft; a listing excludes `resourceId` and `version`; an agent's request may be held (`202`, exit 12) |
| `PATCH /installations/{id}`, `DELETE /installations/{id}` | change fields; `204` |
| `POST /installations/{id}/pause`, `/disable` | `INSTALLATION` |
| `POST /installations/{id}/upgrade` | `{"version"?, "acknowledgeMajor"?}` answers `{"installation", "classification": "patch\|minor\|major", "from", "to"}`; a major change needs a browser session |
| `GET /installations/{id}/preapprovals` | `{"preapprovals": [{"id", "step_path", "service", "tool", "per_day_limit", "approved_by", "expires_at"}]}` |
| `GET /templates?q=&category=&service=&ready=&cursor=&limit=` | `{"templates": [TEMPLATE], "next_cursor": null\|text}` |
| `GET /templates/{resourceId}[?version=]` | `TEMPLATE` plus `"manifest"`, `"analysis": {"permissions": [{"service", "tool", "risk"}], "preapprovableSteps"}`, `"input_schema"`, `"output_schema"` (`null` when there is none) |
| `POST /validate` | `{"manifest"}` answers `200` `{"valid": true, "manifest_digest", "analysis": ANALYSIS}` or `{"valid": false, "issues": [{"pointer", "message", "stepId"?}]}`; nothing is stored |
| `POST /draft` | `{"manifest", "install"?: {"name", "params"?}}` answers `201` `{"custom_manifest_id", "manifest_digest", "analysis", "installation": null\|INSTALLATION}`; `422` `manifest_invalid` with `issues` (exit 16) |
| `POST /{installation}/runs[?wait=N]` | header `Idempotency-Key` (required, else `400`); `{"input", "mode"?: "live\|test\|dry_run"}`; `200` `{"run": RUN}` when it finished within `wait` seconds (at most 55), `202` `{"run_id", "status", "links"}` otherwise; `422` `input_invalid` with `issues` (exit 18) |
| `GET /{installation}/runs?status=&invocation=&cursor=` | `{"runs": [RUN], "next_cursor"}` newest first |
| `GET /runs/{run}?after=<seq>` | `{"run": RUN, "steps": [STEP], "next_after": null\|seq}`; only steps with `seq` greater than `after` |
| `POST /runs/{run}/cancel` | `RUN` |
| `POST /studio/drafts` | `{"manifest"?, "source"?: "blank\|import\|template\|run\|version"}` answers `201` `DRAFT` |
| `GET /studio/drafts/{workflow}` | `DRAFT` |
| `PUT /studio/drafts/{workflow}` | `{"baseRevision", "ops": [OP], "source"?: "human\|json", "sessionId"?}` answers `{"draft": DRAFT, "inverse": [OP]}`; a stale `baseRevision` answers `409` `draft_conflict` with `issues` `[{"pointer": "/revision", "message": current}]` (exit 25); a draft held by another editor answers `409` `draft_locked` |
| `POST /studio/drafts/{workflow}/checkpoints` | `{"name", "baseRevision"}` |
| `GET /studio/drafts/{workflow}/samples?after=&limit=` | `{"samples": [{"id", "name", "invocation", "payload"}], "next"}` |
| `GET /studio/drafts/{workflow}/diff?from=&to=` | `from` and `to` are `draft`, `rev:<n>` or `v:<version>`; answers `{"from", "to", "diff": {"stepsAdded", "stepsRemoved", "stepsChanged", "stepsMoved", "permissionsAdded", "permissionsRemoved", "connectorsAdded", "invocationsChanged"}, "input_change", "output_change": "none\|compatible\|breaking", "upgrade_class", "reasons"}` |
| `POST /studio/drafts/{workflow}/simulate` | `{"samples": [name], "inputs": [{"name", "input"}]}` answers `202` `{"batch", "runs": [{"name", "run_id": null\|id, "error": null\|{"code", "message"}}]}` |
| `GET /studio/drafts/{workflow}/simulate?runs=a,b` | `{"runs": [{"id", "status", "steps"}], "coverage": null\|{"edges": [{"step_id", "label", "exercised"}], "exercised", "total"}}` |
| `POST /studio/drafts/{workflow}/publish` | `{"revision", "version", "channel"?: "stable\|beta", "notes"?, "override_eval_gate"?}` answers `201` `{"version", "upgrade_class", "gates": [{"gate", "status"}]}` |

| `GET /{installation}/metrics?days=&group_by=version\|invocation\|day&version=&invocation=` | `{"window": {"from", "to"}, "total": SUMMARY, "groups": [{"key", "summary": SUMMARY}], "truncated"}`; needs a plan with workflow metrics |
| `GET /{installation}/compare?baseline=&candidate=&days=&invocation=` | `{"breached": [GUARDRAIL], "satisfied": [GUARDRAIL], "insufficient": [GUARDRAIL], "comparison": {"verdict": "better\|no_difference\|worse\|insufficient_data", "metrics": {KEY: {"baseline", "candidate", "delta", "ci95", "samples": [n, n]}}}}`; `GUARDRAIL = {"metric", "maxDegradation"}` |
| `POST /{installation}/eval-gate` | `{"manifest", "suite_ids"?}` answers `{"status", "exit_code": 0\|20\|21, "baseline", "suites": [{"id", "name", "verdict", "pass_rate", "run_id", "report"}]}`; `422` `manifest_invalid` with `issues` |
| `POST /runs/{run}/replay` | `{"reuse_model_outputs"?, "live_reads"?, "model_map"?: {old: new}}` answers `201` `{"id", "kind", "run_id", "status"}` |
| `POST /runs/{run}/rerun-from-step` | `{"from_step_path", "version"?\|"draft"?, ...replay options}` answers `201` as a replay; `409` `replay_incompatible` with the steps that differ in `issues` |

A run read on its own (`GET /runs/{run}`) carries `run.outcome` (`verified`, `failed_verification`,
`unverified`, `pending`) and `run.verification`: `{"required", "passed", "failed", "pending",
"skipped", "expired", "checks": [{"id", "kind", "required", "status", "score"}]}`. Resuming a failed run
(`POST /runs/{run}/resume`) is refused to keys and agents (`403` `browser_required`) and confirmed with a
passkey, so the CLI only opens `/workflows/runs/{run}`.

`SUMMARY` holds `runs`, `succeeded`, `failed`, `dead`, `cancelled`, `executionSuccess` `{rate, low, high, n}`,
`outcome` `{verified, failedVerification, unverified, pending, success, coverage}`, `cost` `{totalNano,
meanNano, p95Nano}`, `activeMs` `{p50, p95}`, `intervention` `{runs, rate}` and `quality` `{score}`; a rate
with no data is `null`.

`DRAFT = {"workflow_id", "revision", "manifest", "validation": {"valid", "issues"?, "analysis"?}}`.
An `OP` is one of the gateway's edit operations (`setMeta`, `setInput`, `setOutput`,
`setVerify`, `setLimits`, `setParam`, `removeParam`, `setInvocation`,
`removeInvocation`, `addStep`, `removeStep`, `updateStep`). `push` keeps a step
in place with `updateStep` when the tree is unchanged and replaces the step tree
(`removeStep`, `addStep`) otherwise.

Pages the CLI opens (no API call): `/workflows/{id}` (turn on, pre-approve),
`/approvals/{id}` for a held step.

```json
INSTALLATION = {"id": "wfi_...", "name", "status": "draft|enabled|paused|disabled", "paused_reason": null|text,
                "resource_id": null|text, "version": null|text, "custom_manifest_id": null|text,
                "mcp_tool_name": null|text, "consecutive_failures", "failure_threshold", "last_run_at": null|time}
TEMPLATE = {"resource_id", "slug", "name", "summary", "category", "version", "versions": [v], "services": [slug],
            "required_connectors": [{"service", "purpose", "optional"}], "max_risk", "missing_connections"?: [slug]}
RUN = {"id": "wfr_...", "installation_id", "status": "queued|running|held|succeeded|failed|cancelled|dead|skipped",
       "mode", "outcome", "output"?, "error_code"?, "error"?, "finished_at": null|time}
STEP = {"path", "seq", "step_id", "kind", "status": "running|succeeded|failed|held|denied|expired|skipped",
        "attempt", "approval_id": null|text, "error_code", "error"}
ANALYSIS = {"maxRisk", "permissions": [{"service", "tool", "risk"}], "preapprovableSteps": [step id],
            "requiredFeatures": [key]}
```

A step in `held` waits for the approval at `/approvals/{approval_id}`. A `failed`
or `dead` run with a `denied` or `expired` step exits 10 or 11.

Trigger bindings that reach a workflow are `{"kind": "workflow_signal", "workflow", "signal",
"correlate", "data"?}`; a workflow that starts from an event declares it in its manifest.

Source: the gateway's `/api/v1/workflows` routes and `docs/reference/` on the
integration branch.

## Private networks

`zuano networks` uses the administrator routes; mutations by an agent session
are refused locally with exit 10, and a held write exits 12. A network is named
by `name`, `slug` or `id`; the CLI lists networks and picks the id.

| Request | Carries / answers |
|---|---|
| `GET /api/admin/networks` | `{"networks": [{"network": {"id", "slug", "name", "status", "dataClass", "settings", ...}, "agents": {"total", "online", "pending"}, "bindings", "health": "online\|degraded\|offline\|disabled", "lastSeenAt"}], "entitled"}` |
| `POST /api/admin/networks` | `{"name", "description"?, "dataClass"?}`; `201` `{"network": {...}}`; `402 plan_required` without the add-on |
| `GET /api/admin/networks/{id}` | the same entry as the list |
| `DELETE /api/admin/networks/{id}` | `{"deleted": true}`; needs a passkey confirmation |
| `POST /api/admin/networks/{id}/enrollment-tokens` | `{"uses"?, "ttlSeconds"? (60 to 86400), "requireApproval"?}`; `201` `{"id", "token": "nxt_...", "maxUses", "requireApproval", "expiresAt", "install": {"linux", "debian", "docker"?, "kubernetes"?}}`. The token is returned once and is not an MCP tool |
| `GET /api/admin/networks/{id}/agents` | `{"agents": [{"id", "name", "status": "pending\|active\|revoked", "connected", "version", "os", "arch", "lastSeenAt", "enrolledAt", "keyNotAfter", ...}], "live"}`; `live` false means the connection state is the last stored one |
| `POST /api/admin/networks/{id}/agents/{agent}/approve`, `/rotate`, `/revoke` | `{"reason"?}`; `200` `{"ok": true}`. The CLI turns an agent's name into its id first |
| `GET /api/admin/networks/{id}/allowlist` | `{"drift", "targets": [{"name", "kind", "agents", "methods", "pathGlobs", "mcpTools", "bindings", "drift"}], "unserved": [name]}` |
| `GET /api/admin/networks/{id}/bindings` | `{"bindings": [{"id", "kind": "connector\|mcp_server", "service", "target", "credentialsMode", ...}]}` |
| `POST /api/admin/networks/{id}/bindings` | `{"kind", "service", "target", "credentialsMode"?: "agent\|gateway"}`; `201`. Built-in services are refused with `binding_not_supported` |
| `DELETE /api/admin/networks/{id}/bindings/{binding}` | `{"deleted": true}`; the CLI finds the binding's id in the list by kind, service and target |
| `GET /api/admin/networks/{id}/events?before=&limit=` | `{"events": [{"id", "agentId", "type", "details", "ts"}], "next"}`, newest first |
| `GET /api/admin/networks/{id}/enrollment-tokens` | `{"tokens": [{"id", "createdAt", "expiresAt", "maxUses", "usesLeft", "requireApproval"}]}`: the tokens that can still be used, never a secret |
| `GET /api/admin/networks/{id}/logs?agent=&target=&outcome=&since=&before=&limit=` | `{"logs": [{"id", "ts", "agent", "agent_id", "level", "event", "target", "method", "path", "status", "outcome", "code", "duration_ms", "audit_ref", "message"}], "next"}`, newest first; `since` and `before` are UTC timestamps, `limit` 1 to 200 (default 50); `next` is the `before` of the following page, or null |
| `POST /api/admin/networks/{id}/test` | `{}`; `200` `{"results": [{"agent", "agent_id", "ok", "rtt_ms", "error"?}], "via": "broker"}`. The time is the gateway-to-broker round trip. An empty list means no agent is online (exit 34); `409` `network_disabled`; `503` `broker_unavailable` when the broker did not answer in time |

`PATCH /api/admin/networks/{id}` (rename, settings, enable and disable) and
`DELETE /api/admin/networks/{id}/enrollment-tokens/{token}` have no command: the
first needs a passkey confirmation of the exact change, and revoking a token is
not built yet. The contract test fails for any other network operation the
document gains without a command.

A call whose body or MCP result carries `reason` `network_offline` or
`egress_unavailable` exits 34.

Source: private networking plan (8.2 routes, 8.3 commands, 6.5 errors). The
response wrappers, the token and binding request fields and the bindings
`DELETE` query are this client's decisions.

## Agent-to-agent

Bearer auth. The plan names the registry, chain, graph and explain routes; it
does not name a route that sends a message (the A2A proxy endpoint needs the
organisation slug), so `a2a call` uses the one below, which is this client's
decision. A refusal is `{"error": REASON, "message"}` or a task with `reason`;
the reasons that have exit statuses are in the exit-code table (50 to 53, 10, 11,
33). A held call answers `202` with the held-call document (exit 12).

| Request | Carries / answers |
|---|---|
| `GET /api/a2a/agents?kind=&external=1` | `{"agents": [{"id", "slug", "name", "kind": "hosted\|org_service\|external", "status", "card_state", "signature", "pending_changes", "exposure", "skills": [{"id", "risk", "classification_source", "description"}], "on_card_change", "endpoint", "residency", "dlp_categories"}]}` |
| `GET /api/a2a/agents/{slug}`, `GET /api/a2a/agents/{slug}/changes` | `{"agent": {...}}`; `{"changes": [{"id", "severity", "status", "at", "summary"}]}` |
| `POST /api/a2a/agents` | `{"kind": "external\|org_service", "cardUrl", "auth": "none\|stored\|per_user"}`; `201` `{"agent": {"slug"}, "review_url"}` (a path or an address on the gateway) |
| `GET /api/a2a/agents/{slug}/card?version=pinned\|live` | `{"card": {...}}` |
| `POST /api/a2a/agents/{slug}/messages` | `{"skill", "message", "context_id"?, "wait_seconds"?, "files"?: [{"param", "file_id"}]}`; answers `{"task": TASK}`; with `Accept: text/event-stream` a stream of `data: {"task": TASK, "final": bool}` events |
| `GET /api/a2a/chains?origin=me&status=&agent=` | `{"chains": [CHAIN]}` |
| `GET /api/a2a/chains/{id}` | `{"chain": CHAIN}` |
| `POST /api/a2a/chains/{id}/kill` | `{"reason"}`; `200`. Allowed for the origin, an administrator and an agent on its own chain |
| `GET /api/a2a/graph?from=&to=&window=30d` | `{"nodes": [{"id", "name", "kind", "external"}], "edges": [{"from", "to", "allowed", "rule", "calls", "refusals", "approvals", "spend_eur"}]}` |
| `GET /api/a2a/explain?from=&to=&skill=` | `{"decision": {"result": "allow\|deny\|approval", "reasons", "approvals", "ceilings", "edge": {"id", "file", "line"}}}` |

```json
TASK = {"id", "context_id"?, "state": "WORKING|INPUT_REQUIRED|AUTH_REQUIRED|COMPLETED|FAILED|CANCELED|REJECTED",
        "reason"?, "message"?, "artifacts"?: [{"name", "parts": [{"text"} | {"file_id", "name"}]}],
        "approval"?: {"approval_id", "approval_url", "effect": {"service", "tool", "risk"}}, "connect_url"?}
CHAIN = {"id", "status", "origin", "depth", "started_at", "audit": {"verified"},
         "budget": {"limits": {"tokens", "cost_eur", "tool_calls"}, "used": {...}},
         "hops": [{"id", "parent", "depth", "caller", "callee", "skill", "external", "state", "duration_ms",
                   "tokens", "cost_eur", "dlp_findings", "injection_flags",
                   "effects": [{"service", "tool", "risk", "approval_id", "outcome"}]}]}
```

Pages the CLI opens (no API call): `/agents/a2a/{slug}`. Text from cards and
agents is printed with control, bidirectional and zero-width characters
removed.

## Connector agent

`zuano-connector` speaks to the gateway's agent-facing routes and to the
broker. The plan leaves the byte-level choices below to the protocol document;
these are the ones this client implements, so the gateway and broker must
match them.

Gateway routes (the agent authenticates with a 60-second Ed25519 JWT it signs
itself: header `{alg: EdDSA, kid}`, claims `iss` agent id, `aud` the address
called, `net`, `iat`, `exp`, `jti`):

| Request | Carries / answers |
|---|---|
| `POST /api/networks/enroll` | `{token, sign_pub, enc_pub, name, version, os, arch, proto: [1], proof}` (keys are base64; `proof` is Ed25519 over `SHA-256("ctun.v1 enroll" ‖ the request without proof ‖ SHA-256(token))`); answers `{agent_id, network_id, org_id, org_slug, broker_url, gateway_jwks, gateway_kids, key_not_after}` |
| `GET /api/networks/agents/rotate/challenge` | bearer JWT; answers `{nonce}` |
| `POST /api/networks/agents/rotate` | bearer JWT; `{agent_id, new_sign_pub, new_enc_pub, nonce, old_kid, signature}`; the signature is the old key's over `SHA-256("ctun.v1 rotate" ‖ nonce ‖ new_sign_pub ‖ new_enc_pub)`; answers `{key_not_after}` |
| `GET /.well-known/<brand>/ctun-gateway-keys` | a JWK set of `OKP`/`Ed25519` keys with `kid` |
| `GET /api/networks/agents/config-hints` | bearer JWT; answers `{targets: [name]}` |

The release host serves `<update.url>/connector/<channel>/manifest.json` and
`manifest.json.sig` (base64 Ed25519 over the manifest bytes): `{version,
channel, expires_at, published_at, min_proto, artifacts: [{os, arch, url, sha256, size}]}` pointing at
bare binaries.

Broker connection: `GET <broker>/v1/agent/connect` upgraded to WebSocket with
subprotocol `ctun.v1`, `Authorization: Bearer <JWT>` (`aud` is the broker's
origin) and `X-Agent-Id`. A refusal is an HTTP status with `{"error": CODE}`, or
a close frame whose text is CODE: `agent_revoked`, `agent_unknown`, `key_expired`
(the agent exits 3), `version_unsupported` (retried hourly), `network_disabled`
(every 10 minutes).

Frames are binary messages: `ver u8 | type u8 | flags u8 | reserved u8 |
stream_id u32 | length u32 | payload`, big-endian, length at most 262144. Types:
HELLO 1, HELLO_ACK 2, OPEN 3, DATA 4, END 5, CANCEL 6, ERROR 7, STATUS 8, DRAIN 9,
WINDOW 10. Stream 0 carries HELLO, HELLO_ACK, STATUS and DRAIN.

* `HELLO` (JSON): `{agent_id, network_id, name, proto, version, os, arch,
  allowlist: {hash, targets: [{name, kind, methods?, path_globs?, mcp_tools?}]},
  max_concurrency}`. `HELLO_ACK`: `{server_time (ms or RFC 3339), min_version,
  heartbeat_s, drain, auto_update: off|patch|minor}`.
* `OPEN` (JSON): `{routing, keys, gateway_kid, sealed_header, header_sig}` where
  `routing` is `{request_id, target, kind, deadline_ms}` and `keys` is a list of
  `{kid, enc, ct}`: the content key wrapped with HPKE (base mode, DHKEM X25519
  and HKDF-SHA256, AES-256-GCM, `info` `"ctun.v1 request key " + request_id`) to
  each agent key (`kid` is the first 8 bytes of SHA-256 of the signing key, in
  hex). The sealed header is the request header JSON (fields in the plan's 5.4,
  plus `spill {upload_url, file_id, max_bytes, expires_at_ms}` and `file_refs`)
  under AES-256-GCM chunk 0. `header_sig` is Ed25519 by the gateway key over
  `SHA-256("ctun.v1 header" ‖ SHA-256(len-prefixed routing ‖ keys ‖ sealed_header))`.
* Chunks use the STREAM construction: nonce is a 4-byte prefix (the first four
  bytes of `SHA-256(content key ‖ "request")`) and an 8-byte counter, and the
  chunk kind (`H` header, `D` data, `F` final) is the associated data. `DATA`
  frames carry data chunks; `END` carries the final chunk, a JSON trailer
  `{sig}`: Ed25519 over `SHA-256("ctun.v1 end" ‖ the header digest ‖ rolling
  digest)`, where the rolling digest starts at `SHA-256("ctun.v1 stream")` and
  chains `SHA-256(previous ‖ chunk)` over the data chunks. A stream cut short, reordered or altered fails.
* Responses start with a `DATA` frame flagged `0x01`: the encapsulated key (32
  bytes, HPKE to `resp_pub`, `info` `"ctun.v1 response " + request_id`) followed
  by the sealed response header `{request_id, status, headers, spilled?}`. The
  response content key is the HPKE exporter `"ctun.v1 response key"` (32 bytes,
  stream label `response`). `END` carries the final chunk, a trailer
  `{agent_kid, sig, upstream_ms, agent_ms, bytes}`; `sig` is the agent's Ed25519
  over `SHA-256("ctun.v1 response" ‖ request_id ‖ encapsulated key ‖ sealed
  header ‖ rolling digest)`.
* `WINDOW` (JSON `{credit_bytes}`) grants credit for DATA frames of a stream;
  the initial window is 1 MiB each way, and the agent returns credit as it
  consumes request chunks.
* `ERROR` (JSON): `{code, retryable, dispatched, request_id?, message?}` with the
  codes of the plan (4.6) plus `agent_busy` (retryable, not dispatched),
  `body_too_large`, `file_fetch_failed`, `file_ref_unsupported` and
  `spill_unavailable`.
* `STATUS` every 60 seconds and on change: `{in_flight, paused, config_hash,
  uptime_s, last_upstream_error?, version, allowlist, list_changed?: [target],
  spill_unavailable?, policy_violations, logs?: [log lines]}`.
* A `DRAIN` from the broker makes the agent reconnect after 0 to 5 seconds. On
  shutdown the agent sends `DRAIN`, finishes running exchanges within
  `shutdown_grace` and answers the rest with `agent_shutdown`.

## MCP firewall

Bearer auth. The session and snapshot documents are signed (`X-Content-Signature`,
`X-Content-Signature-Key-Id`) with the firewall's own key ring, published at
`GET /.well-known/zuano-policy-keys` as `{"keys": [{"kid", "alg": "ed25519",
"publicKey"}]}` (separate from `/.well-known/zuano-signing-keys`). The CLI pins that
ring on first use, apart from the download keys, and `zuano config trust-key
--firewall` reviews a change. Each signed body carries `"purpose"`: `fw-session` for
the session and `fw-snapshot` for the snapshot, and a document whose purpose is not
the one it is used for is refused. A session that does not verify ends the command
before any tool is served (exit 4); a snapshot that does not verify is ignored.

| Request | Carries / answers |
|---|---|
| `POST /api/fw/local/session` | `{"slug"?, "fingerprint", "packageSpec"?, "installId", "agentId"?}`; signed `{"upstream": {"id", "slug"}, "status": "active\|pending\|unknown\|quarantined", "adminUrl"?, "settings": {"onDefinitionChange": "block\|warn", "offline": "deny\|allow_read_pinned", "unknown": "allow\|deny", "denyTools": [glob], "fastReads"?: bool}, "pins": [{"kind": "tool", "name", "hash", "state": "active", "risk": "read\|write\|destructive\|outward", "definition"}]}`. `quarantined` ends the command with exit 44 |
| `POST /api/fw/local/changes` | `{"upstream", "changes": [{"kind": "tool", "name", "change": "added\|modified\|removed", "oldHash"?, "newHash"?, "definition"?}]}`; `200` |
| `POST /api/fw/local/calls` | `{"upstream", "tool", "sessionRef", "arguments"}` (or `"argumentsDigest"` and `"localFindings"` with `--screen local`); answers `{"decision": "allow\|deny\|pending\|redact", "callId"?, "reason"?, "message"?, "approval_id"?, "url"?, "arguments"?}` |
| `POST /api/fw/local/calls/{callId}/result` | `{"error", "content"}` (or `"digest"` and `"localFindings"`); answers `{"decision": "allow\|redact\|withhold", "content"?, "message"?}`. A result the gateway cannot check is withheld |
| `POST /api/fw/local/snapshot` | `{"upstream"}`; signed `{"upstream", "digest", "expiresAt", "tools": [{"name", "hash", "risk"}], "deny": [glob]}`. Asked for only when the session has `fastReads`; the shim reuses it for 60 s or until `expiresAt`, whichever is first |
| `POST /api/fw/local/audit-batch` | `{"upstream", "sessionRef", "entries": [{"event": "call\|result", "callId", "tool", "at", "risk"?, "decision"?, "argumentsDigest"?, "snapshot"?, "findings"?, "severity"?, "digest"?, "error"?}]}`; `200`. Sent every 10 s, at 50 entries and on exit; a failed send is retried with the next batch (at most 5000 entries are kept) |
| `GET /api/fw/local/requirements` | `{"requiredRouting": bool}`; `zuano doctor` fails while an agent has an MCP server that is not routed. `404` means not required |
| `GET /api/firewall/upstreams?status=`, `GET /api/firewall/upstreams/{id\|slug}` | `{"upstreams": [UPSTREAM]}`, `{"upstream": UPSTREAM + {"settings", "endpoints", "connection", "hosting"}}`; UPSTREAM is `{"id", "slug", "name", "source": "url\|repo\|local\|package", "transport", "endpoint", "packageSpec", "status": "pending\|active\|quarantined\|disabled", "authMode", "exposure", "serviceTags", "toolCount", "pendingChanges", "pendingDefinitions", "requestedBy", "approvedBy", "approvedAt", "createdAt"}` |
| `POST /api/firewall/upstreams` | `{"slug", "name", "url"}` or `{"slug", "name", "package"}`, plus `"authMode"?: "none\|stored\|per_user"` and `"tags"?`; `201` `{"upstream", "jobId"?}`, `jobId` for a package build. Step-up `mcp_server_register` |
| `POST /api/firewall/upstream-requests` | as above plus `"reason"`; `201` `{"upstream"}`; `403` `member_requests_off` |
| `POST /api/firewall/upstreams/{id}/approve`, `.../quarantine`, `.../release`, `.../discover` | `{"upstream", "jobId"?}`, `{"upstream"}`, `{"upstream"}` (step-up `firewall_release`), `{"outcome": "checked\|skipped\|failed", "changes"}`; no body |
| `POST /api/firewall/upstreams/{id}/deploy` | `202` `{"jobId"}` |
| `GET\|PUT /api/firewall/upstreams/{id}/env` | `{"names": [text]}`; `PUT` takes `{"env": {NAME: value}}` (at most 30, values 1 to 8192 bytes; an empty object removes them); step-up `credential_write` |
| `GET /api/firewall/upstreams/{id}/definitions?state=&kind=` | `{"definitions": [{"kind", "name", "defHash", "state": "pinned\|pending\|quarantined\|rejected\|removed\|superseded", "risk", "riskSource", "allow", "executor", "needsReview", "definition", "screen", "decidedBy", "decidedAt", "lastSeenAt"}]}`; without `state`, the live ones (pinned, pending, quarantined) |
| `POST /api/firewall/upstreams/{id}/definitions/decide` | `{"items": [{"kind", "name", "defHash", "decision": "approve\|reject"}]}` (1 to 500); `{"approved", "rejected", "skipped"}`; approving needs step-up `firewall_pin_approve` for exactly the approved items |
| `POST /api/firewall/definitions/accept` | `{"upstreamIds": [id], "defHashes": [hash]}` (1 to 500 each, ids rather than slugs); `{"approved", "skipped", "upstreams", "setHash"}`; step-up `firewall_pin_approve` for that set |
| `GET /api/firewall/changes?status=&upstream=&limit=`, `GET /api/firewall/changes/{id}` | `{"changes": [{"id", "upstream", "upstreamId", "kind", "name", "change": "added\|removed\|modified\|server_changed", "severity", "risk", "status": "open\|approved\|rejected\|auto_resolved", "detectedBy", "detectedAt", "decidedBy", "decidedAt", "oldHash", "newHash"}]}`, `{"change": {... + "diff", "screen", "classifier"}}` |
| `GET /api/firewall/shadow` | `{"servers": [{"name", "transport": "http\|stdio", "host", "command", "devices"}], "source": "device_reports\|none"}` |

The `/api/firewall` routes are served under `/api`, not `/api/v1`, and are in
the OpenAPI document under an `/api` server. Their refusals are the v1
documents; the 15 codes added with them are `member_requests_off` (`403`),
`upstream_not_found`, `change_not_found`, `definition_not_found` (`404`),
`upstream_exists`, `upstream_not_active`, `upstream_not_pending`,
`upstream_not_quarantined`, `definition_not_decidable`, `deploy_running` (`409`),
`env_name_invalid`, `federation_refused`, `tool_list_too_large`,
`upstream_source_invalid` (`422`) and `hosting_unavailable` (`503`). They take
no exit status of their own: `member_requests_off` ends with 10, the rest with
1. The slugs `local`, `oauth`, `mcp`, `new`, `changes` and `shadow` are
reserved. The routes answer a browser session or CLI login of an
administrator only; an agent credential gets `403`. Source: the gateway's
`lib/api/contract/firewall.ts` and `lib/mcp-firewall/admin/schemas.ts` at
78722ba.

A remote server is reached at `{gateway}/api/fw/{slug}/mcp` with the caller's
own Bearer credential; the gateway holds the server's credentials, or, for a
server a person connects their own account to, answers a call made before that
with `-32042` (see MCP sessions and URL elicitation). A refusal reason `tool_definition_changed` exits 43,
`upstream_quarantined` and `registry_server_deleted` exit 44, and
`denied_by_policy`, `tool_not_pinned` and the other reasons in the exit-code
table exit 10.

With `fastReads` the shim decides a call itself when the tool is pinned with
the hash the snapshot lists, is classified `read` and no `deny` glob matches;
the call id starts with `fast-`, the result is screened on the machine and
only digests are audited. Writes, and any call made with a missing, stale or
unverifiable snapshot, are decided by the gateway.

Pages the CLI opens (no API call): `/firewall/changes/{id}` and
`/api/fw/oauth/start?upstream={slug}`.

The offline file `~/.config/zuano/firewall.yaml` is the `firewall:` and `dlp:`
sections of the policy document, in the spelling of the gateway's
`lib/mcp-firewall/policy-section.ts`: snake_case keys, closed objects, the same
enums and bounds (embedded as `internal/mcpwrap/schema/firewall-sections.json`;
a test lists the gateway's upstream keys against it, and
`internal/mcpwrap/testdata/policy-sections.yaml` is the gateway's own example).
A section written for an organisation therefore loads offline. Offline it
enforces `on_definition_change` (`block` or `warn`; `auto` is refused),
`new_tools` (`hidden`, or `auto_read_only` to pin a tool classified read at
once), `tools.allow`, `tools.deny` and `tools.classify` (globs as the gateway
reads them: `*` any run, `?` one character), `approvals.people_require_approval`
(there is no second person offline, so such a call is refused) and the named
`dlp` profile (a custom regex or dictionary rule, and `secrets`, `pii` and
`financial` through the redaction rules of session upload; an `approval`
action blocks, `external` is refused, and an upstream without a profile gets
the gateway's default: secrets are blocked going out and redacted coming
back). Settings that act on a gateway session (`tags`, `exposure`, `prompts`,
`elicitation`, `sampling`, `roots`, `logging`, `instructions`, `token_exchange`,
`rate`, the timeouts, `resources`, and the organisation-wide keys) are
validated and have no effect without one. The earlier `inbound: withhold|warn`
is not a gateway setting and is refused; a result that tells the model what to
do is always withheld.

Source: MCP firewall plan (routes, settings, decisions, exit codes) and the
gateway's `lib/mcp-firewall/policy-section.ts`. The `/api/firewall/*` wrappers,
the session request fields and the page paths are this client's decisions.

## Evaluations

Bearer auth. Routes are the plan's; where it leaves the body open the shape is
this client's decision, and the gateway should produce the same field names for
statistics as the conformance vectors do (`internal/evals/testdata/conformance`).
Refusals follow the billing contract (402 `plan_required` and `limit_reached`
exit 30, `quota_exceeded` and `spend_cap_reached` exit 31, 429 `rate_limited`
exit 13). An agent principal's spending mutation is refused unless the
organisation allows it.

The config schema is the gateway's `public/schemas/evals/v1.json`, embedded as
`internal/evals/schema/evals-v1.json` and pinned by SHA-256
(`internal/evals/schema/evals-v1.sha256`; `make gen-evals-schema` copies both).
The pinned copy is the one of ab79806, `649ef54419f5c8850fdd8096789417a13a8eba9b793b548e86c002a3547757a2`,
which adds the `refusal_classifier` assertion (the gateway's classifier
without a phrase list; `refusal` keeps the phrase list). The assertion vectors
in `conformance/assertions.json` are the gateway's own and already include it.

| Request | Carries / answers |
|---|---|
| `GET /api/evals/settings` | `{"agents_may_run": bool}`; read before `run` and `optimize` when `ZUANO_AGENT` is set |
| `GET /api/evals/suites?target=skill:slug` | `{"suites": [{"id", "slug"}]}` |
| `POST /api/evals/runs` | `{"suiteId", "cells"?: [{"provider", "model"}], "repeats"?, "cache", "trigger": "manual\|ci", "ci"?: {"provider", "repo", "sha", "ref", "pr"}}`; `202` `{"runId", "estimate": {"units", "cost_nano"}}` |
| `GET /api/evals/runs/{id}` | `{"run": {"id", "status": "queued\|running\|succeeded\|failed\|cancelled", "error"?, "url"?, "summary": {"cells": [CELL]}, "totals": {"units", "cached", "cost_nano"}, "gate_result": {"passed", "failures": [{"code": "run_failed\|regression\|threshold\|inconclusive", "message", "exit"?}]}}}` |
| `GET /api/evals/runs/{id}/compare?baseline=<run\|ref>` | `{"comparison": [COMPARISON]}` |
| `GET/PUT /api/evals/baselines/{suite}/{ref}` | `PUT {"runId"}`; `GET` `{"baseline": {"ref", "run_id", "set_by", "set_at"}}`; moving a protected ref needs an administrator |
| `POST /api/evals/datasets` | `{"name", "sensitivity"}`; `201` `{"dataset": {"id"}}` |
| `GET /api/evals/datasets/{id}/versions` | `{"versions": [{"seq"}]}` |
| `POST /api/evals/datasets/{id}/versions` | `{"cases": [CASE]}`; `201` `{"version": {"seq", "case_count"}}` |
| `GET /api/evals/datasets/{id}/versions/{seq}/cases` | `{"cases": [CASE]}` |
| `POST /api/evals/optimize` | `{"suiteId", "slot", "candidates", "repeats", "overfitThreshold", "useTestSplit", "models"?}`; `202` `{"optimizeId", "estimate": {"units"}}` |
| `GET /api/evals/optimize/{id}` | `{"optimize": {"id", "status", "error"?, "result": {"winner", "base": {"train", "validation"}, "candidates": [{"id", "train", "validation", "test"?, "has_test"?, "overfit", "leakage", "diff"}]}}}` |
| `POST /api/evals/optimize/{id}/apply` | `{"candidate", "sink"?}` |
| `GET /api/evals/review-queues?suite=` | `{"queues": [{"id", "name", "status", "open_items"}]}` |
| `GET /api/evals/leaderboards/{suite}?split=&tag=` | `{"entries": [{"entry_key", "metric", "value", "ci_low"?, "ci_high"?, "rating"?, "n", "cost_per_pass_nano"?}]}` |

```json
CASE = {"kind", "key"?, "name", "input", "should_trigger"?, "expected_choice"?, "fixtures"?, "expected"?: {"assertions", "rubric", "reference"},
        "split"?, "tags"?, "weight"?}                    // the zuano.evals/v2 line format
CELL = {"cell", "split", "n", "errors", "mean", "stddev", "pass_rate", "pass_low", "pass_high", "pass_at_k", "pass_pow_k",
        "flaky"?, "trigger"?: {"precision", "recall", "f1", "tp", "fp", "fn", "tn"}, "input_tokens", "output_tokens", "cost_nano", "mean_latency_ms"}
COMPARISON = {"a", "b", "split", "pairs", "mean_delta", "ci_low", "ci_high", "p_value", "adjusted_p", "wins", "losses", "ties",
              "mcnemar_p", "only_a", "only_b", "significant", "regression", "inconclusive", "need_pairs"}
```

Pages the CLI opens (no API call): `/evals/review/{queue id}`. The gateway
removes the `/api/marketplace/skills/{id}/evals` routes and the skill eval
tables; the CLI no longer calls them.

## Triggers

Bearer auth. The routes and the fields of a trigger type are the plan's; the
wrappers and the way a list is filtered are this client's decisions. Lists
take comma-separated values (`userIds=a,b`). A held write (an agent creating a
trigger that sends data out) answers `202` with the held-call document (exit 12).

| Request | Carries / answers |
|---|---|
| `GET /api/v1/trigger-types?service=&kind=&q=` | `{"types": [TYPE], "catalogVersion"}` |
| `GET /api/v1/trigger-types/{slug}` | `{"type": TYPE}` |
| `POST /api/v1/triggers` | `{"type", "config", "connectedAccountId"?, "userId"?, "binding": {"kind": "automation", "automationId"} \| {"kind": "subscription", "url", "description"?} \| {"kind": "agent_run", "prompt", "agentResourceId"?} \| {"kind": "deliver"}}`; `201` `{"triggerId", "registration": {"status": "active\|failed\|manual\|expired", "method", "manualSteps"?: [text]}}`; `409` `scope_missing` before anything is created |
| `GET /api/v1/triggers?userIds=&connectedAccountIds=&types=&authConfigIds=&triggerIds=&showDisabled=&cursor=` | `{"items": [{"id", "type", "enabled", "connectedAccountId", "binding": {"kind"}, "registration": {"status"}}], "next_cursor"}`; `next_cursor` is null on the last page |
| `DELETE /api/v1/triggers/{id}`, `POST /api/v1/triggers/{id}/retry-registration` | `200`; retry answers `{"registration": {"status", "manualSteps"?}}` |
| `GET /api/v1/triggers/stream?trigger_id=&type=&connected_account_id=&service=&user_id=` | `text/event-stream`; each message has `id: <event id>`, `event: <type>` and `data:` an envelope; `:` lines are heartbeats; `Last-Event-ID` resumes from the last 24 hours; `401` for a session without an API key, `429` `rate_limited` with `Retry-After` over 3 streams per key |

```json
TYPE = {"slug", "service", "title", "description", "kind": "webhook|poll", "latency": "realtime|polling", "pollIntervalSec"?,
        "config": JSON_SCHEMA, "output": JSON_SCHEMA, "sample", "requiresEndpointSetup", "perRecipientAuthorization", "minRole",
        "registration": {"method": "api|app_events|watch|poll|manual"}}
ENVELOPE = {"id", "type", "version": 1, "timestamp", "metadata": {"trigger_id", "trigger_type", "connected_account_id",
            "auth_config_id", "user_id", "org_id", "project_id", "trace_id"}, "data"}
```

Forwarded events are signed as Standard Webhooks: HMAC-SHA256 over
`{webhook-id}.{webhook-timestamp}.{raw body}` with the key in `whsec_<base64>`,
header `webhook-signature: v1,<base64>`, a 300 second tolerance. Tool inputs for
`zuano generate` come from `GET /api/integrations` (each tool's `inputSchema`).

## Builder: auth configs, accounts, links and sessions

Bearer auth, all under `/api/v1`. The plan names the routes and the objects;
the request and response wrappers (`items` and `nextCursor` for lists, the
singular object name for one) and the flag-to-field mapping are this client's
decisions. A refusal is `{"error": CODE, "message"}`. The builder refusal codes
are `auth_config_required`, `auth_config_invalid`, `auth_config_disabled`,
`account_config_mismatch`, `policy_widening`, `request_state_invalid`,
`idempotency_key_reused`, `idempotency_in_progress`, `refresh_requires_custom_app`,
`callback_not_allowed`, `zdr_conflict`, `config_conflict` and
`approval_unavailable`; the CLI maps them by HTTP class and adds no exit
status: 400, 409 and 422 exit 1, 403 exits 10, 402 exits 30 or 31, 429 exits 13,
and a held write (`202`) exits 12.

| Request | Carries / answers |
|---|---|
| `GET /auth-configs?service=&search=&projectId=&showDisabled=&limit=&cursor=` | `{"items": [AUTH_CONFIG], "nextCursor"?}` |
| `POST /auth-configs` | `{"service", "name", "type", "scheme", "scopes"?, "credentialSource"?, "redirectHost"?, "projectId"?, "shareWithProjects"?, "isDefault"?, "secrets"?: {field: value}}`; `201` `{"authConfig"}` |
| `GET /auth-configs/{id}`, `PATCH /auth-configs/{id}` | `{"authConfig"}`; PATCH takes `name`, `scopes`, `redirectHost`, `shareWithProjects`, `isDefault` |
| `POST /auth-configs/{id}:enable`, `POST /auth-configs/{id}:disable` | `{}` or `{"suspendAccounts": true}`; `DELETE /auth-configs/{id}` |
| `PUT /auth-configs/{id}/secrets`, `POST /auth-configs/{id}/secrets:rotate` | `{"fields": {name: value}, "graceSeconds"?}` |
| `GET /services/{service}/auth-config-fields?scheme=&requiredOnly=` | `{"scheme", "fields": [{"key", "label", "required", "secret", "kind"}], "scopes": {"available", "default", "required"}, "redirectUri", "managedAvailable"}` |
| `GET /connected-accounts?userId=&service=&authConfigId=&status=&alias=&cursor=` | `{"items": [ACCOUNT], "nextCursor"?}` |
| `GET\|PATCH\|DELETE /connected-accounts/{id}` | `{"account"}`; PATCH takes `alias`, `isPrimary` |
| `PATCH /connected-accounts/{id}/credentials` | `{"credentials": {name: value\|null}}` |
| `POST /connected-accounts:import` | `{"userId", "service", "authConfigId", "alias"?, "credentials"}`; `201` `{"account"}` |
| `POST /connected-accounts:importBatch` | `{"rows": [import body]}`, at most 1000; `202` `{"jobId"}` |
| `POST /connect-links`, `GET /connect-links/{id}` | `{"userId", "service", "authConfigId"?, "alias"?, "callbackUrl"?, "scopes"?, "expiresIn"? (seconds)}` answers `{"id", "url", "expiresAt"}`; `GET` answers `{"status", "connectedAccountId"?, "error"?}` |
| `POST /sessions`, `GET /sessions?userId=&limit=&cursor=` | the session policy plus `userId` (`toolkits`, `tools`, `risk`, `authConfigs`, `connectedAccounts`, `multiAccount`, `identity`, `preset`, `preload`, `sandbox`, `memory`, `ttl`, `metadata` or `configId`); `201` `{"session": SESSION}`; the list answers `{"items": [SESSION], "nextCursor"?}` |
| `GET\|PATCH\|DELETE /sessions/{id}` | `{"session"}`; PATCH carries the changed blocks and `expectedConfigVersion`; a stale version is `409` `config_conflict` |
| `GET /sessions/{id}/config-history`, `GET /sessions/{id}/toolkits` | `{"items": [{"version", "at", "by", "summary"}]}`; `{"items": [{"service", "connected", "accounts"}]}` |
| `POST /sessions/{id}/tokens`, `DELETE /sessions/{id}/tokens/{tokenId}` | `{"expiresIn"? (seconds)}` answers `{"token", "tokenId", "expiresAt", "mcp": {"url"}}`, the token shown once |
| `GET\|POST /session-configs`, `GET\|PATCH\|DELETE /session-configs/{id}` | `{"name", "policy"}` (PATCH also `propagate`); answers `{"id", "version"}`; lists `{"items": [{"id", "name", "version"}]}` |

```json
AUTH_CONFIG = {"id", "projectId"?, "service", "name", "type", "scheme", "credentialSource", "scopes", "redirectHost",
               "shareWithProjects", "isDefault", "enabled", "secretFields": [{"key", "set", "updatedAt", "hint"?}]}
ACCOUNT = {"id", "service", "alias"?, "status", "ownerKind", "userId"?, "authConfigId", "displayName"?, "isPrimary"}
SESSION = {"id", "userId", "identity", "configVersion", "createdAt", "lastUsedAt", "mcp": {"url"}}
```

Secret values are never in a response: `secretFields` carries only whether
each is set. Ids are `ac_`, `ca_`, `lnk_`, `ses_` and `scf_` followed by the
identifier; the CLI refuses an argument with another prefix before sending it.

## Recipes

Bearer auth, under `/api/v1`, as the gateway's OpenAPI document describes them.
The gateway's signed Gmail recipe (`contract-fixtures/recipes/gmail-send-email.json`)
is the shape the CLI verifies.

| Request | Carries / answers |
|---|---|
| `GET /recipes?service=&q=&source=&status=&cursor=&limit=` | `{"items": [SUMMARY], "nextCursor"?}`; no other query parameter is accepted |
| `GET /recipes/{id}?version=` | `{"recipe": RECIPE}`; by id only |
| `GET /recipes/{id}/versions` | `{"versions": [{"version", "title", "contentHash", "createdAt"}]}` |
| `GET /org/recipe-settings`, `PUT /org/recipe-settings` | `{"serveRecipes": "all\|org_only\|off"}`; PUT takes that one field |
| `GET /recipes/keys` | public, `Cache-Control: public, max-age=300`: `{"keys": [{"keyId", "alg": "ed25519", "publicKey": base64}]}` |
| `GET /recipes/{id}/diff?from=&to=&against=version\|platform` | `{"diff": {"recipeId", "against", "from", "to", "changed", "title", "useCase", "difficulty": null or {"from", "to"}, "primaryTools": {"added", "removed"}, "relatedTools", "steps": [{"order", "change": "added\|removed\|changed", "before", "after"}], "pitfalls": {"added", "removed"}}}`; `against=platform` takes no `from` or `to` |
| `POST /recipes/{id}:promote` | `{"version"?}`; `201` `{"skill": {"id", "slug", "url"}, "versionId", "semver", "casesCopied", "casesSkipped"?}`. Browser session only: with another credential the gateway answers `403` `browser_session_required`, which `recipes promote` reports as needing the dashboard (exit 10) and does not retry |

```json
SUMMARY = {"id", "slug", "title", "useCase", "services", "source", "status", "version", "stepCount", "pitfallCount", "updatedAt"}
RECIPE = {"id", "slug", "version", "currentVersion", "latestVersion", "services", "source": "platform|mined|org", "overrides", "status",
          "contentHash": hex sha256, "signature": {"keyId", "signature": base64, "scope": "platform|org", "orgId": string|null} | null,
          "editable", "title", "useCase", "difficulty": {"level", "reason"}, "primaryTools", "relatedTools",
          "steps": [{"order", "kind", "condition"?, "fallbackFor"?, "tool", "instruction"}],
          "pitfalls": [{"tool", "errorCodes"?, "text", "fix"}], "createdAt", "updatedAt"}
```

`contentHash` is the hex SHA-256 of the canonical JSON (keys in UTF-16 order, no
whitespace) of `{title, useCase, difficulty, primaryTools, relatedTools, steps,
pitfalls}` as served. The signature is Ed25519, base64, over the canonical JSON
of `{contentHash, orgId, recipeId, scope, version}`: the recipe's `id` and
`version`, the hash, and the signature's `scope` and `orgId` (null for a platform
recipe). The key is the one in the published set with the signature's `keyId`.
A step or pitfall field the CLI does not know stays in the hash, so a recipe
that carries one verifies only if the gateway signed it.

## Catalog and custom connectors

Bearer auth. The routes are the plan's; the wrappers and the draft fields are
this client's decisions. The refusal codes `spec_invalid`, `spec_unsupported`,
`connector_slug_taken`, `connector_version_conflict`, `quality_gate_failed`,
`agent_not_allowed` and `meta_executor_blocked` are in the exit-code table.

| Request | Carries / answers |
|---|---|
| `GET /api/v1/catalog/browse?q=&source=&cursor=` | `{"cards": [CARD], "total", "next_cursor", "facets"}`; `source` is `native`, `custom`, `composio`, `pipedream`, `zapier`, `arcade` or `registry` |
| `GET /api/v1/catalog/services/{key}` | `{"service": CARD}`; `CARD` is `{"key", "name", "category"?, "summary"?, "sources": [{"source", "label", "ref", "state": "installed\|available", "action", "toolCount", "riskCounts", "setupUrl"}], "preferred": source\|null, "showAll"}` |
| `GET /api/v1/catalog/federated`, `GET /api/v1/catalog/federated/{id}` | `{"catalogs": [CATALOG]}`; `{"catalog": CATALOG}`; `CATALOG` is `{"id", "vendor", "credential_mode", "status", "settings", "last_verified_at", "error_code", "shared_note", "cost_note", "apps": [{"vendor_app", "upstream_id", "enabled", "canonical_service"}]}` |
| `POST /api/v1/catalog/federated` | `{"vendor": "composio\|pipedream\|zapier\|arcade", "credentials": {...}, "credential_mode": "shared\|per_user"}`; `201` `{"catalog"}`; the credential is write-only |
| `POST /api/v1/catalog/federated/{id}/apps` | `{"apps": [{"vendor_app"}]}`; `{"apps": [{"vendor_app", "status", "upstream_id", "code", "message"}]}`, `422` when no app could be enabled |
| `GET /api/v1/catalog/federated/{id}/review` | `{"counts": {"total", "needs_review", "pending", "pinned", ...}, "items", "next_cursor"}` |
| `GET /api/v1/catalog/registry?q=&source=&cursor=` | `{"servers": [{"source_id", "name", "version", "status", "title", "description", "remotes", "installable_remotes", "packages": [{"registry_type", "identifier", "version"}]}], "next_cursor"}`; `remotes` is a count |
| `POST /api/v1/catalog/registry/install` | `{"source_id", "name", "version"?, "via": "remote\|package"}`; `201` `{"kind", "version", "upstream_id", "slug", "job_id"}`, or `200` `{"kind": "wrap", "reason", "wrap": {"command", "args", "version", "note"}}` when the gateway cannot run it |
| `POST /api/v1/connectors/import` | `{"url"}` or `{"text"}` (and `"endpoint"` for GraphQL); answers `{"format", "title", "spec_hash", "servers", "auth", "operations": [{"selector", "tool", "method", "path", "summary", "risk", "reasons", "read_candidate", "flagged", "suggested"}], "warnings"}` |
| `POST /api/v1/connectors/drafts` | `{"source": {"url"\|"text", "endpoint"?}, "slug", "selection": [selector], "riskOverrides"?: {tool: {"risk", "reason"}}, "name"?, "category"?, "baseUrl"?, "docsUrl"?}`; `201` `{"slug", "service", "version", "summary": {"tools", "risk", "auth", "credentialFields"}, "warnings"}` |
| `GET /api/v1/connectors/drafts/{slug}/preview` | `{"version", "requests"}`; `422` `quality_gate_failed` (exit 63) when the newest version fails the checks |
| `POST /api/v1/connectors/drafts/{slug}/publish` | `{"version"?}`; answers `{"slug", "service", "version", "previous", "tools", "risk", "diff"}` |
| `GET /api/v1/connectors/drafts?cursor=` | `{"connectors": [{"slug", "service", "status", "current_version", "spec": {"kind", "url"}, "watch", "created_at", "updated_at"}], "next_cursor"}` |
| `GET /api/v1/connectors/drafts/{slug}` | `{"connector", "latest": {"version", "state", "selection", "risk_overrides", "warnings", "published_by", "published_at"}}` |
| `GET /api/v1/connectors/drafts/{slug}/versions` | `{"current_version", "versions": [VERSION]}` |
| `PUT /api/v1/connectors/drafts/{slug}/status` | `{"enabled": false}`; answers `{"connector"}` |

| `GET /api/v1/connectors/drafts/{slug}/export?version=` | `{"connector", "version", "definition", "redacted": [{"path", "reason"}]}`; secrets are never in `definition` |

Pages the CLI opens (no API call): `/workflows/{id}` (turn on, pre-approve),
`/approvals/{id}` for a held step.

```json
INSTALLATION = {"id": "wfi_...", "name", "status": "draft|enabled|paused|disabled", "paused_reason": null|text,
                "resource_id": null|text, "version": null|text, "custom_manifest_id": null|text,
                "mcp_tool_name": null|text, "consecutive_failures", "failure_threshold", "last_run_at": null|time}
TEMPLATE = {"resource_id", "slug", "name", "summary", "category", "version", "versions": [v], "services": [slug],
            "required_connectors": [{"service", "purpose", "optional"}], "max_risk", "missing_connections"?: [slug]}
RUN = {"id": "wfr_...", "installation_id", "status": "queued|running|held|succeeded|failed|cancelled|dead|skipped",
       "mode", "outcome", "output"?, "error_code"?, "error"?, "finished_at": null|time}
STEP = {"path", "seq", "step_id", "kind", "status": "running|succeeded|failed|held|denied|expired|skipped",
        "attempt", "approval_id": null|text, "error_code", "error"}
ANALYSIS = {"maxRisk", "permissions": [{"service", "tool", "risk"}], "preapprovableSteps": [step id],
            "requiredFeatures": [key]}
```

A step in `held` waits for the approval at `/approvals/{approval_id}`. A `failed`
or `dead` run with a `denied` or `expired` step exits 10 or 11.

Trigger bindings that reach a workflow are `{"kind": "workflow_signal", "workflow", "signal",
"correlate", "data"?}`; a workflow that starts from an event declares it in its manifest.

Source: the gateway's `/api/v1/workflows` routes and `docs/reference/` on the
integration branch.

## Private networks

`zuano networks` uses the administrator routes; mutations by an agent session
are refused locally with exit 10, and a held write exits 12. A network is named
by `name`, `slug` or `id`; the CLI lists networks and picks the id.

| Request | Carries / answers |
|---|---|
| `GET /api/admin/networks` | `{"networks": [{"network": {"id", "slug", "name", "status", "dataClass", "settings", ...}, "agents": {"total", "online", "pending"}, "bindings", "health": "online\|degraded\|offline\|disabled", "lastSeenAt"}], "entitled"}` |
| `POST /api/admin/networks` | `{"name", "description"?, "dataClass"?}`; `201` `{"network": {...}}`; `402 plan_required` without the add-on |
| `GET /api/admin/networks/{id}` | the same entry as the list |
| `DELETE /api/admin/networks/{id}` | `{"deleted": true}`; needs a passkey confirmation |
| `POST /api/admin/networks/{id}/enrollment-tokens` | `{"uses"?, "ttlSeconds"? (60 to 86400), "requireApproval"?}`; `201` `{"id", "token": "nxt_...", "maxUses", "requireApproval", "expiresAt", "install": {"linux", "debian", "docker"?, "kubernetes"?}}`. The token is returned once and is not an MCP tool |
| `GET /api/admin/networks/{id}/agents` | `{"agents": [{"id", "name", "status": "pending\|active\|revoked", "connected", "version", "os", "arch", "lastSeenAt", "enrolledAt", "keyNotAfter", ...}], "live"}`; `live` false means the connection state is the last stored one |
| `POST /api/admin/networks/{id}/agents/{agent}/approve`, `/rotate`, `/revoke` | `{"reason"?}`; `200` `{"ok": true}`. The CLI turns an agent's name into its id first |
| `GET /api/admin/networks/{id}/allowlist` | `{"drift", "targets": [{"name", "kind", "agents", "methods", "pathGlobs", "mcpTools", "bindings", "drift"}], "unserved": [name]}` |
| `GET /api/admin/networks/{id}/bindings` | `{"bindings": [{"id", "kind": "connector\|mcp_server", "service", "target", "credentialsMode", ...}]}` |
| `POST /api/admin/networks/{id}/bindings` | `{"kind", "service", "target", "credentialsMode"?: "agent\|gateway"}`; `201`. Built-in services are refused with `binding_not_supported` |
| `DELETE /api/admin/networks/{id}/bindings/{binding}` | `{"deleted": true}`; the CLI finds the binding's id in the list by kind, service and target |
| `GET /api/admin/networks/{id}/events?before=&limit=` | `{"events": [{"id", "agentId", "type", "details", "ts"}], "next"}`, newest first |
| `GET /api/admin/networks/{id}/enrollment-tokens` | `{"tokens": [{"id", "createdAt", "expiresAt", "maxUses", "usesLeft", "requireApproval"}]}`: the tokens that can still be used, never a secret |
| `GET /api/admin/networks/{id}/logs?agent=&target=&outcome=&since=&before=&limit=` | `{"logs": [{"id", "ts", "agent", "agent_id", "level", "event", "target", "method", "path", "status", "outcome", "code", "duration_ms", "audit_ref", "message"}], "next"}`, newest first; `since` and `before` are UTC timestamps, `limit` 1 to 200 (default 50); `next` is the `before` of the following page, or null |
| `POST /api/admin/networks/{id}/test` | `{}`; `200` `{"results": [{"agent", "agent_id", "ok", "rtt_ms", "error"?}], "via": "broker"}`. The time is the gateway-to-broker round trip. An empty list means no agent is online (exit 34); `409` `network_disabled`; `503` `broker_unavailable` when the broker did not answer in time |

`PATCH /api/admin/networks/{id}` (rename, settings, enable and disable) and
`DELETE /api/admin/networks/{id}/enrollment-tokens/{token}` have no command: the
first needs a passkey confirmation of the exact change, and revoking a token is
not built yet. The contract test fails for any other network operation the
document gains without a command.

A call whose body or MCP result carries `reason` `network_offline` or
`egress_unavailable` exits 34.

Source: private networking plan (8.2 routes, 8.3 commands, 6.5 errors). The
response wrappers, the token and binding request fields and the bindings
`DELETE` query are this client's decisions.

## Agent-to-agent

Bearer auth. The plan names the registry, chain, graph and explain routes; it
does not name a route that sends a message (the A2A proxy endpoint needs the
organisation slug), so `a2a call` uses the one below, which is this client's
decision. A refusal is `{"error": REASON, "message"}` or a task with `reason`;
the reasons that have exit statuses are in the exit-code table (50 to 53, 10, 11,
33). A held call answers `202` with the held-call document (exit 12).

| Request | Carries / answers |
|---|---|
| `GET /api/a2a/agents?kind=&external=1` | `{"agents": [{"id", "slug", "name", "kind": "hosted\|org_service\|external", "status", "card_state", "signature", "pending_changes", "exposure", "skills": [{"id", "risk", "classification_source", "description"}], "on_card_change", "endpoint", "residency", "dlp_categories"}]}` |
| `GET /api/a2a/agents/{slug}`, `GET /api/a2a/agents/{slug}/changes` | `{"agent": {...}}`; `{"changes": [{"id", "severity", "status", "at", "summary"}]}` |
| `POST /api/a2a/agents` | `{"kind": "external\|org_service", "cardUrl", "auth": "none\|stored\|per_user"}`; `201` `{"agent": {"slug"}, "review_url"}` (a path or an address on the gateway) |
| `GET /api/a2a/agents/{slug}/card?version=pinned\|live` | `{"card": {...}}` |
| `POST /api/a2a/agents/{slug}/messages` | `{"skill", "message", "context_id"?, "wait_seconds"?, "files"?: [{"param", "file_id"}]}`; answers `{"task": TASK}`; with `Accept: text/event-stream` a stream of `data: {"task": TASK, "final": bool}` events |
| `GET /api/a2a/chains?origin=me&status=&agent=` | `{"chains": [CHAIN]}` |
| `GET /api/a2a/chains/{id}` | `{"chain": CHAIN}` |
| `POST /api/a2a/chains/{id}/kill` | `{"reason"}`; `200`. Allowed for the origin, an administrator and an agent on its own chain |
| `GET /api/a2a/graph?from=&to=&window=30d` | `{"nodes": [{"id", "name", "kind", "external"}], "edges": [{"from", "to", "allowed", "rule", "calls", "refusals", "approvals", "spend_eur"}]}` |
| `GET /api/a2a/explain?from=&to=&skill=` | `{"decision": {"result": "allow\|deny\|approval", "reasons", "approvals", "ceilings", "edge": {"id", "file", "line"}}}` |

```json
TASK = {"id", "context_id"?, "state": "WORKING|INPUT_REQUIRED|AUTH_REQUIRED|COMPLETED|FAILED|CANCELED|REJECTED",
        "reason"?, "message"?, "artifacts"?: [{"name", "parts": [{"text"} | {"file_id", "name"}]}],
        "approval"?: {"approval_id", "approval_url", "effect": {"service", "tool", "risk"}}, "connect_url"?}
CHAIN = {"id", "status", "origin", "depth", "started_at", "audit": {"verified"},
         "budget": {"limits": {"tokens", "cost_eur", "tool_calls"}, "used": {...}},
         "hops": [{"id", "parent", "depth", "caller", "callee", "skill", "external", "state", "duration_ms",
                   "tokens", "cost_eur", "dlp_findings", "injection_flags",
                   "effects": [{"service", "tool", "risk", "approval_id", "outcome"}]}]}
```

Pages the CLI opens (no API call): `/agents/a2a/{slug}`. Text from cards and
agents is printed with control, bidirectional and zero-width characters
removed.

## Connector agent

`zuano-connector` speaks to the gateway's agent-facing routes and to the
broker. The plan leaves the byte-level choices below to the protocol document;
these are the ones this client implements, so the gateway and broker must
match them.

Gateway routes (the agent authenticates with a 60-second Ed25519 JWT it signs
itself: header `{alg: EdDSA, kid}`, claims `iss` agent id, `aud` the address
called, `net`, `iat`, `exp`, `jti`):

| Request | Carries / answers |
|---|---|
| `POST /api/networks/enroll` | `{token, sign_pub, enc_pub, name, version, os, arch, proto: [1], proof}` (keys are base64; `proof` is Ed25519 over `SHA-256("ctun.v1 enroll" ‖ the request without proof ‖ SHA-256(token))`); answers `{agent_id, network_id, org_id, org_slug, broker_url, gateway_jwks, gateway_kids, key_not_after}` |
| `GET /api/networks/agents/rotate/challenge` | bearer JWT; answers `{nonce}` |
| `POST /api/networks/agents/rotate` | bearer JWT; `{agent_id, new_sign_pub, new_enc_pub, nonce, old_kid, signature}`; the signature is the old key's over `SHA-256("ctun.v1 rotate" ‖ nonce ‖ new_sign_pub ‖ new_enc_pub)`; answers `{key_not_after}` |
| `GET /.well-known/<brand>/ctun-gateway-keys` | a JWK set of `OKP`/`Ed25519` keys with `kid` |
| `GET /api/networks/agents/config-hints` | bearer JWT; answers `{targets: [name]}` |

The release host serves `<update.url>/connector/<channel>/manifest.json` and
`manifest.json.sig` (base64 Ed25519 over the manifest bytes): `{version,
published_at, min_proto, artifacts: [{os, arch, url, sha256, size}]}` pointing at
bare binaries.

Broker connection: `GET <broker>/v1/agent/connect` upgraded to WebSocket with
subprotocol `ctun.v1`, `Authorization: Bearer <JWT>` (`aud` is the broker's
origin) and `X-Agent-Id`. A refusal is an HTTP status with `{"error": CODE}`, or
a close frame whose text is CODE: `agent_revoked`, `agent_unknown`, `key_expired`
(the agent exits 3), `version_unsupported` (retried hourly), `network_disabled`
(every 10 minutes).

Frames are binary messages: `ver u8 | type u8 | flags u8 | reserved u8 |
stream_id u32 | length u32 | payload`, big-endian, length at most 262144. Types:
HELLO 1, HELLO_ACK 2, OPEN 3, DATA 4, END 5, CANCEL 6, ERROR 7, STATUS 8, DRAIN 9,
WINDOW 10. Stream 0 carries HELLO, HELLO_ACK, STATUS and DRAIN.

* `HELLO` (JSON): `{agent_id, network_id, name, proto, version, os, arch,
  allowlist: {hash, targets: [{name, kind, methods?, path_globs?, mcp_tools?}]},
  max_concurrency}`. `HELLO_ACK`: `{server_time (ms or RFC 3339), min_version,
  heartbeat_s, drain, auto_update: off|patch|minor}`.
* `OPEN` (JSON): `{routing, keys, gateway_kid, sealed_header, header_sig}` where
  `routing` is `{request_id, target, kind, deadline_ms}` and `keys` is a list of
  `{kid, enc, ct}`: the content key wrapped with HPKE (base mode, DHKEM X25519
  and HKDF-SHA256, AES-256-GCM, `info` `"ctun.v1 request key " + request_id`) to
  each agent key (`kid` is the first 8 bytes of SHA-256 of the signing key, in
  hex). The sealed header is the request header JSON (fields in the plan's 5.4,
  plus `spill {upload_url, file_id, max_bytes, expires_at_ms}` and `file_refs`)
  under AES-256-GCM chunk 0. `header_sig` is Ed25519 by the gateway key over
  `SHA-256("ctun.v1 header" ‖ SHA-256(len-prefixed routing ‖ keys ‖ sealed_header))`.
* Chunks use the STREAM construction: nonce is a 4-byte prefix (the first four
  bytes of `SHA-256(content key ‖ "request")`) and an 8-byte counter, and the
  chunk kind (`H` header, `D` data, `F` final) is the associated data. `DATA`
  frames carry data chunks; `END` carries the final chunk, a JSON trailer
  `{sig}`: Ed25519 over `SHA-256("ctun.v1 end" ‖ the header digest ‖ rolling
  digest)`, where the rolling digest starts at `SHA-256("ctun.v1 stream")` and
  chains `SHA-256(previous ‖ chunk)` over the data chunks. A stream cut short, reordered or altered fails.
* Responses start with a `DATA` frame flagged `0x01`: the encapsulated key (32
  bytes, HPKE to `resp_pub`, `info` `"ctun.v1 response " + request_id`) followed
  by the sealed response header `{request_id, status, headers, spilled?}`. The
  response content key is the HPKE exporter `"ctun.v1 response key"` (32 bytes,
  stream label `response`). `END` carries the final chunk, a trailer
  `{agent_kid, sig, upstream_ms, agent_ms, bytes}`; `sig` is the agent's Ed25519
  over `SHA-256("ctun.v1 response" ‖ request_id ‖ encapsulated key ‖ sealed
  header ‖ rolling digest)`.
* `WINDOW` (JSON `{credit_bytes}`) grants credit for DATA frames of a stream;
  the initial window is 1 MiB each way, and the agent returns credit as it
  consumes request chunks.
* `ERROR` (JSON): `{code, retryable, dispatched, request_id?, message?}` with the
  codes of the plan (4.6) plus `agent_busy` (retryable, not dispatched),
  `body_too_large`, `file_fetch_failed`, `file_ref_unsupported` and
  `spill_unavailable`.
* `STATUS` every 60 seconds and on change: `{in_flight, paused, config_hash,
  uptime_s, last_upstream_error?, version, allowlist, list_changed?: [target],
  spill_unavailable?, policy_violations, logs?: [log lines]}`.
* A `DRAIN` from the broker makes the agent reconnect after 0 to 5 seconds. On
  shutdown the agent sends `DRAIN`, finishes running exchanges within
  `shutdown_grace` and answers the rest with `agent_shutdown`.

## MCP firewall

Bearer auth. The session and snapshot documents are signed (`X-Content-Signature`,
`X-Content-Signature-Key-Id`) with the firewall's own key ring, published at
`GET /.well-known/zuano-policy-keys` as `{"keys": [{"kid", "alg": "ed25519",
"publicKey"}]}` (separate from `/.well-known/zuano-signing-keys`). The CLI pins that
ring on first use, apart from the download keys, and `zuano config trust-key
--firewall` reviews a change. Each signed body carries `"purpose"`: `fw-session` for
the session and `fw-snapshot` for the snapshot, and a document whose purpose is not
the one it is used for is refused. A session that does not verify ends the command
before any tool is served (exit 4); a snapshot that does not verify is ignored.

| Request | Carries / answers |
|---|---|
| `POST /api/fw/local/session` | `{"slug"?, "fingerprint", "packageSpec"?, "installId", "agentId"?}`; signed `{"upstream": {"id", "slug"}, "status": "active\|pending\|unknown\|quarantined", "adminUrl"?, "settings": {"onDefinitionChange": "block\|warn", "offline": "deny\|allow_read_pinned", "unknown": "allow\|deny", "denyTools": [glob], "fastReads"?: bool}, "pins": [{"kind": "tool", "name", "hash", "state": "active", "risk": "read\|write\|destructive\|outward", "definition"}]}`. `quarantined` ends the command with exit 44 |
| `POST /api/fw/local/changes` | `{"upstream", "changes": [{"kind": "tool", "name", "change": "added\|modified\|removed", "oldHash"?, "newHash"?, "definition"?}]}`; `200` |
| `POST /api/fw/local/calls` | `{"upstream", "tool", "sessionRef", "arguments"}` (or `"argumentsDigest"` and `"localFindings"` with `--screen local`); answers `{"decision": "allow\|deny\|pending\|redact", "callId"?, "reason"?, "message"?, "approval_id"?, "url"?, "arguments"?}` |
| `POST /api/fw/local/calls/{callId}/result` | `{"error", "content"}` (or `"digest"` and `"localFindings"`); answers `{"decision": "allow\|redact\|withhold", "content"?, "message"?}`. A result the gateway cannot check is withheld |
| `POST /api/fw/local/snapshot` | `{"upstream"}`; signed `{"upstream", "digest", "expiresAt", "tools": [{"name", "hash", "risk"}], "deny": [glob]}`. Asked for only when the session has `fastReads`; the shim reuses it for 60 s or until `expiresAt`, whichever is first |
| `POST /api/fw/local/audit-batch` | `{"upstream", "sessionRef", "entries": [{"event": "call\|result", "callId", "tool", "at", "risk"?, "decision"?, "argumentsDigest"?, "snapshot"?, "findings"?, "severity"?, "digest"?, "error"?}]}`; `200`. Sent every 10 s, at 50 entries and on exit; a failed send is retried with the next batch (at most 5000 entries are kept) |
| `GET /api/fw/local/requirements` | `{"requiredRouting": bool}`; `zuano doctor` fails while an agent has an MCP server that is not routed. `404` means not required |
| `GET /api/firewall/upstreams?status=`, `GET /api/firewall/upstreams/{id\|slug}` | `{"upstreams": [UPSTREAM]}`, `{"upstream": UPSTREAM + {"settings", "endpoints", "connection", "hosting"}}`; UPSTREAM is `{"id", "slug", "name", "source": "url\|repo\|local\|package", "transport", "endpoint", "packageSpec", "status": "pending\|active\|quarantined\|disabled", "authMode", "exposure", "serviceTags", "toolCount", "pendingChanges", "pendingDefinitions", "requestedBy", "approvedBy", "approvedAt", "createdAt"}` |
| `POST /api/firewall/upstreams` | `{"slug", "name", "url"}` or `{"slug", "name", "package"}`, plus `"authMode"?: "none\|stored\|per_user"` and `"tags"?`; `201` `{"upstream", "jobId"?}`, `jobId` for a package build. Step-up `mcp_server_register` |
| `POST /api/firewall/upstream-requests` | as above plus `"reason"`; `201` `{"upstream"}`; `403` `member_requests_off` |
| `POST /api/firewall/upstreams/{id}/approve`, `.../quarantine`, `.../release`, `.../discover` | `{"upstream", "jobId"?}`, `{"upstream"}`, `{"upstream"}` (step-up `firewall_release`), `{"outcome": "checked\|skipped\|failed", "changes"}`; no body |
| `POST /api/firewall/upstreams/{id}/deploy` | `202` `{"jobId"}` |
| `GET\|PUT /api/firewall/upstreams/{id}/env` | `{"names": [text]}`; `PUT` takes `{"env": {NAME: value}}` (at most 30, values 1 to 8192 bytes; an empty object removes them); step-up `credential_write` |
| `GET /api/firewall/upstreams/{id}/definitions?state=&kind=` | `{"definitions": [{"kind", "name", "defHash", "state": "pinned\|pending\|quarantined\|rejected\|removed\|superseded", "risk", "riskSource", "allow", "executor", "needsReview", "definition", "screen", "decidedBy", "decidedAt", "lastSeenAt"}]}`; without `state`, the live ones (pinned, pending, quarantined) |
| `POST /api/firewall/upstreams/{id}/definitions/decide` | `{"items": [{"kind", "name", "defHash", "decision": "approve\|reject"}]}` (1 to 500); `{"approved", "rejected", "skipped"}`; approving needs step-up `firewall_pin_approve` for exactly the approved items |
| `POST /api/firewall/definitions/accept` | `{"upstreamIds": [id], "defHashes": [hash]}` (1 to 500 each, ids rather than slugs); `{"approved", "skipped", "upstreams", "setHash"}`; step-up `firewall_pin_approve` for that set |
| `GET /api/firewall/changes?status=&upstream=&limit=`, `GET /api/firewall/changes/{id}` | `{"changes": [{"id", "upstream", "upstreamId", "kind", "name", "change": "added\|removed\|modified\|server_changed", "severity", "risk", "status": "open\|approved\|rejected\|auto_resolved", "detectedBy", "detectedAt", "decidedBy", "decidedAt", "oldHash", "newHash"}]}`, `{"change": {... + "diff", "screen", "classifier"}}` |
| `GET /api/firewall/shadow` | `{"servers": [{"name", "transport": "http\|stdio", "host", "command", "devices"}], "source": "device_reports\|none"}` |

The `/api/firewall` routes are served under `/api`, not `/api/v1`, and are in
the OpenAPI document under an `/api` server. Their refusals are the v1
documents; the 15 codes added with them are `member_requests_off` (`403`),
`upstream_not_found`, `change_not_found`, `definition_not_found` (`404`),
`upstream_exists`, `upstream_not_active`, `upstream_not_pending`,
`upstream_not_quarantined`, `definition_not_decidable`, `deploy_running` (`409`),
`env_name_invalid`, `federation_refused`, `tool_list_too_large`,
`upstream_source_invalid` (`422`) and `hosting_unavailable` (`503`). They take
no exit status of their own: `member_requests_off` ends with 10, the rest with
1. The slugs `local`, `oauth`, `mcp`, `new`, `changes` and `shadow` are
reserved. The routes answer a browser session or CLI login of an
administrator only; an agent credential gets `403`. Source: the gateway's
`lib/api/contract/firewall.ts` and `lib/mcp-firewall/admin/schemas.ts` at
78722ba.

A remote server is reached at `{gateway}/api/fw/{slug}/mcp` with the caller's
own Bearer credential; the gateway holds the server's credentials, or, for a
server a person connects their own account to, answers a call made before that
with `-32042` (see MCP sessions and URL elicitation). A refusal reason `tool_definition_changed` exits 43,
`upstream_quarantined` and `registry_server_deleted` exit 44, and
`denied_by_policy`, `tool_not_pinned` and the other reasons in the exit-code
table exit 10.

With `fastReads` the shim decides a call itself when the tool is pinned with
the hash the snapshot lists, is classified `read` and no `deny` glob matches;
the call id starts with `fast-`, the result is screened on the machine and
only digests are audited. Writes, and any call made with a missing, stale or
unverifiable snapshot, are decided by the gateway.

Pages the CLI opens (no API call): `/firewall/changes/{id}` and
`/api/fw/oauth/start?upstream={slug}`.

The offline file `~/.config/zuano/firewall.yaml` is the `firewall:` and `dlp:`
sections of the policy document, in the spelling of the gateway's
`lib/mcp-firewall/policy-section.ts`: snake_case keys, closed objects, the same
enums and bounds (embedded as `internal/mcpwrap/schema/firewall-sections.json`;
a test lists the gateway's upstream keys against it, and
`internal/mcpwrap/testdata/policy-sections.yaml` is the gateway's own example).
A section written for an organisation therefore loads offline. Offline it
enforces `on_definition_change` (`block` or `warn`; `auto` is refused),
`new_tools` (`hidden`, or `auto_read_only` to pin a tool classified read at
once), `tools.allow`, `tools.deny` and `tools.classify` (globs as the gateway
reads them: `*` any run, `?` one character), `approvals.people_require_approval`
(there is no second person offline, so such a call is refused) and the named
`dlp` profile (a custom regex or dictionary rule, and `secrets`, `pii` and
`financial` through the redaction rules of session upload; an `approval`
action blocks, `external` is refused, and an upstream without a profile gets
the gateway's default: secrets are blocked going out and redacted coming
back). Settings that act on a gateway session (`tags`, `exposure`, `prompts`,
`elicitation`, `sampling`, `roots`, `logging`, `instructions`, `token_exchange`,
`rate`, the timeouts, `resources`, and the organisation-wide keys) are
validated and have no effect without one. The earlier `inbound: withhold|warn`
is not a gateway setting and is refused; a result that tells the model what to
do is always withheld.

Source: MCP firewall plan (routes, settings, decisions, exit codes) and the
gateway's `lib/mcp-firewall/policy-section.ts`. The `/api/firewall/*` wrappers,
the session request fields and the page paths are this client's decisions.

## Evaluations

Bearer auth. Routes are the plan's; where it leaves the body open the shape is
this client's decision, and the gateway should produce the same field names for
statistics as the conformance vectors do (`internal/evals/testdata/conformance`).
Refusals follow the billing contract (402 `plan_required` and `limit_reached`
exit 30, `quota_exceeded` and `spend_cap_reached` exit 31, 429 `rate_limited`
exit 13). An agent principal's spending mutation is refused unless the
organisation allows it.

The config schema is the gateway's `public/schemas/evals/v1.json`, embedded as
`internal/evals/schema/evals-v1.json` and pinned by SHA-256
(`internal/evals/schema/evals-v1.sha256`; `make gen-evals-schema` copies both).
The pinned copy is the one of ab79806, `649ef54419f5c8850fdd8096789417a13a8eba9b793b548e86c002a3547757a2`,
which adds the `refusal_classifier` assertion (the gateway's classifier
without a phrase list; `refusal` keeps the phrase list). The assertion vectors
in `conformance/assertions.json` are the gateway's own and already include it.

| Request | Carries / answers |
|---|---|
| `GET /api/evals/settings` | `{"agents_may_run": bool}`; read before `run` and `optimize` when `ZUANO_AGENT` is set |
| `GET /api/evals/suites?target=skill:slug` | `{"suites": [{"id", "slug"}]}` |
| `POST /api/evals/runs` | `{"suiteId", "cells"?: [{"provider", "model"}], "repeats"?, "cache", "trigger": "manual\|ci", "ci"?: {"provider", "repo", "sha", "ref", "pr"}}`; `202` `{"runId", "estimate": {"units", "cost_nano"}}` |
| `GET /api/evals/runs/{id}` | `{"run": {"id", "status": "queued\|running\|succeeded\|failed\|cancelled", "error"?, "url"?, "summary": {"cells": [CELL]}, "totals": {"units", "cached", "cost_nano"}, "gate_result": {"passed", "failures": [{"code": "run_failed\|regression\|threshold\|inconclusive", "message", "exit"?}]}}}` |
| `GET /api/evals/runs/{id}/compare?baseline=<run\|ref>` | `{"comparison": [COMPARISON]}` |
| `GET/PUT /api/evals/baselines/{suite}/{ref}` | `PUT {"runId"}`; `GET` `{"baseline": {"ref", "run_id", "set_by", "set_at"}}`; moving a protected ref needs an administrator |
| `POST /api/evals/datasets` | `{"name", "sensitivity"}`; `201` `{"dataset": {"id"}}` |
| `GET /api/evals/datasets/{id}/versions` | `{"versions": [{"seq"}]}` |
| `POST /api/evals/datasets/{id}/versions` | `{"cases": [CASE]}`; `201` `{"version": {"seq", "case_count"}}` |
| `GET /api/evals/datasets/{id}/versions/{seq}/cases` | `{"cases": [CASE]}` |
| `POST /api/evals/optimize` | `{"suiteId", "slot", "candidates", "repeats", "overfitThreshold", "useTestSplit", "models"?}`; `202` `{"optimizeId", "estimate": {"units"}}` |
| `GET /api/evals/optimize/{id}` | `{"optimize": {"id", "status", "error"?, "result": {"winner", "base": {"train", "validation"}, "candidates": [{"id", "train", "validation", "test"?, "has_test"?, "overfit", "leakage", "diff"}]}}}` |
| `POST /api/evals/optimize/{id}/apply` | `{"candidate", "sink"?}` |
| `GET /api/evals/review-queues?suite=` | `{"queues": [{"id", "name", "status", "open_items"}]}` |
| `GET /api/evals/leaderboards/{suite}?split=&tag=` | `{"entries": [{"entry_key", "metric", "value", "ci_low"?, "ci_high"?, "rating"?, "n", "cost_per_pass_nano"?}]}` |

```json
CASE = {"kind", "key"?, "name", "input", "should_trigger"?, "expected_choice"?, "fixtures"?, "expected"?: {"assertions", "rubric", "reference"},
        "split"?, "tags"?, "weight"?}                    // the zuano.evals/v2 line format
CELL = {"cell", "split", "n", "errors", "mean", "stddev", "pass_rate", "pass_low", "pass_high", "pass_at_k", "pass_pow_k",
        "flaky"?, "trigger"?: {"precision", "recall", "f1", "tp", "fp", "fn", "tn"}, "input_tokens", "output_tokens", "cost_nano", "mean_latency_ms"}
COMPARISON = {"a", "b", "split", "pairs", "mean_delta", "ci_low", "ci_high", "p_value", "adjusted_p", "wins", "losses", "ties",
              "mcnemar_p", "only_a", "only_b", "significant", "regression", "inconclusive", "need_pairs"}
```

Pages the CLI opens (no API call): `/evals/review/{queue id}`. The gateway
removes the `/api/marketplace/skills/{id}/evals` routes and the skill eval
tables; the CLI no longer calls them.

## Triggers

Bearer auth. The routes and the fields of a trigger type are the plan's; the
wrappers and the way a list is filtered are this client's decisions. Lists
take comma-separated values (`userIds=a,b`). A held write (an agent creating a
trigger that sends data out) answers `202` with the held-call document (exit 12).

| Request | Carries / answers |
|---|---|
| `GET /api/v1/trigger-types?service=&kind=&q=` | `{"types": [TYPE], "catalogVersion"}` |
| `GET /api/v1/trigger-types/{slug}` | `{"type": TYPE}` |
| `POST /api/v1/triggers` | `{"type", "config", "connectedAccountId"?, "userId"?, "binding": {"kind": "automation", "automationId"} \| {"kind": "subscription", "url", "description"?} \| {"kind": "agent_run", "prompt", "agentResourceId"?} \| {"kind": "deliver"}}`; `201` `{"triggerId", "registration": {"status": "active\|failed\|manual\|expired", "method", "manualSteps"?: [text]}}`; `409` `scope_missing` before anything is created |
| `GET /api/v1/triggers?userIds=&connectedAccountIds=&types=&authConfigIds=&triggerIds=&showDisabled=&cursor=` | `{"items": [{"id", "type", "enabled", "connectedAccountId", "binding": {"kind"}, "registration": {"status"}}], "next_cursor"}`; `next_cursor` is null on the last page |
| `DELETE /api/v1/triggers/{id}`, `POST /api/v1/triggers/{id}/retry-registration` | `200`; retry answers `{"registration": {"status", "manualSteps"?}}` |
| `GET /api/v1/triggers/stream?trigger_id=&type=&connected_account_id=&service=&user_id=` | `text/event-stream`; each message has `id: <event id>`, `event: <type>` and `data:` an envelope; `:` lines are heartbeats; `Last-Event-ID` resumes from the last 24 hours; `401` for a session without an API key, `429` `rate_limited` with `Retry-After` over 3 streams per key |

```json
TYPE = {"slug", "service", "title", "description", "kind": "webhook|poll", "latency": "realtime|polling", "pollIntervalSec"?,
        "config": JSON_SCHEMA, "output": JSON_SCHEMA, "sample", "requiresEndpointSetup", "perRecipientAuthorization", "minRole",
        "registration": {"method": "api|app_events|watch|poll|manual"}}
ENVELOPE = {"id", "type", "version": 1, "timestamp", "metadata": {"trigger_id", "trigger_type", "connected_account_id",
            "auth_config_id", "user_id", "org_id", "project_id", "trace_id"}, "data"}
```

Forwarded events are signed as Standard Webhooks: HMAC-SHA256 over
`{webhook-id}.{webhook-timestamp}.{raw body}` with the key in `whsec_<base64>`,
header `webhook-signature: v1,<base64>`, a 300 second tolerance. Tool inputs for
`zuano generate` come from `GET /api/integrations` (each tool's `inputSchema`).

## Builder: auth configs, accounts, links and sessions

Bearer auth, all under `/api/v1`. The plan names the routes and the objects;
the request and response wrappers (`items` and `nextCursor` for lists, the
singular object name for one) and the flag-to-field mapping are this client's
decisions. A refusal is `{"error": CODE, "message"}`. The builder refusal codes
are `auth_config_required`, `auth_config_invalid`, `auth_config_disabled`,
`account_config_mismatch`, `policy_widening`, `request_state_invalid`,
`idempotency_key_reused`, `idempotency_in_progress`, `refresh_requires_custom_app`,
`callback_not_allowed`, `zdr_conflict`, `config_conflict` and
`approval_unavailable`; the CLI maps them by HTTP class and adds no exit
status: 400, 409 and 422 exit 1, 403 exits 10, 402 exits 30 or 31, 429 exits 13,
and a held write (`202`) exits 12.

| Request | Carries / answers |
|---|---|
| `GET /auth-configs?service=&search=&projectId=&showDisabled=&limit=&cursor=` | `{"items": [AUTH_CONFIG], "nextCursor"?}` |
| `POST /auth-configs` | `{"service", "name", "type", "scheme", "scopes"?, "credentialSource"?, "redirectHost"?, "projectId"?, "shareWithProjects"?, "isDefault"?, "secrets"?: {field: value}}`; `201` `{"authConfig"}` |
| `GET /auth-configs/{id}`, `PATCH /auth-configs/{id}` | `{"authConfig"}`; PATCH takes `name`, `scopes`, `redirectHost`, `shareWithProjects`, `isDefault` |
| `POST /auth-configs/{id}:enable`, `POST /auth-configs/{id}:disable` | `{}` or `{"suspendAccounts": true}`; `DELETE /auth-configs/{id}` |
| `PUT /auth-configs/{id}/secrets`, `POST /auth-configs/{id}/secrets:rotate` | `{"fields": {name: value}, "graceSeconds"?}` |
| `GET /services/{service}/auth-config-fields?scheme=&requiredOnly=` | `{"scheme", "fields": [{"key", "label", "required", "secret", "kind"}], "scopes": {"available", "default", "required"}, "redirectUri", "managedAvailable"}` |
| `GET /connected-accounts?userId=&service=&authConfigId=&status=&alias=&cursor=` | `{"items": [ACCOUNT], "nextCursor"?}` |
| `GET\|PATCH\|DELETE /connected-accounts/{id}` | `{"account"}`; PATCH takes `alias`, `isPrimary` |
| `PATCH /connected-accounts/{id}/credentials` | `{"credentials": {name: value\|null}}` |
| `POST /connected-accounts:import` | `{"userId", "service", "authConfigId", "alias"?, "credentials"}`; `201` `{"account"}` |
| `POST /connected-accounts:importBatch` | `{"rows": [import body]}`, at most 1000; `202` `{"jobId"}` |
| `POST /connect-links`, `GET /connect-links/{id}` | `{"userId", "service", "authConfigId"?, "alias"?, "callbackUrl"?, "scopes"?, "expiresIn"? (seconds)}` answers `{"id", "url", "expiresAt"}`; `GET` answers `{"status", "connectedAccountId"?, "error"?}` |
| `POST /sessions`, `GET /sessions?userId=&limit=&cursor=` | the session policy plus `userId` (`toolkits`, `tools`, `risk`, `authConfigs`, `connectedAccounts`, `multiAccount`, `identity`, `preset`, `preload`, `sandbox`, `memory`, `ttl`, `metadata` or `configId`); `201` `{"session": SESSION}`; the list answers `{"items": [SESSION], "nextCursor"?}` |
| `GET\|PATCH\|DELETE /sessions/{id}` | `{"session"}`; PATCH carries the changed blocks and `expectedConfigVersion`; a stale version is `409` `config_conflict` |
| `GET /sessions/{id}/config-history`, `GET /sessions/{id}/toolkits` | `{"items": [{"version", "at", "by", "summary"}]}`; `{"items": [{"service", "connected", "accounts"}]}` |
| `POST /sessions/{id}/tokens`, `DELETE /sessions/{id}/tokens/{tokenId}` | `{"expiresIn"? (seconds)}` answers `{"token", "tokenId", "expiresAt", "mcp": {"url"}}`, the token shown once |
| `GET\|POST /session-configs`, `GET\|PATCH\|DELETE /session-configs/{id}` | `{"name", "policy"}` (PATCH also `propagate`); answers `{"id", "version"}`; lists `{"items": [{"id", "name", "version"}]}` |

```json
AUTH_CONFIG = {"id", "projectId"?, "service", "name", "type", "scheme", "credentialSource", "scopes", "redirectHost",
               "shareWithProjects", "isDefault", "enabled", "secretFields": [{"key", "set", "updatedAt", "hint"?}]}
ACCOUNT = {"id", "service", "alias"?, "status", "ownerKind", "userId"?, "authConfigId", "displayName"?, "isPrimary"}
SESSION = {"id", "userId", "identity", "configVersion", "createdAt", "lastUsedAt", "mcp": {"url"}}
```

Secret values are never in a response: `secretFields` carries only whether
each is set. Ids are `ac_`, `ca_`, `lnk_`, `ses_` and `scf_` followed by the
identifier; the CLI refuses an argument with another prefix before sending it.

## Recipes

Bearer auth, under `/api/v1`, as the gateway's OpenAPI document describes them.
The gateway's signed Gmail recipe (`contract-fixtures/recipes/gmail-send-email.json`)
is the shape the CLI verifies.

| Request | Carries / answers |
|---|---|
| `GET /recipes?service=&q=&source=&status=&cursor=&limit=` | `{"items": [SUMMARY], "nextCursor"?}`; no other query parameter is accepted |
| `GET /recipes/{id}?version=` | `{"recipe": RECIPE}`; by id only |
| `GET /recipes/{id}/versions` | `{"versions": [{"version", "title", "contentHash", "createdAt"}]}` |
| `GET /org/recipe-settings`, `PUT /org/recipe-settings` | `{"serveRecipes": "all\|org_only\|off"}`; PUT takes that one field |
| `GET /recipes/keys` | public, `Cache-Control: public, max-age=300`: `{"keys": [{"keyId", "alg": "ed25519", "publicKey": base64}]}` |
| `GET /recipes/{id}/diff?from=&to=&against=version\|platform` | `{"diff": {"recipeId", "against", "from", "to", "changed", "title", "useCase", "difficulty": null or {"from", "to"}, "primaryTools": {"added", "removed"}, "relatedTools", "steps": [{"order", "change": "added\|removed\|changed", "before", "after"}], "pitfalls": {"added", "removed"}}}`; `against=platform` takes no `from` or `to` |
| `POST /recipes/{id}:promote` | `{"version"?}`; `201` `{"skill": {"id", "slug", "url"}, "versionId", "semver", "casesCopied", "casesSkipped"?}`. Browser session only: with another credential the gateway answers `403` `browser_session_required`, which `recipes promote` reports as needing the dashboard (exit 10) and does not retry |

```json
SUMMARY = {"id", "slug", "title", "useCase", "services", "source", "status", "version", "stepCount", "pitfallCount", "updatedAt"}
RECIPE = {"id", "slug", "version", "currentVersion", "latestVersion", "services", "source": "platform|mined|org", "overrides", "status",
          "contentHash": hex sha256, "signature": {"keyId", "signature": base64, "scope": "platform|org", "orgId": string|null} | null,
          "editable", "title", "useCase", "difficulty": {"level", "reason"}, "primaryTools", "relatedTools",
          "steps": [{"order", "kind", "condition"?, "fallbackFor"?, "tool", "instruction"}],
          "pitfalls": [{"tool", "errorCodes"?, "text", "fix"}], "createdAt", "updatedAt"}
```

`contentHash` is the hex SHA-256 of the canonical JSON (keys in UTF-16 order, no
whitespace) of `{title, useCase, difficulty, primaryTools, relatedTools, steps,
pitfalls}` as served. The signature is Ed25519, base64, over the canonical JSON
of `{contentHash, orgId, recipeId, scope, version}`: the recipe's `id` and
`version`, the hash, and the signature's `scope` and `orgId` (null for a platform
recipe). The key is the one in the published set with the signature's `keyId`.
A step or pitfall field the CLI does not know stays in the hash, so a recipe
that carries one verifies only if the gateway signed it.

## Catalog and custom connectors

Bearer auth. The routes are the plan's; the wrappers and the draft fields are
this client's decisions. The refusal codes `spec_invalid`, `spec_unsupported`,
`connector_slug_taken`, `connector_version_conflict`, `quality_gate_failed`,
`agent_not_allowed` and `meta_executor_blocked` are in the exit-code table.

| Request | Carries / answers |
|---|---|
| `GET /api/v1/catalog/browse?q=&source=&cursor=` | `{"cards": [CARD], "total", "next_cursor", "facets"}`; `source` is `native`, `custom`, `composio`, `pipedream`, `zapier`, `arcade` or `registry` |
| `GET /api/v1/catalog/services/{key}` | `{"service": CARD}`; `CARD` is `{"key", "name", "category"?, "summary"?, "sources": [{"source", "label", "ref", "state": "installed\|available", "action", "toolCount", "riskCounts", "setupUrl"}], "preferred": source\|null, "showAll"}` |
| `GET /api/v1/catalog/federated`, `GET /api/v1/catalog/federated/{id}` | `{"catalogs": [CATALOG]}`; `{"catalog": CATALOG}`; `CATALOG` is `{"id", "vendor", "credential_mode", "status", "settings", "last_verified_at", "error_code", "shared_note", "cost_note", "apps": [{"vendor_app", "upstream_id", "enabled", "canonical_service"}]}` |
| `POST /api/v1/catalog/federated` | `{"vendor": "composio\|pipedream\|zapier\|arcade", "credentials": {...}, "credential_mode": "shared\|per_user"}`; `201` `{"catalog"}`; the credential is write-only |
| `POST /api/v1/catalog/federated/{id}/apps` | `{"apps": [{"vendor_app"}]}`; `{"apps": [{"vendor_app", "status", "upstream_id", "code", "message"}]}`, `422` when no app could be enabled |
| `GET /api/v1/catalog/federated/{id}/review` | `{"counts": {"total", "needs_review", "pending", "pinned", ...}, "items", "next_cursor"}` |
| `GET /api/v1/catalog/registry?q=&source=&cursor=` | `{"servers": [{"source_id", "name", "version", "status", "title", "description", "remotes", "installable_remotes", "packages": [{"registry_type", "identifier", "version"}]}], "next_cursor"}`; `remotes` is a count |
| `POST /api/v1/catalog/registry/install` | `{"source_id", "name", "version"?, "via": "remote\|package"}`; `201` `{"kind", "version", "upstream_id", "slug", "job_id"}`, or `200` `{"kind": "wrap", "reason", "wrap": {"command", "args", "version", "note"}}` when the gateway cannot run it |
| `POST /api/connectors/import` | `{"url"}` or `{"text", "format"}`; answers `{"draftId", "revision", "format", "operations": [{"id", "method", "path", "summary", "risk"?}], "warnings"}` |
| `PATCH /api/connectors/drafts/{id}` | `{"expectedRevision", "selection": {"operations": [id]} \| {"suggest": true}, "slug"?, "authConfigId"?, "riskOverrides"?: {tool: {"class", "reason"}}}` |
| `POST /api/connectors/drafts/{id}/preview` | `{}`; answers `{"tools": [{"name", "risk", "method", "path"}], "quality": {"passed", "issues"}, "version"}` |
| `POST /api/connectors/drafts/{id}/publish` | `{"expectedVersion"}`; answers `{"slug", "version"}` |
| `GET /api/connectors/drafts?slug=` | `{"items": [{"id", "nextVersion"}]}` |
| `GET /api/connectors/custom`, `GET /api/connectors/custom/{slug}` | `{"items": [{"slug", "name", "version", "status", "tools", "updatedAt"}]}`; `{"connector": {"slug", "name", "version", "status", "auth", "tools": [{"name", "risk"}]}}` |
| `GET /api/connectors/custom/{slug}/versions`, `POST /api/connectors/custom/{slug}/disable`, `GET /api/connectors/custom/{slug}/export` | `{"items": [{"version", "status", "at", "by"?}]}`; `{}`; the connector JSON |

Pages the CLI opens (no API call): `/catalog/federated/{id}`.

## Session trusts

Bearer auth. The routes are the plan's; the shape of a grant is this client's
decision. Revoking only tightens, so a bearer token may do it.

| Request | Carries / answers |
|---|---|
| `GET /api/approvals/session-grants?scope=mine\|org` | `{"grants": [{"id", "client", "session", "tool"?, "class"?, "constraint"?, "createdBy", "createdAt", "expiresAt", "uses"}]}`; `org` needs an administrator (403 is exit 10) |
| `DELETE /api/approvals/session-grants/{id}` | `200` |
| `POST /api/approvals/session-grants/revoke-all[?scope=org]` | `{}`; answers `{"revoked": N}` |

## Agencies

Bearer auth; every route needs an agency plan (402 otherwise). `--client <org>`
(env `ZUANO_CLIENT`) sends `X-Zuano-Client-Org: <org>` on every request so an
ordinary client-scoped route runs inside that client; the gateway allows it only
with an active link, a delegation and the link's scope (403 `agency_scope_required`,
`agency_link_inactive`, `delegated_access_forbidden`), and an API key needs the
`agency:fleet` scope. Collection routes page with `limit` and `next_cursor`
(sent back as `cursor`; alerts use `before`).

| Request | Answers |
|---|---|
| `GET /api/v1/agency/clients` | `{"clients": [{"id", "client_org_id", "client_name", "status", "scopes", "billing_mode", "offboarding", "consented_at", ...}]}` |
| `GET /api/v1/agency/fleet?days=&limit=&cursor=` | `{"clients": [{"clientOrgId", "clientName", "installations", "setupPending", "runs", "runsFailed", "outcomeSuccess", "outcomeFailed", "interventions", "costNano"?}], "next_cursor"}` |
| `GET /api/v1/agency/fleet/clients/{clientOrgId}` | `{"installations": [{"installationId", "name", "status", "runs", "runsFailed", "outcomeSuccess", "outcomeFailed", "p95Ms", "costNano"?}], "next_cursor"}` |
| `GET /api/v1/agency/fleet/products` | `{"products": [{"slug", "title", "status", "versions": [{"version", "installations", "enabled", "pending"}], "worstClients"}], "next_cursor"}` |
| `GET /api/v1/agency/fleet/failures` | `{"failures": [{"clientOrgId", "clientName", "installationId", "runsFailed", "runs"}], "next_cursor"}` |
| `GET /api/v1/agency/alerts?limit=&before=` | `{"alerts": [{"id", "clientOrgId", "kind", "detail", "openedAt"}], "next_cursor"}` |

## Models, marketplace and app requests

Bearer auth; the gateway's `models.md`, `workflow-market.md` and `app-requests.md`
are the contract.

| Request | Carries / answers |
|---|---|
| `GET /api/v1/models?surface=` | `{"mode": {"allowed", "default"}, "defaults": {"model", "source"}, "balanceNano": N\|null, "models": [{"id", "label", "status", "sources": {"platform": {"available", "reason"?, "price"?: {"inputPerMTokNano", "outputPerMTokNano"}}, "byo": {"available", "reason"?, "account"?}}}]}`; `surface` is `studio_ai`, `workflow_step`, `agent`, `eval_subject`, `eval_judge` or `internal` |
| `GET /api/v1/models/settings` | `{"allowed_sources": ["byo"\|"platform"], "default_source", "default_models": {surface: model}, "platform_members": "all\|admins\|listed", "listed_members": [id], "platform_pause": null\|{"reason", "since"}, "platform_models_available": bool}`; any member reads it |
| `POST /api/v1/models/settings/resume` | `{}`; owner or admin, step-up `billing_change`; answers `{"platform_pause": null}`; `409` `not_paused` when nothing is paused |
| `GET /api/v1/models/defaults`, `PUT /api/v1/models/defaults` | `{"default_source", "default_models": {surface: model}}`; for an agency acting in a client with the `models:defaults` scope (`X-Zuano-Client-Org`), otherwise `403` `agency_scope_required`. `PUT` takes `{"defaultModels": {surface: model}}` (strict, replaces the whole map) and changes nothing else |
| `GET /api/v1/market/publisher` | `{"publisher": {"handle", "display_name", "tier", ...}, "standing": {"email_verified", "domain_verified", "may_submit"}}`; `404` `publisher_not_found` |
| `POST /api/v1/market/publisher` | `{"handle", "display_name", "support_email", "country", "website"?, "support_url"?, "privacy_url"?, "bio"?}` (strict); answers `201` `{"publisher"}`; `400` `invalid_handle`, `409` `handle_taken`, `handle_reserved`, `publisher_exists`; admins, plan feature `market.publish` |
| `POST /api/v1/market/publisher/verifications/email`, `.../email/confirm` | `{}` answers `{"sent_to"}` (`429` within a minute of the last); `{"token"}` answers `{"standing": {"email_verified", "domain_verified", "domain", "may_submit"}}`; `400` `invalid_token`, `503` `email_unavailable` |
| `POST /api/v1/market/publisher/verifications/domain`, `.../domain/check` | `{"domain"}` answers `201` `{"domain", "token", "dns": {"type", "name", "value"}, "well_known": {"url", "body"}}`; the check answers `{"verified", "method": "dns\|well_known"\|null, "standing"}`; `404` `verification_not_found`, `409` `verification_expired` |
| `GET /api/v1/market/publisher/listings`, `.../reports?status=open\|responded` | `{"listings": [...]}`; `{"reports": [{"id", "kind", "status", "listing", "body", "response", "created_at", "first_response_at"}]}`; admins |
| `POST /api/v1/market/listings/{handle}/{slug}/versions/{version}/deprecate`, `.../yank` | `{"note"?}` answers `{"listing", "version", "state": "deprecated", "installations"}`; `{"reason": "security\|broken\|legal\|policy", "note"?}` answers `{"listing", "version", "state": "suspended", "reason", "installations", "upgrade_to"}`; `404` `listing_not_found`, `version_not_found`, `409` `version_not_published`, `version_already_yanked` |
| `POST /api/v1/market/listings/{handle}/{slug}/end-of-life` | `{"ends_at": UTC datetime ending in Z}` answers `{"listing", "ends_at"}`; `422` `notice_too_short`, `409` `listing_archived` |
| `GET\|POST\|PATCH /api/v1/market/listings/{handle}/{slug}/reviews` | `?cursor&limit` answers `{"reviews": [{"id", "rating", "body", "version", "live_runs", "publisher_reply", "created_at", "mine"}], "summary": {"count", "mean"}, "eligible", "live_runs", "next"}`; `{"rating", "body"?}` answers `201` `{"review"}`; the `PATCH` takes `{"rating"?, "body"?: text\|null}`; `403` `review_not_eligible`, `409` `review_exists`, `422` `review_contains_personal_data` |
| `POST /api/v1/market/reviews/{id}/reply` | `{"reply"}` answers `{"review"}`; `409` `reply_exists`, `review_hidden` |
| `POST /api/v1/market/listings/{handle}/{slug}/reports`, `POST /api/v1/market/reports/{id}/respond` | `{"kind": "broken\|security\|misleading\|abuse\|other", "body"}` answers `201` `{"report"}`; `{"message"}` answers `{"report"}` |
| `PUT /api/v1/market/publisher/signing-key`, `DELETE ...` | `{"public_key": base64url}` (the raw 32-byte Ed25519 key, 43 characters); answers `{"signing_public_key": text\|null}`; an admin of a verified publisher only: `403` `publisher_not_verified`, `422` `public_key_invalid` |
| `POST /api/v1/market/submissions` | `{"resource_version_id", "listing", "screenshots": {path: base64}, "publisher_signature"?: base64}`; answers `201` `{"submission": {"id", "handle", "slug", "version", "status", "elevated", "elevated_reasons", "gates": [{"gate", "status"}], "problems"}}`; `422` `signature_required`, `signature_invalid`, `publisher_key_missing`; `409` `publisher_not_verified` |
| `GET /api/v1/market/listings?q&category&connectors&invocation&max_risk&badge&sort&ready&limit&offset` | `{"listings": [{"handle", "slug", "title", "publisherName", "maxRisk", "badges", "missing"?}], "total"}` |
| `GET /api/v1/market/listings/{handle}/{slug}` and `.../cost-estimate` | the listing page; the cost and its breakdown by meter (printed as the gateway sends them) |
| `GET /api/v1/market/installations/{id}/update` | the newer version, what it adds, whether it needs consent |
| `PUT /api/v1/market/installations/{id}/update-policy` | `{"policy": "auto_compatible\|manual", "channel"?: "stable\|beta"}`; answers `{"settings"}`; automatic needs the `workflows.auto_update` plan feature |
| `POST /api/v1/apps/requests` | `{"name", "url"?}`; answers `{"request": {"id", "name", "status", "votes"}, "voted"}` (201 new, 200 existing); 409 `already_available` |
| `POST /api/v1/apps/requests/{id}/vote` | same answer; 409 `request_closed` |
| `GET /api/v1/apps/requests?status&limit&cursor` | `{"requests": [...], "next_cursor"}` |

Install a listing with `POST /api/v1/workflows/installations` and `listing`; the
rollback route needs a browser session and is not offered.

The publisher signature is Ed25519 over the canonical JSON (keys sorted at every
depth, no whitespace, `<`, `>` and `&` unescaped) of `{"content_hash", "handle",
"manifest", "slug", "version"}`, sent as standard base64; the key is registered as
raw base64url. `content_hash` is `analysis.manifestDigest` and `manifest` the
`manifest` of `GET /api/v1/workflows/templates/{resourceId}?version=`, so both sides
sign what the gateway stored. A platform pause on model calls (`403`
`platform_paused`, with `reason` and `since`) is the gateway's sentence and exits
1; `zuano models settings` shows the pause and `zuano models resume` ends it. The
signing and defaults routes, and the signature field of
`POST /api/v1/market/submissions`, are in the workflow-market branch (c39bbde).
It also serves the 12 platform moderation operations under
`/api/v1/platform/market/` (staff only; zuano calls none of them, and a test
fails if a command starts to). Their refusals
`submission_not_found` (`404`) and `submission_not_decidable` (`409`) carry only
`{error, message}`, so a command that met one would end with 1 and keep the code
in the JSON.

## Shadow MCP quarantine

Bearer auth. The plan names the policy action (`shadow_mcp.action: report |
quarantine`) and the audit requirement; the routes and shapes are this client's
decisions.

| Request | Carries / answers |
|---|---|
| `GET /api/agents/shadow-mcp/quarantine` | `{"action": "report\|quarantine", "entries": [{"agent", "scope": "user\|project", "name", "hash"?}]}`; `entries` is what an administrator approved with a passkey |
| `POST /api/agents/shadow-mcp/quarantine/actions` | `{"installId", "actions": [{"agent", "scope", "name", "path": "~/...", "hash", "result": "quarantined\|restored\|managed\|not_found\|changed\|skipped", "detail"?}]}` |

`hash` is the first 8 bytes, in hex, of the SHA-256 of the entry as the CLI reads
it: the server's JSON (keys sorted, no whitespace) for a JSON config, its TOML
tables for Codex. A listed entry whose local hash differs is not touched.

## Knowledge base

`/api/v1/kb`; the OpenAPI operations are `kb.*` and the commands are in
[kb.md](kb.md). A page is `{id, spaceId, spaceSlug, spaceKind, slug, title,
frontmatter, version, status, ownerUserId, reviewBy, verifiedAt, verifiedBy,
stale, role, updatedAt}`, with `markdown`, `contentHash` and `versionCreatedAt`
when read.

| Request | Carries / answers |
|---|---|
| `GET /kb/search?q=&space=&limit=` | `{"hits": [{"pageId", "sourceDocId", "url", "spaceSlug", "slug", "title", "version", "heading", "snippet", "score", "verifiedAt", "stale"}], "mode": "hybrid\|full_text", "reason"}`; `limit` 1 to 25 |
| `GET /kb/search/status`, `POST /kb/search/reindex`, `GET /kb/usage` | the ranking state, `202 {"queued": true}`, and per-space counts; the last two for admins |
| `GET /kb/spaces`, `POST /kb/spaces`, `GET`/`PATCH /kb/spaces/{space}` | `{"items": [SPACE]}`; the body is `{slug, name, default_access?, review_days?}` |
| `GET /kb/spaces/{space}/graph`, `GET /kb/spaces/{space}/routines` | the readable pages and their wikilinks; the workflows and schedules the pages link to |
| `GET`/`PUT`/`DELETE /kb/spaces/{space}/members` | `{"items": [{"principalKind", "principal", "role"}]}`; the body is `{principal_kind: "user\|group", principal, role}`, and `DELETE` takes the first two as query parameters; `204` |
| `GET`/`POST /kb/spaces/{space}/pages`, `GET /kb/spaces/{space}/pages/{slug}[?version=]` | the pages of a space; `POST {slug, markdown, title?}` answers `201` |
| `GET /kb/pages/{id}[?version=]`, `PATCH /kb/pages/{id}` | a page; `PATCH {status: "draft\|published\|archived"}` |
| `GET`/`POST /kb/pages/{id}/versions` | the versions; `POST {markdown, expected_version, title?}`; a page that moved on answers `409` `version_conflict` (exit 25) |
| `GET /kb/pages/{id}/backlinks`, `GET /kb/pages/{id}/runs` | the linking pages; the skills, workflows and schedules a page links to |
| `POST /kb/pages/{id}/verify`, `POST /kb/pages/{id}/promote` | `{}`; `{space}` answers `201` |
| `GET`/`PUT`/`DELETE /kb/pages/{id}/grants` | as the space members, with the role `none` allowed on `PUT` |
| `POST`/`DELETE /kb/pages/{id}/run-links` | `{target: "skill:<id>\|workflow:<id>\|schedule:<id>"}`; `DELETE` takes `target` as a query parameter; `204` |
| `GET`/`POST /kb/sources`, `GET`/`PATCH`/`DELETE /kb/sources/{id}`, `POST /kb/sources/{id}/sync`, `GET /kb/sources/{id}/documents` | indexed tools, for admins; `POST {kind, name, space, config, schedule?}`; `DELETE` answers `409` `under_hold` for documents under legal hold |
| `GET /kb/documents/{id}` | a document indexed from another tool, for one of its readers; the read is audited |
| `GET /kb/spaces/{space}/export`, `POST /kb/spaces/{space}/import` | `{"filename", "contentBase64"}`; `{"contentBase64"}` (at most 21 MiB encoded) answers `{"created", "updated", "unchanged", "skipped": [name]}`. Not in the integration OpenAPI document yet |

An agent credential is refused on every one of these routes with `403`
(`Agent credentials cannot use this route`); its knowledge base access is the
tools `kb_search`, `kb_get`, `kb_write` and `kb_link` on `POST
/api/gateway/mcp`, whose writes are held for approval (a `pending_approval`
result, exit 12). Source: knowledge base plan, KB1 to KB15. `capture` (`POST
/kb/captures`) and the HTML render (`GET /kb/pages/{id}/html`) have no command.

## Organisation domains

`/api/v1/domains`, owners and admins from a signed-in session or token; the
commands are in [org.md](org.md). The routes are on the core branch and not in
the integration OpenAPI document yet.

| Request | Carries / answers |
|---|---|
| `GET /domains` | `{"domains": [DOMAIN]}` |
| `POST /domains` | `{"domain"}` answers `201` `{"domain": DOMAIN}`; `invalid_domain`, `domain_exists`, `domain_limit` |
| `POST /domains/{id}/verify` | `{"domain": DOMAIN}`; `domain_unverified` (`409`, exit 70), `domain_verified_elsewhere` (`409`), `dns_unavailable` (`503`) |
| `DELETE /domains/{id}` | `204` |

`DOMAIN` is `{"id", "domain", "status": "pending\|verified", "verification": {"type": "TXT", "name", "value"}, "verified_at", "checked_at", "created_at"}`.

## SDK session files

`GET`/`POST /api/v1/sessions/{id}/files`, `GET`/`DELETE
/api/v1/sessions/{id}/files/{fileId}` and `POST
/api/v1/sessions/{id}/files/{fileId}/complete`, for a project server key or a
session token (the commands are `zuano builder sessions files`, in
[builder.md](builder.md)). A file is `{"id", "name", "contentType",
"sizeBytes", "state", "createdAt", "expiresAt"}`.

| Request | Carries / answers |
|---|---|
| `GET .../files?limit=&cursor=` | `{"items": [FILE], "nextCursor"?}`, newest first |
| `POST .../files` | `{"name", "contentType", "size", "sha256"?}` answers `201` `{"fileId", "upload": {"url", "method", "headers", "expiresAt"}}`; zuano sends the bytes to `upload.url` with that method and those headers |
| `POST .../files/{fileId}/complete` | `{}` answers `{"file"}`; the file is scanned before it can be downloaded |
| `GET .../files/{fileId}` | `{"file", "download": {"url", "expiresAt"}}`; `409` `conflict` until the file is clean |
| `DELETE .../files/{fileId}` | `204` |

The refusals `payload_too_large`, `validation_error` and `conflict` end with 1;
`plan_required` and `quota_exceeded` with 30 and 31.
