import { expect, test, type Page } from "@playwright/test";

function trackConsoleErrors(page: Page): string[] {
  const errors: string[] = [];
  page.on("console", (msg) => {
    if (msg.type() === "error") errors.push(msg.text());
  });
  page.on("pageerror", (err) => errors.push(err.message));
  return errors;
}

test("login page renders both auth modes", async ({ page }) => {
  await page.goto("/login");
  await expect(page.getByRole("button", { name: "Sign in", exact: true }).first()).toBeVisible();
  await expect(page.getByRole("button", { name: "Sign up", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: /Continue with Google/ })).toBeVisible();
});

test("market chart renders without console errors", async ({ page }) => {
  const errors = trackConsoleErrors(page);
  await page.goto("/market");
  await expect(page.getByText("IndiTradeOS")).toBeVisible();
  await expect(page.getByTestId("price-chart")).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId("price-chart").locator("canvas").first()).toBeVisible({ timeout: 30_000 });
  expect(errors).toEqual([]);
});

test("full journey: sign up, strategy, validate, backtest, forward", async ({ page }) => {
  test.setTimeout(240_000);
  const errors = trackConsoleErrors(page);
  const email = `e2e-${Date.now()}@inditrade.local`;

  // --- Sign up ---
  await page.goto("/login");
  await page.getByRole("button", { name: "Sign up", exact: true }).click();
  await page.getByPlaceholder("Rahul").fill("E2E Trader");
  await page.getByPlaceholder("you@example.com").fill(email);
  await page.getByPlaceholder("At least 8 characters").fill("e2e-password-123");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page).toHaveURL(/\/market/, { timeout: 30_000 });

  // --- Create + validate a strategy (runs real PineTS) ---
  await page.goto("/strategies");
  await page.getByRole("button", { name: /New strategy/ }).click();
  await page.getByTestId("pine-editor").fill(`//@version=6
strategy("E2E EMA", overlay=true, initial_capital=100000, default_qty_type=strategy.fixed, default_qty_value=5)
fast = ta.ema(close, 9)
slow = ta.ema(close, 21)
plot(fast, "Fast EMA", color=color.blue)
plot(slow, "Slow EMA", color=color.orange)
if ta.crossover(fast, slow)
    strategy.entry("Long", strategy.long)
if ta.crossunder(fast, slow)
    strategy.close("Long")`);
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await page.getByRole("button", { name: /Validate & preview/ }).click();
  await expect(page.getByText("Indicators on chart")).toBeVisible({ timeout: 120_000 });
  await expect(page.getByText("Fast EMA", { exact: true })).toBeVisible();
  await expect(page.getByText("Slow EMA", { exact: true })).toBeVisible();

  // --- Backtest ---
  await page.goto("/backtest");
  await page.getByRole("button", { name: "Run backtest" }).click();
  await expect(page.getByTestId("tearsheet-kpis")).toBeVisible({ timeout: 120_000 });
  await expect(page.getByTestId("tearsheet-kpis")).toContainText("Net P&L");
  await expect(page.getByTestId("equity-chart")).toBeVisible();
  await expect(page.getByTestId("trade-ledger")).toBeVisible();

  // --- Forward (paper) session ---
  await page.goto("/forward");
  await page.getByRole("button", { name: "Start session" }).click();
  await expect(page.getByText("Sessions")).toBeVisible();
  const sessionButton = page.locator("button", { hasText: "RUNNING" }).first();
  await expect(sessionButton).toBeVisible({ timeout: 30_000 });
  await sessionButton.click();
  await page.getByRole("button", { name: /Tick now/ }).click();
  await expect(page.getByText(/Tick: processed/)).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("Dummy ₹ ledger")).toBeVisible();

  expect(errors).toEqual([]);
});
