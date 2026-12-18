# IndiTradeOS

A Pine Script trading lab for Indian markets: chart NSE/BSE stocks, backtest Pine
strategies, and forward-test them with paper trading.

```
apps/web/          The app - Next.js 15 full-stack (UI + API + SQLite)
infra/             Docker Compose infrastructure (PostgreSQL+TimescaleDB, Redis, Nginx)
services/oms-go/   Deprecated - original Go order-management service (kept for reference)
services/quant-py/ Deprecated - original Python backtesting service (kept for reference)
```

## What the app does

- **Market** - searchable NSE+BSE universe, candlestick chart (1m/5m/15m/1H/1D),
  volume, OHLC stats.
- **Strategies** - Pine Script editor (v5/v6 executed by the open-source
  [PineTS](https://github.com/LuxAlgo/PineTS) runtime), validation with live
  indicator overlays drawn on the chart, and TradingView webhook generation
  (native token or HMAC mode) for forward testing with full Pine fidelity.
- **Backtest** - run a saved Pine strategy over historical candles with exact
  Indian statutory charges (₹20 flat brokerage, STT, exchange txn, SEBI fee,
  18% GST, stamp duty - same model as the Go paper broker), and inspect the
  tearsheet: net/gross P&L, charges, win rate, profit factor, expectancy,
  Sharpe, Sortino, Calmar, max drawdown ₹/%, consecutive runs, equity and
  drawdown curves, and the trade ledger.
- **Forward (Paper)** - start a paper session; the strategy is re-evaluated on
  fresh candles and its target position is mirrored into a Dummy ₹ wallet with
  real charges. MIS positions are squared off at 15:15 IST.

## Data sources

| Source | Status | Used for |
| --- | --- | --- |
| BSE Bhavcopy (official daily CSV) | ✅ verified reachable | Full BSE universe + daily candles |
| NIFTY index constituent CSV (niftyindices.com) | ✅ verified reachable | NSE universe (NIFTY 500) |
| Yahoo Finance | ⚠️ free but rate-limited | Intraday candles when available |
| Broker gateway (`BROKER_GATEWAY_URL`) | plug-in | Real-time ticks/history |

All feeds sit behind one interface (`apps/web/src/server/feeds/`), so an NSE MCP
or broker adapter can be added without touching the app.

## Getting started

```bash
cd apps/web
npm install
npm run dev          # http://localhost:3000
```

Python is not required. Data lives in `apps/web/data/inditrade.db` (SQLite,
created automatically on first run; the stock universe is seeded from BSE/NSE on
first request).

### Configuration (environment)

| Variable | Purpose |
| --- | --- |
| `INDITRADE_DB_PATH` | SQLite file location (default `apps/web/data/inditrade.db`) |
| `INDITRADE_SESSION_SECRET` | HMAC secret for session cookies (dev fallback: generated once and stored in the DB) |
| `GOOGLE_CLIENT_ID` / `GOOGLE_CLIENT_SECRET` | Enables "Continue with Google" sign-in |
| `BROKER_GATEWAY_URL` / `BROKER_GATEWAY_TOKEN` | Optional broker feed plug-in |
| `FORWARD_TICK_SECONDS` | Paper engine tick interval (default 15s) |

Sign in with email/password or Google. Paper trading always starts with a
Dummy ₹ wallet; no real capital is involved.

## Auth

- Email/password with scrypt hashing and an HMAC-signed, httpOnly session cookie.
- Google OAuth2 (authorization code flow) when the Google client credentials are set.
- Every strategy, backtest and paper session is scoped to its user.

## Tests

```bash
cd apps/web
npm run typecheck   # tsc --noEmit
npm run lint        # eslint
npm run build       # next build
npm run test:e2e    # Playwright browser tests
```

## Design

The UI uses [Astryx](https://github.com/meta/astryx) (Meta's open-source design
system) for accessible primitives, with Tailwind CSS tokens for the dense
institutional dark theme. [Hallmark](https://github.com/Nutlope/hallmark) style
principles guide the visual polish, and
[21st.dev Magic MCP](https://github.com/21st-dev/magic-mcp) is wired for component
discovery when available in the agent environment.

## Deprecated services

The Step 1-6 `oms-go` (Go OMS: broker adapters, RMS, kill switch, reconciliation,
audit) and `quant-py` (FastAPI backtester) are kept for reference only; they are
not started by the app. Their full history is in this repository.
