# Handoff - Step 6 makeover (paused 2026-12-19)

## Where we are

The OMS-heavy app was replaced by a single, simple Next.js full-stack app in
`apps/web` (SQLite + PineTS + bhavcopy/NSE market data + paper forward trading).
The old `services/oms-go` and `services/quant-py` remain in the tree as deprecated
references (they are not part of the new app).

## Verified working (manually, against real data)

- BSE bhavcopy ingest: 5,126 BSE instruments + daily OHLCV; NSE NIFTY 500 list: 500 symbols.
- 180-day daily backfill for a symbol (~30s first time, cached afterwards).
- Email/password auth (scrypt + signed session cookie) and per-user strategies.
- Real Pine execution via PineTS: plots (`Fast EMA`, `Slow EMA`) and strategy metrics.
- Backtest: 3 trades, Indian charges (₹39.09), full metrics, persisted to SQLite.
- Forward paper session: BUY 5 @ 1245.75 mirroring `strategy.position_size`, charges,
  ledger; second tick does not duplicate the position.
- TradingView webhook: accepted SELL closes the paper position, duplicates suppressed
  by idempotency key, bad token returns 401.

## Where I halted

I was fixing an E2E failure: the backtest page defaulted to an instrument with only
stale candles (`07ABB`). I changed instrument search ranking to prefer symbols with
candles in the **last 10 days** (`src/server/feeds/index.ts`, `searchInstruments`),
rebuilt and restarted the server. The re-run of the Playwright journey test has
**not** happened yet.

## Next steps (tomorrow)

1. `cd apps/web && npx playwright test` - confirm the full journey test passes.
2. `npm run typecheck && npm run lint && npm run build` - final clean pass.
3. Add `DEPRECATED.md` notes for `services/oms-go` and `services/quant-py`.
4. Commit and push.

## Environment notes

- Dev server started detached: `nohup npm run start` (logs in `/tmp/inditrade-web2.log`).
- SQLite file: `apps/web/data/inditrade.db` (gitignored).
- Yahoo Finance is rate-limited from this machine; BSE bhavcopy and the NIFTY 500
  CSV are the dependable free sources. A broker gateway can be plugged in via
  `BROKER_GATEWAY_URL`.
- PineTS is AGPL-3.0 licensed (personal use fine; commercial use needs their license).
