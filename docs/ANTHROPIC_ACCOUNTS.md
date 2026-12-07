# Multiple Anthropic (Claude) Accounts

onWatch tracks every Claude account it can see, each with its own history,
reset cycles and alerts. Accounts come from two places:

1. **Claude logins on this machine**, found automatically. onWatch only reads
   their tokens.
2. **Profile accounts** that you add with an environment variable or a
   credentials file. onWatch owns their tokens and refreshes them.

## Claude logins on this machine

Every Claude Code config dir is a login: `~/.claude` (the **System default**),
any `CLAUDE_CONFIG_DIR`, and the dirs that profile managers such as orca create.
Switching logins does not mix their data:

- The onWatch statusline hook runs in every Claude Code session. Each sample is
  stored under the login whose config dir wrote it, identified by the
  `oauthAccount` in that dir's `.claude.json`. onWatch finds that dir from the
  session record Claude Code keeps in `<dir>/sessions/`, and otherwise from the
  transcript path. A sample whose login cannot be identified is dropped, never
  stored under a guessed account. This includes a sample whose transcript is
  under `~/.claude` while another login shares `~/.claude/projects` through a
  symlink, as orca profiles do.
- With `ANTHROPIC_SOURCE=auto` (the default), onWatch also polls the usage API
  for each other login every 5 minutes. That picks up quotas the statusline
  does not carry, such as Weekly Fable on a Max plan.
- onWatch only reads the tokens of logins other than the System default, from
  that dir's Keychain item or `.credentials.json`. It never refreshes, rotates
  or writes them. When a token expires, onWatch waits until Claude Code
  refreshes it the next time that login is used. Meanwhile the dashboard keeps
  showing the last data.
- The System default is the only login whose token onWatch refreshes, as it
  always has.

With a profile manager such as orca nothing needs configuring: it copies
`~/.claude/settings.json`, and with it the onWatch statusline hook, into each
login's dir. A login appears once onWatch has seen a session in it.

### Without a profile manager: `CLAUDE_CONFIG_DIR`

If you keep a second login in its own config dir yourself, for example:

```sh
alias claude-work='CLAUDE_CONFIG_DIR=~/.claude-work claude'
```

tell onWatch about that dir:

```env
ANTHROPIC_CONFIG_DIRS=~/.claude-work,~/.claude-personal
```

Entries are separated by commas (or `:`, `;` on Windows), and `~` is expanded.
At startup onWatch adds its statusline hook to each dir's `settings.json`,
keeping any statusline command you already have. It also starts tracking the
dir's login right away. Each dir must exist, and `~/.claude` itself is not
listed. This needs `ANTHROPIC_SOURCE=auto` (the default) or `statusline`. As
with any other login, onWatch only reads these dirs' tokens.

### Switching accounts with `/login`

If you switch accounts inside the one `~/.claude` with `/login`, each account
still keeps its own history. The System default is whichever account is
signed in to `~/.claude` right now. After a switch, that account's data goes
to its own entry, and the previous account keeps its history up to the switch.
Switching back continues the first account's history. onWatch picks the
switch up from `~/.claude.json` on its next poll.

Right after a switch onWatch errs on the side of dropping data. It drops a
statusline sample written before the switch, and a usage reading taken while
Claude Code is still writing the new login. A new token is used for usage
readings only after it has stood for about two minutes with the login
unchanged, since `/login` can write the token before the login. This is a
best effort: a login written more than two minutes after its token could
still be filed under the previous account. The next sample or poll fills the
gap. The same applies to a `/login` inside any
other config dir.

With an explicit `ANTHROPIC_TOKEN`, the System default is that token's
account, whoever is signed in to `~/.claude`. It takes the first login it
sees there, and a later `/login` in `~/.claude` goes to an account of its
own. If the token belongs to an account other than the one signed in to
`~/.claude`, set `ANTHROPIC_SOURCE=api`. Otherwise that login's statusline
samples are counted as the token's.

## Profile accounts

Use these for an account that is not logged in on this machine, for example in
Docker or for an account used on another computer.

### Option 1: environment variables (Docker friendly)

```env
# Account "work"
ANTHROPIC_TOKEN_WORK=sk-ant-oat01-...
ANTHROPIC_REFRESH_TOKEN_WORK=sk-ant-ort01-...   # optional, enables OAuth refresh

# Account "personal" (access token only)
ANTHROPIC_TOKEN_PERSONAL=sk-ant-oat01-...
```

- `<NAME>` becomes the account name, in lowercase. It may use letters, digits,
  `_` and `-`, must start with a letter or digit, and can be up to 32
  characters long. `default` is reserved.
- At startup onWatch writes each pair to
  `<data dir>/anthropic-profiles/<name>.json` (mode 0600). With Docker the data
  dir is `/data`, so mount it as a volume.
- With a refresh token, onWatch refreshes the access token before it expires.
  Refresh tokens are one-time use, so each rotated pair is written back to that
  account's file only. A restart keeps the rotated tokens. Changing the env
  value seeds the file again.
- Without a refresh token, the access token is used until it expires.

### Option 2: profile files

Copy a Claude Code credentials file (`~/.claude/.credentials.json` from the
machine where that account is logged in) to:

```
<data dir>/anthropic-profiles/<name>.json
```

The file uses the Claude Code layout:

```json
{"claudeAiOauth": {"accessToken": "...", "refreshToken": "...", "expiresAt": 1767225600000}}
```

When the file has `subscriptionType` or `rateLimitTier`, as Claude Code's does,
the account is labelled with its plan, for example `work (Max 5x)`.

Profile files must be regular files, and the profiles directory must not be a
symlink: onWatch never follows a symlink here, not even after startup. When
onWatch loads the profiles it removes group and other access: the directory
becomes `0700` and each profile `0600`. A profile or directory it cannot make
private is ignored.

> [!WARNING]
> Once onWatch refreshes a copied token, the copy on the other machine stops
> working, because refresh tokens rotate. Use a login dedicated to onWatch, or
> make sure only one place refreshes it. onWatch protects the logins it can
> see. A profile is ignored when it holds the access or refresh token of a
> Claude login on this machine (that login is tracked already, and refreshing
> its token would sign Claude Code out), and when it holds the same tokens as
> another profile. The same check runs again before every refresh.

The profile name is the account. Its history stays under that name, so when
you track a different Claude account, give it a new name rather than putting
its credentials into an existing profile.

### How profile accounts are polled

- Profile accounts are read at startup, so restart onWatch after adding or
  removing one. History is kept when an account is removed. Up to 20 profile
  accounts are supported.
- Each account is polled through the usage API every 5 minutes, or at
  `ONWATCH_POLL_INTERVAL` if that is longer. That stays well inside the usage
  API's per-token limit, so the token is normally refreshed only before it
  expires. A rate limit is still answered with a refresh, as for the System
  default.
- The statusline, session tracking, the "Claude Code is running" guard and the
  auto quota-starter belong to the local login and do not apply.
- Turning off `auto_refresh_tokens` in Settings also stops refreshes for
  profile accounts.
- Profile accounts alone enable the Anthropic provider, so a container with
  only `ANTHROPIC_TOKEN_<NAME>` works. No System default account is offered
  then. Until the first poll succeeds, the menubar shows one empty Anthropic
  card.

## In the dashboard

- When there are two or more accounts, a picker next to the Anthropic page
  title switches between them. An account other than the System default is
  listed while it has data from the last 30 days.
- The menubar shows one card per account. Alerts and reset notifications name
  the account.
- The Anthropic telemetry toggle in Settings covers every account.
- API: `GET /api/anthropic/accounts` lists the accounts. `?account=<id>` on
  `/api/current`, `/api/history` and `/api/cycles` (with
  `provider=anthropic`) returns one account. With no account the response is
  for the System default. When there is no System default login, it is for the
  first account with recent data.
