import { expect, test, type Page } from "@playwright/test";

// Collect browser console errors; the terminal must render cleanly.
function trackConsoleErrors(page: Page): string[] {
  const errors: string[] = [];
  page.on("console", (msg) => {
    if (msg.type() === "error") errors.push(msg.text());
  });
  page.on("pageerror", (err) => errors.push(err.message));
  return errors;
}

const ACCOUNT = {
  id: "11111111-1111-1111-1111-111111111111",
  user_id: "00000000-0000-0000-0000-000000000001",
  name: "Paper Trading (Dummy ₹)",
  mode: "PAPER",
  broker: "PAPER",
  is_active: true,
  is_default: true,
  cash_balance: "512340.5000",
  blocked_margin: "42310.0000",
  realized_pnl: "8450.2500",
  charges_paid: "312.4000",
  day_start_equity: "500000.0000",
};

const POSITION = {
  instrument_id: 1,
  symbol: "RELIANCE",
  exchange: "NSE",
  instrument_type: "EQ",
  product_type: "MIS",
  trade_date: "2026-12-18",
  net_quantity: 25,
  avg_price: "2840.5000",
  last_price: "2856.2000",
  realized_pnl: "0.0000",
  unrealized_pnl: "392.5000",
  margin_blocked: "14202.5000",
};

const ORDER = {
  id: "aaaa1111-1111-1111-1111-111111111111",
  instrument_id: 1,
  symbol: "RELIANCE",
  side: "BUY",
  order_type: "LIMIT",
  product_type: "MIS",
  quantity: 25,
  filled_quantity: 25,
  price: "2840.5000",
  trigger_price: "0",
  protection_price: "0",
  average_fill_price: "2840.5000",
  status: "FILLED",
  source: "TERMINAL",
  reject_reason: "",
  created_at: new Date(Date.now() - 3_600_000).toISOString(),
  client_order_id: "WEB-demo-1",
};

const INSTRUMENTS = [
  { id: 1, exchange: "NSE", symbol: "RELIANCE", instrument_type: "EQ", lot_size: 1, tick_size: "0.0500", underlying: "", expiry: "", strike: "0", option_type: "" },
  { id: 2, exchange: "NFO", symbol: "NIFTY2612225000CE", instrument_type: "CE", lot_size: 50, tick_size: "0.0500", underlying: "NIFTY", expiry: "2026-12-24", strike: "25000", option_type: "CE" },
];

const EQUITY = Array.from({ length: 40 }, (_, i) => {
  const equity = 500000 + i * 120 - (i > 20 ? (i - 20) * 300 : 0);
  return {
    seq: i,
    ts: new Date(Date.now() - (40 - i) * 86_400_000).toISOString(),
    equity: equity.toFixed(4),
    cash: equity.toFixed(4),
    drawdown: (i > 20 ? (i - 20) * 300 : 0).toFixed(4),
    drawdown_pct: (i > 20 ? ((i - 20) * 300) / 5600 : 0).toFixed(4),
  };
});

const BACKTEST = {
  run_id: "123e4567-e89b-12d3-a456-426614174000",
  status: "COMPLETED",
  metrics: {
    total_return: "4820.5000",
    total_return_pct: "0.9641",
    cagr_pct: "18.24000000",
    sharpe: "1.42000000",
    sortino: "2.01000000",
    max_drawdown: "1560.0000",
    max_drawdown_pct: "0.3120",
    win_rate_pct: "58.3333",
    profit_factor: "1.8421",
    total_trades: 12,
    winning_trades: 7,
    losing_trades: 5,
    total_charges: "240.0000",
    final_equity: "504820.5000",
    expectancy: "401.7083",
    calmar: "1.12000000",
    max_consecutive_wins: 3,
    max_consecutive_losses: 2,
  },
  equity_curve: EQUITY,
  trades: Array.from({ length: 12 }, (_, i) => {
    const gross = i % 3 === 0 ? -220.5 : 180.25;
    return {
      trade_no: i + 1,
      direction: "LONG",
      quantity: 10,
      entry_time: new Date(Date.now() - (12 - i) * 86_400_000).toISOString(),
      entry_price: "100.0000",
      exit_time: new Date(Date.now() - (12 - i) * 86_400_000 + 3_600_000).toISOString(),
      exit_price: "101.8025",
      gross_pnl: gross.toFixed(4),
      charges: "20.0000",
      net_pnl: (gross - 20).toFixed(4),
    };
  }),
};

async function mockBackend(page: Page) {
  await page.route("**/api/oms/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/oms", "");
    const json = (body: unknown) =>
      route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) });

    if (path.startsWith("/v1/accounts")) return json({ accounts: [ACCOUNT] });
    if (path.startsWith("/v1/positions")) return json({ positions: [POSITION] });
    if (path.startsWith("/v1/orders") && req.method() === "POST")
      return json({
        orders: [{ id: "new-1", client_order_id: "WEB-1", broker_order_id: "BRK-1", status: "OPEN", quantity: 5 }],
        rejected: false,
        reject_reason: "",
        correlation_id: "corr-1",
        rms_code: "APPROVED",
      });
    if (path.startsWith("/v1/orders")) return json({ orders: [ORDER] });
    if (path.startsWith("/v1/trades"))
      return json({
        trades: [
          {
            id: "cccc3333-3333-3333-3333-333333333333",
            order_id: ORDER.id,
            symbol: "RELIANCE",
            side: "BUY",
            quantity: 25,
            price: "2840.5000",
            gross_value: "71012.5000",
            total_charges: "38.4200",
            net_cash_flow: "-71050.9200",
            filled_at: new Date().toISOString(),
          },
        ],
      });
    if (path.startsWith("/v1/ledger"))
      return json({
        entries: [
          {
            id: 1,
            entry_type: "OPENING_BALANCE",
            amount: "500000.0000",
            balance_after: "500000.0000",
            description: "Paper account opening",
            created_at: new Date().toISOString(),
          },
        ],
      });
    if (path.startsWith("/v1/instruments/search")) return json({ instruments: INSTRUMENTS });
    if (path.startsWith("/v1/rms"))
      return json({
        account_id: ACCOUNT.id,
        max_daily_loss_amount: "10000.0000",
        max_daily_loss_pct: "2.0000",
        max_open_positions: 5,
        max_capital_per_trade: "100000.0000",
        auto_square_off_enabled: true,
        auto_square_off_time: "15:15:00",
      });
    if (path.startsWith("/v1/killswitch") && req.method() === "POST")
      return json({ status: "activated", scope: "user" });
    if (path.startsWith("/v1/killswitch"))
      return json({ user: { is_active: false, reason: null, activated_at: null }, accounts: [] });
    if (path.startsWith("/v1/strategies")) return json({ strategies: [] });
    if (path.startsWith("/v1/broker-connections")) return json({ connections: [] });
    return json({});
  });

  await page.route("**/api/quant/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/quant", "");
    const json = (body: unknown) =>
      route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(body) });
    if (path.includes("/templates/")) {
      return json({
        name: "ema_crossover",
        instrument_type: "EQ",
        product_type: "MIS",
        exchange: "NSE",
        timeframe: "15m",
        indicators: [
          { kind: "EMA", period: 20, column: "close" },
          { kind: "EMA", period: 50, column: "close" },
        ],
        entry_conditions: [{ kind: "CROSSES_ABOVE", left: "ema_20", right: "ema_50" }],
        exit_conditions: [{ kind: "CROSSES_BELOW", left: "ema_20", right: "ema_50" }],
        exits: { stop_loss_pct: "2.0", target_pct: "4.0" },
        position_sizing: { kind: "PCT_CAPITAL", value: "10" },
        slippage_bps: 5,
        mis_square_off: true,
      });
    }
    if (path.startsWith("/v1/backtests")) return json(BACKTEST);
    if (path.includes("/parse-pine"))
      return json({
        strategy_dsl: { name: "pine_converted", indicators: [{ kind: "EMA", period: 10 }] },
        warnings: [],
        unsupported: [],
      });
    return json({ templates: ["ema_crossover", "supertrend_trend", "vwap_rsi_reversion"] });
  });
}

test.describe("terminal", () => {
  test("chart renders without console errors", async ({ page }) => {
    const errors = trackConsoleErrors(page);
    await mockBackend(page);
    await page.goto("/terminal");
    await expect(page.getByTestId("price-chart")).toBeVisible();
    await expect(page.getByTestId("price-chart").locator("canvas").first()).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("mtm-header")).toBeVisible();
    await expect(page.getByTestId("bottom-dock")).toBeVisible();
    expect(errors).toEqual([]);
  });

  test("paper/live mode toggle works", async ({ page }) => {
    await mockBackend(page);
    await page.goto("/terminal");
    const switcher = page.getByTestId("mode-switcher");
    await expect(switcher).toBeVisible();
    await expect(switcher.getByRole("button", { name: /PAPER/ })).toHaveAttribute("aria-pressed", "true");

    await switcher.getByRole("button", { name: "LIVE" }).click();
    await expect(switcher.getByRole("button", { name: "LIVE" })).toHaveAttribute("aria-pressed", "true");
    await expect(page.getByText("LIVE MODE")).toBeVisible();

    await switcher.getByRole("button", { name: /PAPER/ }).click();
    await expect(switcher.getByRole("button", { name: /PAPER/ })).toHaveAttribute("aria-pressed", "true");
  });

  test("order ticket submits a paper order", async ({ page }) => {
    await mockBackend(page);
    await page.goto("/terminal");
    await expect(page.getByTestId("order-ticket")).toBeVisible();

    await page.getByTestId("instrument-search").fill("RELIANCE");
    await page.getByTestId("qty-input").fill("5");
    await page.getByTestId("side-buy").click();
    await page.getByTestId("submit-order").click();

    await expect(page.getByTestId("order-result")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("order-result")).toContainText("Accepted");
  });

  test("kill switch confirmation modal triggers cleanly", async ({ page }) => {
    await mockBackend(page);
    await page.goto("/terminal");
    await page.getByTestId("kill-switch-button").click();
    await expect(page.getByTestId("kill-switch-dialog")).toBeVisible();

    await page.getByTestId("kill-continue").click();
    const confirm = page.getByTestId("kill-confirm-input");
    await expect(confirm).toBeVisible();
    await expect(page.getByTestId("kill-activate")).toBeDisabled();
    await confirm.fill("PANIC");
    await expect(page.getByTestId("kill-activate")).toBeEnabled();
    await page.getByTestId("kill-activate").click();

    await expect(page.getByTestId("kill-result")).toBeVisible({ timeout: 15_000 });
    await expect(page.getByTestId("kill-result")).toContainText("activated");
  });
});

test.describe("backtests", () => {
  test("dashboard renders a tearsheet", async ({ page }) => {
    await mockBackend(page);
    await page.goto("/backtests");
    await expect(page.getByRole("heading", { name: /Backtest/ })).toBeVisible();
    await page.getByTestId("run-backtest").click();

    await expect(page.getByTestId("tearsheet-kpis")).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId("equity-chart")).toBeVisible();
    await expect(page.getByTestId("trade-ledger")).toBeVisible();
    await expect(page.getByTestId("tearsheet-kpis")).toContainText("Net P&L");
    await expect(page.getByTestId("tearsheet-kpis")).toContainText("Max Drawdown");
  });
});

test.describe("strategies", () => {
  test("webhook generator and Pine converter render", async ({ page }) => {
    await mockBackend(page);
    await page.goto("/strategies");
    await expect(page.getByTestId("webhook-url")).toBeVisible();
    await expect(page.getByTestId("alert-template")).toContainText("{{strategy.order.action}}");

    await page.getByTestId("auth-hmac").click();
    await expect(page.getByTestId("alert-template")).not.toContainText('"token"');
  });
});
