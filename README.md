# IndiTradeOS

Algorithmic trading platform for Indian markets (NSE / BSE / NFO / MCX).

```
infra/                 Docker Compose infrastructure (PostgreSQL+TimescaleDB, Redis, Nginx)
services/oms-go/       Order management, RMS, brokers, webhooks, kill switch, audit (Go)
services/quant-py/     Backtesting engine and tearsheet API (Python / FastAPI)
apps/web/              Next.js 15 trading terminal (TypeScript)
```

## Prerequisites

- Docker Desktop
- Go 1.24+
- Python 3.12+
- Node.js 22+

## 1. Infrastructure

```bash
cd infra
cp .env.example .env          # set strong POSTGRES_PASSWORD / REDIS_PASSWORD
docker compose up -d
docker compose logs -f postgres   # wait for "database system is ready"
```

The schema in `services/oms-go/migrations/001_init.sql` is applied automatically on
first boot of the PostgreSQL volume.

## 2. oms-go (order management API, default :8080)

```bash
cd services/oms-go
export OMS_DATABASE_URL='postgres://inditrade:<password>@127.0.0.1:5432/inditrade?sslmode=disable'
export OMS_REDIS_ADDR='127.0.0.1:6379'
export OMS_REDIS_PASSWORD='<password>'
export OMS_VAULT_KEYS="1:$(openssl rand -base64 32)"
export OMS_VAULT_ACTIVE_KEY_VERSION=1
# Optional: OMS_API_TOKEN=<token>  OMS_WEB_ALLOWED_ORIGINS=http://localhost:3000
go run ./cmd/oms
```

Without a published PostgreSQL port, run it inside the Compose network or add a
port mapping for local development.

## 3. quant-py (backtesting API, default :8000)

```bash
cd services/quant-py
python3 -m venv .venv && source .venv/bin/activate
pip install -e ".[dev]"
export QUANT_PY_DATABASE_URL='postgres://inditrade:<password>@127.0.0.1:5432/inditrade?sslmode=disable'
uvicorn app.main:app --host 0.0.0.0 --port 8000
```

## 4. apps/web (trading terminal, default :3000)

```bash
cd apps/web
npm install
npm run dev        # or: npm run build && npm run start
```

Backend URLs are rewrites configured in `next.config.ts`:

| Env | Default | Purpose |
| --- | --- | --- |
| `OMS_API_URL` | `http://127.0.0.1:8080` | oms-go API (`/api/oms/*`) |
| `QUANT_API_URL` | `http://127.0.0.1:8000` | quant-py API (`/api/quant/*`) |
| `NEXT_PUBLIC_OMS_WS_URL` | unset | Live market feed; unset → demo candles |

The terminal is fully usable in demo mode: if the backends are unreachable the UI
falls back to deterministic demo data (clearly badged `DEMO DATA`).

## Views

- `/terminal` – candlestick chart, order ticket, MTM header, positions / open orders /
  tradebook / Dummy ₹ ledger dock.
- `/brokers` – Kite Connect v3 and DhanHQ v2 connection cards, encrypted credential
  form, morning token sync.
- `/strategies` – webhook generator (native / HMAC), Pine-to-DSL converter, strategy
  enable/pause list.
- `/backtests` – run a backtest on quant-py and inspect the tearsheet (KPI cards,
  equity & drawdown curves, sortable trade ledger).
- `/risk` – kill switch and pre-trade RMS limits (daily loss ₹/%, open positions,
  capital per trade, MIS auto square-off).

## Tests

```bash
# Go (needs OMS_TEST_DATABASE_URL and OMS_TEST_REDIS_ADDR)
cd services/oms-go
OMS_TEST_DATABASE_URL='postgres://...' OMS_TEST_REDIS_ADDR=127.0.0.1:6379 go test -race -p 1 ./...

# Python
cd services/quant-py && pytest

# Web (typecheck, lint, build, browser checks)
cd apps/web
npm run typecheck && npm run lint && npm run build && npm run test:e2e
```

## Safety model

- All money/price math uses exact decimals (`shopspring/decimal`, Python `Decimal`,
  PostgreSQL `NUMERIC`).
- Broker credentials are AES-256-GCM encrypted with AAD binding; the master key comes
  from the environment only.
- Every live order passes pre-trade RMS inside one transaction before dispatch.
- Egress to brokers is capped at 8 OPS per broker/exchange (SEBI limit is 10).
- The kill switch cancels open orders and squares off MIS positions immediately.
- A persistent PAPER / LIVE badge makes the trading mode unmistakable.
