# tama-router

**Self-hosted load balancer for Claude Code and Codex.** Connect several Claude and ChatGPT subscriptions with OAuth, and tama-router sends every request to the account with quota left. It switches accounts when one hits its 5-hour or weekly limit, and can pick the right model for each prompt. An open-source, self-hosted alternative to AutoRouter.

![tama-router accounts dashboard](https://raw.githubusercontent.com/tsulatsitamim/tama-router/main/docs/accounts.png)

- **Pool subscriptions:** Claude Pro/Max and ChatGPT Plus/Pro/Team accounts behind one endpoint.
- **LiteLLM-style routing:** `usage-based`, `simple-shuffle`, `least-busy`, `latency-based`.
- **Auto model routing:** request `claude-auto` / `codex-auto` and a decision model (heuristic, your own Claude account, or any OpenAI-compatible or System One endpoint such as Cloudflare `clef-flash`) picks Haiku, Sonnet or Opus per prompt.
- **Self-healing auth:** revoked sign-ins are flagged "Reconnect needed", skipped by the router, and fixed in place.
- **Small:** one static Go binary with SQLite and an embedded admin UI. Runs as a non-root user.

## Quick start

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

Open `http://localhost:8080`, sign in with `ADMIN_TOKEN`, connect your accounts, create an API key, and copy the snippet from **Setup**.

### Docker Compose

```yaml
services:
  tama-router:
    image: tsulatsitamim/tama-router:latest
    ports:
      - "8080:8080"
    environment:
      ADMIN_TOKEN: ${ADMIN_TOKEN:?set ADMIN_TOKEN}
      PUBLIC_URL: https://router.example.com
    volumes:
      - tama-data:/app/data
    restart: unless-stopped

volumes:
  tama-data:
```

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `ADMIN_TOKEN` | `change-me` | Password for the admin UI and admin API. **Always set it.** |
| `PUBLIC_URL` | `http://localhost:8080` | URL shown in the client setup snippets |
| `LISTEN_ADDR` | `:8080` | Listen address inside the container |
| `DATA_DIR` | `/app/data` | SQLite database location |

| | |
| --- | --- |
| Port | `8080` |
| Volume | `/app/data`: the SQLite database, **including your OAuth tokens**. Back it up and keep it private. |
| User | `tama` (uid 10001). A bind-mounted data directory must be writable by uid 10001. |
| Health check | `GET /healthz` returns `ok` |
| Platforms | `linux/amd64`, `linux/arm64` |

Put it behind HTTPS (Caddy, Traefik, nginx) if it is reachable from the internet.

## Point your CLI at it

**Claude Code**

```bash
export ANTHROPIC_BASE_URL="http://localhost:8080"
export ANTHROPIC_AUTH_TOKEN="tr_your_api_key"
export ANTHROPIC_MODEL="claude-auto"   # optional: per-prompt model routing
```

**Codex CLI** (`~/.codex/config.toml`)

```toml
model_provider = "tama"
model = "gpt-5.3-codex"   # or "codex-auto"

[model_providers.tama]
name = "tama-router"
base_url = "http://localhost:8080/v1"
env_key = "TAMA_API_KEY"
wire_api = "responses"
```

## Tags

| Tag | |
| --- | --- |
| `latest` | Newest release |
| `0.1.0` | First release |

## Links

- Source, docs and issues: [github.com/tsulatsitamim/tama-router](https://github.com/tsulatsitamim/tama-router)
- License: MIT

tama-router is an independent project, not affiliated with Anthropic, OpenAI or AutoRouter. Using subscription OAuth tokens through a proxy may be subject to each provider's terms; use your own accounts responsibly.
