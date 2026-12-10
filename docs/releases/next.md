## What changes for you

These commands now send and read what the gateway really sends. Some of them
changed their flags or their output.

- **`zuano login`** fails, and names `ZUANO_CREDENTIAL_STORE=file`, when the
  keychain accepts the session but does not keep it. `ZUANO_CREDENTIAL_STORE=file`
  keeps sessions in owner-only files on a machine with no keychain service; the
  login now records that choice, so the commands after it find the session
  without the variable (`ZUANO_CREDENTIAL_STORE=keychain` returns to the keychain).
- **`zuano sync`** sends the gateway a clean version (the semantic part, at most
  40 characters) and a host label of at most 100, so its device report is no
  longer refused when the version string is long.
- **`zuano approvals list|show`** read the channels an approval was announced in
  as the gateway lists them.
- **`zuano compliance`**
  - `schedules create` takes `--frequency monthly|quarterly|yearly` and needs
    `--to` (one or more auditors); `--range-days` is gone, because each run
    exports the whole previous period.
  - `share` allows 1d to 30d (was 90d) and prints the link built from the
    gateway's token.
  - `dsr create --kind` also accepts `restriction` and `objection`.
  - `dsr execute <id>` needs `--action verify|erase|sync|extend|complete|reject`
    (with `--outcome` or `--reason` for the last two); it used to take no action.
  - `access-review start` takes `--title`; the review is due at the end of
    `--due-days`.
- **`zuano dlp`**
  - `policy apply --dry-run` lists the sections and rules that differ and the
    effect on the last 7 days of traffic.
  - `feedback` needs `--detector`, and `--value-key` (from `dlp hash`) or
    `--path` depending on `--scope`.
  - `findings --cursor` pages through results; `stats` prints calls, findings,
    blocked and held per group.
  - `connectors profile --set-residency` takes one region or several separated
    by commas.
- **`zuano policy`** uses the gateway's versioned policy routes. `export`,
  `status`, `releases` and `rollback` need an account the gateway accepts for
  them; `diff --live`, `releases diff`, `explain` and `audit verify` say when the
  gateway does not support them yet. `audit verify`, `audit export`, `--from`
  and `--to` accept ISO 8601 timestamps.
- **`zuano catalog`**
  - `search --source` takes the gateway's source names: `native`, `custom`,
    `composio`, `pipedream`, `zapier`, `arcade` or `registry`.
  - `federated add` accepts the vendors `composio`, `pipedream`, `zapier` and
    `arcade`; `federated enable` prints the result for each app.
  - `registry install` picks the server's source itself; `--source` names it
    when more than one lists it; `registry show` prints how many remote
    addresses an entry has instead of the addresses.
- **`zuano skill from-session`** reads and sends the gateway's own capture,
  consent and extraction documents. A drafting job is finished when its status
  is `succeeded`; `--set` is sent when the draft is accepted, not when drafting
  starts. `from-session list` shows what each capture is for (`cases for <skill>`
  or `new skill`) instead of the skill's name.
- **`zuano connectors`** works with the gateway's draft model.
  - `import` takes the operation selectors that `--list` prints (for example
    `GET /pets`) instead of ids; the slug comes from the API's title unless
    `--slug` is given; `--endpoint` names where GraphQL operations are posted;
    a `--risk` override needs a reason of at least 10 characters.
  - `--auth-config` is removed: the gateway has no place for it on a draft; give
    credentials to the connector after the draft exists.
  - `publish` publishes the newest version, or `--version N`.
  - `show`, `list`, `versions` and `disable` read and use the gateway's own
    fields. `list --cursor` pages.
  - `export` prints the connector, version and definition, `--version N` picks one, and the paths the gateway left out as credentials are listed on standard error.
- **MCP firewall audit** of locally screened results now lists the findings
  (at most 50 per entry). It sent a count, which the gateway refused, so those
  audit batches were never recorded.
- **Skill supporting files.** `zuano skill install` installs the text files that
  come with a skill version, after checking the signed list, every file's hash and
  size, and the paths; nothing is written unless all match. New
  `zuano skill upload <folder>` saves a skill folder with its files. The download
  signature now covers the file list.
- **`zuano recipes`** gains `search`, `stats`, `keys`, `verify` (check a saved
  recipe against saved keys with no network), `rebase` and `candidates list`;
  `list` takes `--difficulty`, and `settings` takes `--mine on|off` and
  `--contribute on|off`. A rebase that meets a part both sides changed lists it
  and changes nothing until you choose.
- **Discovery asks for less.** `zuano services` requests the services without
  their tools (`tools=none`); `zuano help-tools <service>` and `zuano connect`
  request that one service (`service=`); a service's own commands
  (`zuano <service> <tool>`) fetch only the service you typed instead of every
  service's tools at every start. A gateway that does not narrow the answer still
  works, with the larger answer. New `zuano search <words>` ranks tools with their
  risk (`--connectors`, `--limit`, `--catalog`, `--market`, `--with`).
- `zuano connectors` and `zuano generate` no longer read every tool of every
  service: `connectors` lists services without tools and finds a service by a
  tool's name through the gateway's tool search, `generate` asks for each named
  service only, and the status probe fetches the one service it probes.
- `zuano triggers list` reads the gateway's `{items, next_cursor}` answer and
  takes `--all` to follow every page; `zuano webhooks list` reads `items` for
  endpoints and subscriptions, with a subscription's fields in either spelling
  and an endpoint's event types given as `{type, description}`. A refusal's
  `message` is shown in preference to its `error` code.
- The embedded policy file schema is the gateway's current one, so `policy`
  files that use the newer fields validate.
- `zuano services`, `help-tools`, `connect` and the service commands follow the
  gateway's `next` cursor to the end of a list, and read `?service=` as one
  object. `zuano search` and the tool lookup of `zuano connectors` use
  `GET /api/v1/tools/search`, and fall back to the `search_tools` tool on a
  gateway without it; a search that asks `--with recipes,skills` still uses the
  tool.

- Downloads are signed or refused. Once a gateway's signing keys are pinned (the
  first `zuano login` pins them), `skill install` and `agent install` refuse a
  download without a signature, supporting files included. `--allow-unsigned`
  accepts one. Nothing changes for a gateway that never published keys.
- The connector reads every MCP request once, strictly: a body with a repeated
  or case-variant key (`name` and `NAME`) is refused, and what is forwarded is
  what was checked. `zuano mcp wrap` does the same for the messages it relays.
- The connector no longer passes `X-HTTP-Method-Override`, `X-Original-URL`,
  `X-Forwarded-*` and similar headers from the gateway, and refuses `_method=`
  queries unless the target sets `allow_method_override`. It warns at start about
  credentials sent over plain `http://` and about an MCP target with no
  `mcp.tools`.
- `zuano mcp wrap` with `new_tools: auto_read_only` pins a new tool only when
  you classified it read under `tools.classify`; a `get_` name is not enough.
- The connector refuses a broker clock more than 30 s from its own and keeps a
  replay mark across restarts. Update manifests carry a channel and an expiry,
  both checked; a build without an update key says it cannot update itself.
- Helm chart: a NetworkPolicy closes the health and metrics port, the enrollment
  token is a mounted file, and `image.digest` pins the image.
- An API key limited to services is read-only on the REST API unless it was
  created with the `rest:write` scope. A command that changes something with
  such a key as `ZUANO_API_KEY` now says so and how to get a key that can,
  instead of a bare 403. Tool calls through MCP are unchanged. The CLI never
  creates API keys itself.
- The connector saves a new key to disk before asking the gateway to rotate it,
  asks for nothing when the save fails, and falls back to the pending key when
  the broker turns the old one away, so a lost answer cannot lock it out.
- A change that needs a passkey confirmation now opens the confirmation page
  the gateway made for exactly that change (on the gateway's own origin; any
  other address is refused), then retries once after you press Enter. If you
  refused it in the console, the command says so and stops. Without a terminal
  or in an agent session it exits 14 and neither prints nor opens the link.
- Compliance, DLP and similar lists follow the gateway's `{items, next_cursor}`
  answers to the last page, and still read the older shapes. Webhook
  subscriptions are read in snake_case as well as camelCase.
- `zuano mcp wrap` keeps the firewall session id the gateway returns for each
  wrapped server and sends it, with the package, on changes, calls and
  snapshots. When the gateway answers `package_changed` it opens a new session
  once and reports the tools again; if that does not settle it, the call is
  refused and says the server's program changed and an administrator must
  approve it (`upstream_changed` is handled the same way). A session is
  reopened shortly before its 24 hours end. A gateway that sends no session id
  works as before.
- `--json` on the compliance lists prints every page as one `{items,
  next_cursor}` document. `zuano dlp findings --json` prints one page with its
  `next_cursor`; pass it as `--cursor` for the next.
- The connector holds at most 32 MiB of unread request frames per connection.
- A call the connector had decided on is not sent on a new firewall session
  as it stands. After the gateway reports a changed package, or a session
  reopens near its 24 hours, the status, approval, deny list and the tool's
  definition are checked again against the new session, and a tool dropped,
  quarantined or changed there is refused. Fast reads follow the same rule.
- `zuano dlp policy versions` follows every page. Lists stop after 50 pages
  and now say so on standard error with the cursor; `--cursor` continues from
  there on every list, and `zuano dlp findings --json` prints that hint too.
- A call the gateway answers with `redact` runs with the rewritten arguments
  and never the originals; missing or malformed ones refuse the call. Calls
  now say `canApplyRedaction: true`, and the rules and fields that were
  cleaned are named on standard error, never the values.
- Digest-only calls (`--screen local`) screen the arguments here and send the
  real findings, not an empty list; a finding above medium is refused here by
  rule name. New `--screen auto` sends a digest first and the arguments once
  when the gateway says a rule has to read them.
- A call the gateway allowed is reported as failed when the tool failed, the
  agent cancelled it, or the server ended before answering. A cancelled call's
  late answer is dropped.
- `--screen local` and `auto` screen a call's arguments before anything else,
  fast reads included. Findings name an argument key only when the tool's
  schema declares it; other keys appear as a short salted stand-in, in what is
  sent and in what is printed, and keys are screened as values too.
- A cancel reaches the server before the failure is reported to the gateway,
  which happens in the background. A call is settled before the server is told,
  so an answer that beats the report is dropped. When the server ends, new
  calls are no longer taken, and every allowed call without an answer is
  reported as failed exactly once; shutdown waits for all of it, up to 10 s.
  The property names printed about a rewrite are those of the called tool.
- The connector gives the server its own request ids and passes on only
  answers it is waiting for, under the id it asked with. A late, repeated or
  unasked-for answer is dropped and logged, never forwarded, and an id the
  agent reuses cannot pick up an older call's answer. A request id still in
  flight is refused if reused.
- Tool calls are decided concurrently (up to 32; more are refused with a
  JSON-RPC error), so a cancel behind a call is read while the gateway is still
  deciding. A call cancelled before it was written is never given to the
  server; initialize, lists and notifications keep their order.
- A call the gateway allowed but that cannot be written to the server is
  answered with an error at once and reported as failed, not at shutdown.
