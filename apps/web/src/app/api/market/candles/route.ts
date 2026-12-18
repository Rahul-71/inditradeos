import { NextRequest } from "next/server";

import { getCandles, getInstrument, TIMEFRAMES, type Timeframe } from "@/server/feeds";
import { errorJson, json } from "@/server/http";

export async function GET(req: NextRequest) {
  const params = req.nextUrl.searchParams;
  const instrumentId = Number(params.get("instrument_id"));
  const timeframe = (params.get("timeframe") ?? "1D") as Timeframe;
  const days = Math.min(730, Math.max(1, Number(params.get("days") ?? 60)));

  if (!Number.isFinite(instrumentId) || instrumentId <= 0) return errorJson("instrument_id is required");
  if (!TIMEFRAMES.includes(timeframe)) return errorJson(`timeframe must be one of ${TIMEFRAMES.join(", ")}`);

  const instrument = getInstrument(instrumentId);
  if (!instrument) return errorJson("instrument not found", 404);

  const to = Math.floor(Date.now() / 1000);
  const from = to - days * 86400;
  try {
    const result = await getCandles(instrument, timeframe, from, to);
    return json({
      instrument,
      timeframe,
      source: result.source,
      note: result.note ?? null,
      candles: result.candles,
    });
  } catch (err) {
    return errorJson(err instanceof Error ? err.message : "candle fetch failed", 502);
  }
}
