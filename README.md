# tama-router: self-hosted Claude Code & Codex load balancer

[![Docker Hub](https://img.shields.io/docker/v/tsulatsitamim/tama-router?label=docker&sort=semver)](https://hub.docker.com/r/tsulatsitamim/tama-router) [![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**Run Claude Code and OpenAI Codex across several Claude and ChatGPT subscriptions from one endpoint you host yourself.** tama-router signs in to each account with OAuth, tracks the 5-hour and weekly limits, and sends every request to the best account. When one plan runs out, your coding session keeps going on the next one.

A **self-hosted, open-source alternative to [AutoRouter](https://autorouter.com)**. It's a single Go binary with SQLite, ships as a Docker image, has no account to create, and nothing leaves your server except the calls to Anthropic and OpenAI.

![tama-router accounts dashboard showing 5-hour and weekly quota meters per account](docs/accounts.png)

## Why tama-router

- **Pool multiple subscriptions.** Connect several Claude Pro/Max and ChatGPT Plus/Pro/Team accounts and use them as one.
- **Never hit a wall mid-task.** Requests go to the account with quota left. On `429` the account cools down and the request retries on another account right away.
- **LiteLLM-style routing.** Choose how each request picks an account: `usage-based`, `simple-shuffle`, `least-busy` or `latency-based`.
- **Auto model routing.** Ask for `claude-auto` or `codex-auto` and a decision model picks Haiku, Sonnet or Opus (or the Codex equivalents) for each prompt, by complexity.
- **Self-healing auth.** Accounts whose sign-in expires or is revoked are flagged "Reconnect needed", skipped by the router, and fixed in place with one click.
- **Self-hosted and private.** Your OAuth tokens stay in your own SQLite file. There's no telemetry and no third-party relay.
- **Tiny footprint.** One static Go binary, an embedded admin UI, and no Redis, Postgres or Node runtime.

## tama-router vs AutoRouter

AutoRouter is a polished hosted product. tama-router is for people who want the same core idea, routing coding agents across the subscriptions you already pay for, on infrastructure they control.

| | **tama-router** | **AutoRouter** |
| --- | --- | --- |
| Hosting | Self-hosted (Docker / single binary) | Hosted service with a macOS app |
| Account needed | No, just an admin token you set | Yes |
| Platforms | Anything that runs Docker or Go (Linux, macOS, Windows, ARM) | macOS (Windows not yet) |
| Coding agents | Claude Code, Codex CLI | Claude Code, Codex, Cursor, OpenCode and more |
| Subscriptions | Claude, ChatGPT | Claude, ChatGPT, Grok, Gemini |
| Account rotation | usage-based, simple-shuffle, least-busy, latency-based | Balanced, In order, Take turns |
| Model auto-routing | `claude-auto` / `codex-auto` with heuristic or LLM decision model | Yes |
| Price | Free, you pay only for your own plans | Free tier up to 2 subscriptions; paid plans from $50/mo |
| Data path | Your server → Anthropic / OpenAI | Through the vendor's service |

<sub>Comparison based on autorouter.com as of November 2026. tama-router is an independent project and is not affiliated with AutoRouter.</sub>

## Quick start

Run the published image ([Docker Hub](https://hub.docker.com/r/tsulatsitamim/tama-router), `linux/amd64` and `linux/arm64`):

```bash
export ADMIN_TOKEN="$(openssl rand -hex 24)"
echo "$ADMIN_TOKEN"   # save this: it's your admin password

docker run -d --name tama-router \
  -p 8080:8080 \
  -e ADMIN_TOKEN="$ADMIN_TOKEN" \
  -e PUBLIC_URL="http://localhost:8080" \
  -v tama-data:/app/data \
  --restart unless-stopped \
  tsulatsitamim/tama-router:latest
```

Open `http://localhost:8080`, sign in with `ADMIN_TOKEN`, then:

1. **Connect accounts** (Accounts → Connect account). Generate the login link, sign in, and paste the code back.
2. **Create an API key** (Keys → Create key). Use one per machine.
3. **Copy the snippet** (Setup) into your shell or Codex config.

From source: `docker compose up -d --build` in a clone of this repo, or `go run ./cmd/tama-router` (Go 1.22+).

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `ADMIN_TOKEN` | `change-me` | Password for the admin UI and admin API. **Change it.** |
| `PUBLIC_URL` | `http://localhost:8080` | URL shown in setup snippets |
| `LISTEN_ADDR` | `:8080` | HTTP listen address |
| `DATA_DIR` | `./data` | Where the SQLite database (and OAuth tokens) live |

Put tama-router behind HTTPS (Caddy, Traefik, nginx) if it's reachable from the internet.

## Point your CLI at the router

### Claude Code

```bash
export ANTHROPIC_BASE_URL="http://localhost:8080"
export ANTHROPIC_AUTH_TOKEN="tr_your_api_key"
# optional: let the auto router pick Haiku / Sonnet / Opus per prompt
export ANTHROPIC_MODEL="claude-auto"
```

### Codex CLI

`~/.codex/config.toml`:

```toml
model_provider = "tama"
model = "gpt-5.3-codex"   # or "codex-auto"

[model_providers.tama]
name = "tama-router"
base_url = "http://localhost:8080/v1"
env_key = "TAMA_API_KEY"
wire_api = "responses"
```

```bash
export TAMA_API_KEY="tr_your_api_key"
```

## Routing

![tama-router routing settings with account strategies and auto router tiers](docs/routing.png)

Everything below is configured on the **Routing** page and applies immediately, with no restart.

### Account strategies

Claude and Codex accounts form separate pools. Accounts that are paused, cooling down after a 429, out of quota or signed out are filtered out first. The strategy then orders what's left. Names follow [LiteLLM's `routing_strategy`](https://docs.litellm.ai/docs/routing).

| Strategy | Picks | Good for |
| --- | --- | --- |
| `usage-based` (default) | Most quota left in the tightest window, `min(5h left, weekly left)` | Draining accounts evenly |
| `simple-shuffle` | Random, weighted by quota left | Many parallel sessions |
| `least-busy` | Fewest requests in flight | Heavy concurrency |
| `latency-based` | Lowest recent time-to-first-byte (unmeasured accounts first) | Snappy responses |

### Auto router (complexity routing)

Request the virtual model `claude-auto` or `codex-auto` and tama-router rewrites `model` to the real model for the prompt's tier:

| Tier | Typical prompt | Default Claude model | Default Codex model |
| --- | --- | --- | --- |
| `SIMPLE` | Renames, lookups, small edits | `claude-haiku-4-5-20251001` | `gpt-5.2-codex` |
| `MEDIUM` | Everyday coding tasks | `claude-sonnet-4-6` | `gpt-5.3-codex` |
| `COMPLEX` | Refactors, features, unclear bugs | `claude-opus-4-6` | `gpt-5.3-codex` |
| `REASONING` | Architecture, hard debugging, "think hard" | `claude-opus-4-6` | `gpt-5.4` |

The **decision model** that picks the tier can be:

- **Heuristic:** keyword and size rules. Instant, free and offline.
- **Subscription model:** a small model (Haiku by default) running on one of your connected Claude accounts.
- **External endpoint**, in one of two API formats:
  - **Decision model (System One).** Purpose-built classifiers that answer a multiple-choice question with calibrated probabilities. **Recommended:** [Cloudflare `clef-flash`](https://huggingface.co/Cloudflare/clef-flash) picked the right tier on every test prompt in about 0.1 s. Use endpoint URL `https://api.cloudflare.com/client/v4/accounts/<ACCOUNT_ID>/ai/run/@cf/cloudflare/clef-flash`, model `clef-flash`, and an API token with the *Workers AI* permission.
  - **OpenAI chat completions.** Any chat model, such as OpenRouter, Groq, a local Ollama, or Cloudflare at `https://api.cloudflare.com/client/v4/accounts/<ACCOUNT_ID>/ai/v1` with `@cf/mistralai/mistral-small-3.1-24b-instruct` (about 0.5 s). Avoid "thinking" models here: they use up the tiny answer budget before they reply.

Decisions are made once per human turn. Tool-call loops reuse the cached tier, and short follow-ups like "continue" keep the session's previous tier, so a long task doesn't drop to a smaller model halfway through. If the decision model is slow or fails, the heuristic decides instead. Every response carries `X-Tama-Tier`, `X-Tama-Model` and `X-Tama-Decision` so you can see what happened. The Routing page also has a **Try it** box to test prompts before saving.

## How it works

For each request tama-router:

1. Checks the client API key.
2. Resolves `*-auto` models to a real model (if used).
3. Filters the provider's pool to available accounts and orders them by the routing strategy.
4. Refreshes the OAuth token if needed and proxies the request upstream, streaming the response.
5. On `429`, cools the account down for the `Retry-After` time (default 5 minutes). On `401`, flags it "Reconnect needed". Either way it retries on the next account.

Quota usage is polled every 2 minutes from Anthropic's and OpenAI's usage endpoints.

| Path | Purpose |
| --- | --- |
| `GET /` | Admin UI |
| `GET /healthz` | Health check |
| `POST /v1/messages` | Claude Messages API (Claude Code) |
| `POST /v1/messages/count_tokens` | Claude token counting |
| `POST /v1/responses` | OpenAI Responses API (Codex) |
| `GET /v1/models` | Model list, including `claude-auto` / `codex-auto` |
| `/admin/api/*` | Admin JSON API (`Authorization: Bearer $ADMIN_TOKEN`) |

## FAQ

**Can I use multiple Claude Max accounts with Claude Code?**
Yes. Connect each one in the admin UI. Claude Code talks to tama-router, and tama-router spreads requests across the accounts and switches when one hits its 5-hour or weekly limit.

**Does it work with the Codex CLI and ChatGPT subscriptions?**
Yes. Codex accounts sign in with ChatGPT OAuth and are routed through the Responses API.

**Is it a free alternative to AutoRouter?**
tama-router is free to run and self-hosted. It covers Claude Code and Codex. AutoRouter supports more apps and providers as a hosted product.

**Where are my tokens stored?**
In the SQLite database under `DATA_DIR`, on your server only. Back up and protect that directory.

**Does the auto router cost extra?**
The heuristic is free. The subscription decision model uses a few tokens of a Claude account per new prompt. An external endpoint is billed by that provider.

## License

[MIT](LICENSE). Use it, fork it, ship it.

## Disclaimer

tama-router is an independent open-source project, not affiliated with Anthropic, OpenAI or AutoRouter. Using subscription OAuth tokens through a proxy may be subject to each provider's terms of service. Review them and use your own accounts responsibly.
