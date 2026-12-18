import { NextRequest } from "next/server";

import { getCandles, getInstrument, type Timeframe } from "@/server/feeds";
import { errorJson, json, requireUser } from "@/server/http";
import { PineError, runPine } from "@/server/pine";

// POST /api/strategies/validate
// Body: { pine_source, instrument_id, timeframe }
// Runs the Pine script over recent candles and returns plot series (for chart
// overlays), warnings and strategy summary.
export async function POST(req: NextRequest) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);

  const body = (await req.json().catch(() => ({}))) as {
    pine_source?: string;
    instrument_id?: number;
    timeframe?: string;
  };
  const source = body.pine_source ?? "";
  if (!source.trim()) return errorJson("pine_source is required");
  const instrumentId = Number(body.instrument_id);
  if (!Number.isFinite(instrumentId) || instrumentId <= 0) return errorJson("instrument_id is required");
  const timeframe = (body.timeframe ?? "1D") as Timeframe;

  const instrument = getInstrument(instrumentId);
  if (!instrument) return errorJson("instrument not found", 404);

  const to = Math.floor(Date.now() / 1000);
  const from = to - 120 * 86400;
  try {
    const { candles, source: dataSource } = await getCandles(instrument, timeframe, from, to);
    const result = await runPine(source, candles);
    return json({
      ok: true,
      isStrategy: result.isStrategy,
      warnings: result.warnings,
      plots: result.plots,
      tradeCount: result.trades.length,
      pineMetrics: result.pineMetrics,
      candleCount: candles.length,
      dataSource,
    });
  } catch (err) {
    if (err instanceof PineError) return json({ ok: false, error: err.message }, 422);
    return errorJson(err instanceof Error ? err.message : "validation failed", 502);
  }
}
