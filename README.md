<div align="center">

<img src="docs/assets/logo.svg" alt="crunch-mcp logo" width="112" height="112">

# crunch-mcp

**Talk to your books.**

An open-source [Model Context Protocol](https://modelcontextprotocol.io) server for **Crunch Accounting**, the UK online accounting service. It lets Claude and other AI assistants read and, if you allow it, update your expenses, receipts, invoices, clients, suppliers and bank accounts. Install it with Homebrew, run it in Docker, or add it to Claude Desktop in one click.

[![CI](https://github.com/mattoddie/crunch-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/mattoddie/crunch-mcp/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/mattoddie/crunch-mcp?sort=semver)](https://github.com/mattoddie/crunch-mcp/releases)
[![Container image](https://img.shields.io/badge/ghcr.io-mattoddie%2Fcrunch--mcp-2496ED?logo=docker&logoColor=white)](https://github.com/mattoddie/crunch-mcp/pkgs/container/crunch-mcp)
[![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)](LICENSE)

**[mcp.mattoddie.dev/crunch](https://mcp.mattoddie.dev/crunch/)**

[Quick start](#quick-start) · [Documentation](https://mcp.mattoddie.dev/crunch/docs/) · [Tool reference](docs/tools.md) · [Contributing](CONTRIBUTING.md)

<a href="https://www.youtube.com/watch?v=ISgYne8ItR8"><img src="docs/assets/trailer.jpg" alt="Watch the crunch-mcp trailer on YouTube (2:14)" width="640"></a>

▶️ **[Watch the two-minute trailer](https://www.youtube.com/watch?v=ISgYne8ItR8)**

</div>

---

> **"How's the business looking this month?"**
> *You have £18,240 across your two bank accounts and £312 on the company credit card. Three sales invoices are unpaid, £7,800 in total. INV-0042 to Example Client Ltd (£2,400) is 12 days overdue; the other two aren't due yet. On the spending side, four September expenses have no receipt attached and one bill from Example Hosting Ltd (£96) is still unpaid. Want me to draft a polite chaser for INV-0042, or list the expenses that are missing receipts?*

Ask about your business in plain English. The assistant picks from **74 tools** to look things up and, if you allow it, make changes. Some examples:

- 🩺 *"Give me a health check of the business."*
- 🧾 *"Here's a receipt for a train ticket to Leeds. Record it as an expense paid from the business account."*
- 📬 *"Which invoices are overdue? Draft a chasing email for each customer."*
- 📊 *"Summarise income and spending for the last quarter, with an estimate of the VAT."*
- 🔍 *"Which expenses this year have no receipt attached?"*
- 📝 *"Invoice Example Client Ltd for 5 days of consulting at £450 a day, on 30-day terms."*

## Highlights

- **📦 Install it your way.** It's a single static Go binary with no dependencies:
  - `brew install mattoddie/tap/crunch-mcp` on macOS or Linux.
  - A tiny Docker image (`ghcr.io/mattoddie/crunch-mcp`, about 21 MB) for `linux/amd64` and `linux/arm64`, on a distroless base with no shell or package manager, running as a non-root user. It serves Streamable HTTP for a long-running service.
  - A one-click extension bundle (`.mcpb`) for Claude Desktop on macOS, Windows and Linux, with a settings form.
  - Plain binaries for macOS, Linux and Windows on `amd64` and `arm64`.
- **🛡️ Safe by default.** The server is read-only unless you turn on writes. Deleting needs a second switch, and emailing invoices or payment reminders to customers needs a third. The switches also hold inside request bodies and the raw API tool, and the HTTP server requires a bearer token. Tools that aren't allowed aren't registered at all, and destructive tools, such as deletes and issuing an invoice, are labelled so your MCP client asks before running them.
- **🔑 Least-privilege login.** It logs in with Crunch's own OAuth 2.0 flow (with PKCE) and asks only for the scopes your settings need. Tokens never appear in tool output.
- **🔄 Stays logged in.** Crunch rotates refresh tokens, and reusing an old one revokes your login. crunch-mcp saves each new token before using it and never refreshes twice at once, so it keeps working across restarts.
- **✏️ Careful updates.** Changing an expense or invoice fetches the current record and changes only what you asked, so payments and attachments are never dropped by accident.
- **✅ Asks before anything final.** The tools that issue invoices, delete records and remove payments ask you directly through your MCP client, showing what will change, so with clients that support elicitation the model can't use them on its own.
- **🔍 Preview and audit.** Every tool that changes something takes `dry_run: true` to show the request it would send, with a field-by-field diff for updates, without changing anything. `CRUNCH_AUDIT_LOG` records each change in a JSON Lines audit log.
- **📎 Receipts and PDFs.** Attach receipts and timesheets, download receipts as images the assistant can read, and fetch invoice PDFs.
- **🎛️ Tunable.** Expose only the toolsets you need, which keeps the model's context small and focused. List tools take `search`, `fields` and `limit` to fetch only what's needed.
- **🧪 Tested.** The test suite runs against a mock Crunch API and OAuth server on every build.

## Quick start

**Using Claude Desktop?** Download the extension bundle for your computer from the [latest release](https://github.com/mattoddie/crunch-mcp/releases/latest), open it, enter your Crunch client ID and ask Claude to *"log in to Crunch"*. See [Claude Desktop](docs/clients.md#claude-desktop). The steps below are for every other client.

You need a Crunch account, Crunch API access and an MCP client such as [Claude Code](https://claude.com/claude-code).

**1. Get API access.** Apply for access to Crunch's public API through the application form linked from [Crunch's developer documentation](https://developer.crunch.co.uk/authentication-and-oauth/). Crunch sends you a **client ID**, and a client secret if you're set up as a confidential client. There's no sandbox, so a free Crunch account is a good place to try things. [Getting started](docs/getting-started.md#1-get-api-access) has the details.

**2. Install, log in and connect.** Pick one of these.

### With Homebrew (macOS or Linux)

Your MCP client starts the server when it needs it, over stdio. There's nothing to keep running and no `MCP_AUTH_TOKEN` to set.

```sh
brew install mattoddie/tap/crunch-mcp

# Log in once: open the URL it prints and click Allow
CRUNCH_CLIENT_ID=your-client-id "$(brew --prefix)/bin/crunch-mcp" login

claude mcp add crunch \
  --env CRUNCH_CLIENT_ID=your-client-id \
  -- "$(brew --prefix)/bin/crunch-mcp"
```

If you have a client secret, pass `CRUNCH_CLIENT_SECRET` to both commands too. The login is saved in `~/.config/crunch-mcp/tokens.json`. Now ask *"How's my business doing?"* in Claude Code. `brew upgrade` picks up new releases. For Claude Desktop without the extension, VS Code, Cursor or Codex, see [Without Docker](docs/clients.md#without-docker).

### With Docker (a long-running service)

Run it once on a server or NAS and connect any number of clients over HTTP.

```sh
mkdir crunch-mcp && cd crunch-mcp
curl -fsSLO https://raw.githubusercontent.com/mattoddie/crunch-mcp/main/compose.yaml
curl -fsSL https://raw.githubusercontent.com/mattoddie/crunch-mcp/main/example.env -o .env
# Edit .env: set CRUNCH_CLIENT_ID (and CRUNCH_CLIENT_SECRET if you have one)
# and a random MCP_AUTH_TOKEN, which the HTTP server requires (e.g. `openssl rand -hex 32`)

docker compose run --rm -p 127.0.0.1:8976:8976 crunch-mcp login   # open the URL it prints and click Allow
docker compose up -d

claude mcp add --transport http crunch http://<docker-host>:8080/mcp \
  --header "Authorization: Bearer <MCP_AUTH_TOKEN>"
```

If your browser isn't on the Docker host, the page after **Allow** won't load. That's fine: copy the URL from the address bar and paste it into the terminal.

For other clients, see [Connecting MCP clients](docs/clients.md). Docker also has a [stdio mode](docs/clients.md#stdio-mode) with `docker run -i`.

crunch-mcp is listed in the [official MCP Registry](https://registry.modelcontextprotocol.io/v0/servers?search=io.github.mattoddie/crunch-mcp) as `io.github.mattoddie/crunch-mcp`, so clients that install servers from the registry can set it up for you, with the Docker image in stdio mode or an extension bundle.

## Turning on changes

Out of the box the assistant can look but not touch. To let it make changes, set these variables. With Homebrew, add them as more `--env` options to `claude mcp add`, or to `env` in your client's config. With Docker, add them to `.env`.

```sh
CRUNCH_ALLOW_WRITES=true    # create and update expenses, invoices, clients, suppliers, payments, attachments…
CRUNCH_ALLOW_DELETES=true   # also allow deleting records and removing payments (needs writes)
CRUNCH_ALLOW_EMAIL=true     # also allow emailing invoices and payment reminders to customers (needs writes)
CRUNCH_TOOLSETS=account,reference,expenses,invoices,clients,suppliers   # optional: expose fewer tools
CRUNCH_AUDIT_LOG=stderr     # optional: log every change (or an absolute file path; see docs/configuration.md)
```

The login needs matching scopes, so **log in again** after turning on writes or deletes. With Homebrew, run `crunch-mcp login` again with the same variables set, for example `CRUNCH_CLIENT_ID=your-client-id CRUNCH_ALLOW_WRITES=true "$(brew --prefix)/bin/crunch-mcp" login`. With Docker:

```sh
docker compose stop
docker compose run --rm -p 127.0.0.1:8976:8976 crunch-mcp login
docker compose up -d
```

Ask for a dry run first when it matters: *"Record that receipt, but show me a dry run first."*

Read [Security](docs/security.md) before turning on writes for your real books.

## What it can do

| Toolset | What's covered |
|---|---|
| `account` | Login status and the OAuth login flow, the logged-in user, company details (VAT number and scheme, addresses) and a one-call business overview |
| `reference` | The values Crunch expects: expense types, VAT types, payment methods, countries, open accounting periods, directors and employees |
| `banking` | Bank accounts and credit cards: balances, details, payments recorded against them, opening balances, default accounts, archiving |
| `clients` | Clients (the customers you invoice): list, look up, create, update and delete |
| `suppliers` | Suppliers: list, look up, create, update, archive and delete |
| `expenses` | Expenses: list and filter, totals, create with lines, payments and receipts, update, record and remove payments, attach and download receipts, delete |
| `recurring` | Recurring expenses that Crunch creates on a schedule: list, create, pause or change, delete |
| `invoices` | Sales invoices: list and filter, totals, create drafts, update, issue, email to the customer, record and remove payments, attachments, PDF download, delete |
| `reports` | Read-only reports built from your invoices and expenses: aged debtors and creditors, VAT summary by VAT type, credit notes |
| `raw` | An escape hatch that calls any Crunch public API endpoint. Off unless listed by name in `CRUNCH_TOOLSETS` (`all` leaves it out) |

See the **[tool reference](docs/tools.md)** for every tool and argument. Ready-made prompts like `business_health_check`, `record_receipt` and `chase_overdue_invoices` chain the tools together for common jobs.

## Documentation

The docs are also published at **[mcp.mattoddie.dev/crunch/docs](https://mcp.mattoddie.dev/crunch/docs/)**, with search.

| | |
|---|---|
| 🚀 [Getting started](docs/getting-started.md) | Step-by-step setup, from API access to first question |
| 🔌 [Connecting MCP clients](docs/clients.md) | Claude Code, Claude Desktop, VS Code, Cursor, Codex, stdio mode |
| ⚙️ [Configuration](docs/configuration.md) | Every environment variable, how login and tokens work, Docker secrets, toolsets |
| 🐳 [Deployment](docs/deployment.md) | Compose, image tags, upgrades, TLS reverse proxy, hardening, running without Docker |
| 💬 [Using crunch-mcp](docs/usage.md) | Example conversations, prompts, how changes, receipts and PDFs work |
| 🧰 [Tool reference](docs/tools.md) | Every tool and prompt, generated from the code |
| 🛡️ [Security](docs/security.md) | Threat model, least privilege, token storage, safe write setups |
| 📡 [Compatibility](docs/compatibility.md) | The Crunch API, its limits, and known gaps |
| 🩹 [Troubleshooting](docs/troubleshooting.md) | Common errors and how to fix them |
| 🛠️ [Development](docs/development.md) | Architecture, adding a tool, testing |

## Contributing

Contributions are very welcome, whether that's bug reports, docs or new tools. Read the [contributing guide](CONTRIBUTING.md) to get started, and please follow the [code of conduct](CODE_OF_CONDUCT.md). To report a vulnerability, see the [security policy](SECURITY.md). Please don't open a public issue for one.

## License

[MIT](LICENSE) © Matt Oddie

*crunch-mcp is an independent community project. It is not affiliated with, endorsed by or sponsored by Crunch (E-Crunch Ltd). "Crunch" is a trademark of E-Crunch Ltd.*
