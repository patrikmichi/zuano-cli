# Sessions, audit and policy

Read-mostly views of the gateway's security state. Changing a policy, enrolling
a passkey or enabling strict mode is done in the dashboard, where a passkey
confirms it.

## zuano sessions

| Command | Request |
|---|---|
| `zuano sessions list [--json]` | `GET /api/me/sessions`: your browser sessions |
| `zuano sessions end <id>` (alias `revoke`) | `DELETE /api/me/sessions?id={id}` |
| `zuano sessions end-all` (alias `revoke-all`) | `DELETE /api/me/sessions?include=current`: every browser session, refresh family and CLI key, this one included; no passkey |

`end-all` also ends your refresh tokens, OAuth families and the keys your CLI
logins created, in every organisation you belong to: run `zuano login` again
afterwards.

The routes accept your CLI login: zuano authenticates with a bearer token and
sends no cookie, so no session is marked "this one". A `401` means the token
expired or was revoked; run `zuano login`.

## zuano audit

The command needs an organisation admin.

| Command | Request |
|---|---|
| `zuano audit export [--from D] [--to D] [--format jsonl\|csv] [--user EMAIL] [--service] [--tool] [--outcome] [-o FILE] [--resume] [--org ID]` | `GET /api/org/{org}/observability/audit?...&cursor=` |

`export` pages through the events and writes
them to stdout, or to `-o FILE`, which must not exist yet and is created with
mode 0600. A file export keeps its position in `FILE.cursor`; if it stops,
the same command with `--resume` continues and appends. CSV cells that start
with `=`, `+`, `-` or `@` are prefixed with a quote so a spreadsheet does not
run them. See [observability.md](observability.md).

## zuano policy

The policy commands are described in [policy-as-code.md](policy-as-code.md).
The gateway has no route that evaluates one call against the risk policy, so
the CLI has no `policy explain`.
