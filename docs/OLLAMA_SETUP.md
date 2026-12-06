# Ollama Cloud Setup Guide

Track **Ollama Cloud** credits or legacy usage windows in onWatch.

> **Beta provider.** The information available depends on the account and may change with the Ollama API. A current balance requires access to the Ollama Cloud API at https://ollama.com.

## Prerequisites

- An [Ollama Cloud](https://ollama.com) account
- An API key from https://ollama.com/settings/keys
- onWatch installed ([Quick Start](../README.md#quick-start))

## How It Works

Each poll sends the API key as a `Bearer` token to these Ollama endpoints:

```text
GET  https://ollama.com/api/balance                        # required
GET  https://ollama.com/api/usage?range=7d&group_by=model  # optional
POST https://ollama.com/api/me                             # optional
```

- **Balance** is required for a successful poll. For credit-based accounts, it supplies the included allowance and remaining included balance in USD, the credit period and its reset time, and the remaining unexpired purchased balance. onWatch calculates included usage as `allowance_usd - balance_usd`. Purchased balance is separate; it is not extra usage or a charge.
- **Legacy balance** may instead return session and weekly windows as percentages remaining, with their own reset times. onWatch displays the percentage used (`100 - remaining_percent`) for each window. It does not invent a monthly dollar allowance for these accounts.
- **Usage history** is optional. When available, it covers the API's `7d` range (the last seven days, possibly with a partial current day) and contains per-model request counts and usage values where provided. The model breakdown can be incomplete and may be delayed. Its USD values can include both included and paid usage: they are **not** a monthly invoice, extra charges, or pay-as-you-go spend. Some legacy accounts may omit values or token counts.
- **Account details** are optional and provide the plan when available. If usage history or account details are unavailable, balance polling can still succeed.

By default, the included allowance, balances, period, and reset times come from `/api/balance`, not plan-based estimates or an inferred account anniversary. The optional overrides below change the monthly quota display only.

Snapshots are stored locally in SQLite. Polling itself makes network requests to `ollama.com`.

## 1. Create an API Key

1. Sign in at https://ollama.com and open https://ollama.com/settings/keys.
2. Create a new API key.
3. Copy the key value. Treat it like a password.

## 2. Configure onWatch

Use any one of the following.

### Option A - `.env`

Add the key to `~/.onwatch/.env` (or your project `.env`):

```bash
OLLAMA_API_KEY=your_ollama_cloud_api_key
```

### Option B - `onwatch setup`

Run the interactive wizard and choose **Ollama Cloud only** (or add it under **Multiple** / **All available**):

```bash
onwatch setup
```

The wizard checks the key against `ollama.com` and shows the plan if available. It asks again if the key is rejected. For other verification failures it saves the key anyway.

### Option C - Dashboard

1. Open **Settings → Providers → Ollama Cloud**.
2. Paste your **API Key**.
3. Save.

The provider is opt-in: it only activates once `OLLAMA_API_KEY` is set. Restart onWatch after adding the key:

```bash
onwatch stop
onwatch
```

Or verify in the foreground:

```bash
onwatch --debug
```

You should see `Ollama API client configured` and the Ollama agent start.

## 3. Optional Overrides

These settings apply **only** to the monthly included-credit quota. Leave them unset or set them to `0` to use the values returned by `/api/balance`, unless a value is set under **Settings → Providers → Ollama Cloud**. A positive dashboard value takes precedence over the corresponding environment variable.

```bash
# Override the monthly included-credit limit displayed by onWatch (USD)
OLLAMA_MONTHLY_LIMIT=60

# Override the monthly reset day (1-31)
OLLAMA_RESET_DAY=15
```

The example values are not plan defaults. A positive `OLLAMA_MONTHLY_LIMIT` replaces the displayed limit and the denominator for utilization; used credits remain the API allowance minus the API included balance. `OLLAMA_RESET_DAY` replaces the displayed monthly reset with the next occurrence of that day at 00:00 UTC (the last day of the month is used when needed). Neither override changes the balances or period reported by Ollama, and neither affects legacy session or weekly windows.

## Dashboard

Depending on the account and available responses, the Ollama Cloud tab shows:

- Monthly included-credit usage and reset, or legacy session and weekly usage percentages and resets
- Request counts and available usage values by model for the `7d` history range
- Charts, cycle history, and usage-rate insights based on locally recorded snapshots

The remaining purchased-credit balance is shown in the insights and exposed as `purchasedBalanceUsd` in onWatch's `GET /api/current?provider=ollama` response. The optional model history is separate from the included-credit period and does not represent extra charges.

## Security Notes

- onWatch sends the API key as a `Bearer` token to `ollama.com` for balance, usage history, and account requests.
- Snapshots, which may include account and usage information, are stored locally in SQLite. Protect access to the onWatch data directory.
- Never commit `.env` or paste the key into issue reports or logs.

## Troubleshooting

### Key rejected

If Ollama returns 401 or 403, check that the key is valid, has the required access, and has not been revoked. Create a fresh key at https://ollama.com/settings/keys if needed, update `OLLAMA_API_KEY`, and restart onWatch.

### Balance is unavailable

Check the key and network access to `ollama.com`. A failed or unrecognized `/api/balance` response prevents a new snapshot. Review the onWatch logs without sharing your API key.

### Model history or plan is missing

`/api/usage` and `/api/me` are optional. Balance can still update when either request fails. Model history may be delayed or may not contain every model or value.

### Monthly reset or limit differs from Ollama

By default onWatch uses the monthly limit and reset from `/api/balance`. Check `OLLAMA_MONTHLY_LIMIT`, `OLLAMA_RESET_DAY`, and the corresponding provider settings in the dashboard. Remove any overrides and restart onWatch to restore the API values. These settings do not apply to legacy session or weekly windows.

## Related

- [Main README environment variable reference](../README.md)
