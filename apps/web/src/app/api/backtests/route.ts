import { NextRequest } from "next/server";

import { getDb } from "@/server/db";
import {
  executeBacktest,
  failRun,
  finishRun,
  insertRun,
  type BacktestParams,
} from "@/server/backtest";
import { TIMEFRAMES, type Timeframe } from "@/server/feeds";
import { errorJson, json, requireUser } from "@/server/http";

function dateToTs(date: string, endOfDay = false): number {
  const iso = `${date}T${endOfDay ? "23:59:59" : "00:00:00"}+05:30`;
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) throw new Error(`invalid date ${date}`);
  return Math.floor(ms / 1000);
}

export async function GET() {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const rows = getDb()
    .prepare(
      `SELECT r.id, r.timeframe, r.start_ts, r.end_ts, r.initial_capital, r.status,
              r.metrics_json, r.error, r.created_at, s.name AS strategy_name,
              i.symbol, i.exchange
       FROM backtest_runs r
       JOIN strategies s ON s.id = r.strategy_id
       JOIN instruments i ON i.id = r.instrument_id
       WHERE r.user_id = ?
       ORDER BY r.created_at DESC LIMIT 50`,
    )
    .all(user.id);
  return json({ runs: rows });
}

export async function POST(req: NextRequest) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const body = (await req.json().catch(() => ({}))) as {
    strategy_id?: string;
    instrument_id?: number;
    timeframe?: string;
    start_date?: string;
    end_date?: string;
    initial_capital?: string;
    product?: "MIS" | "CNC" | "NRML";
  };

  const strategyId = body.strategy_id ?? "";
  const instrumentId = Number(body.instrument_id);
  const timeframe = (body.timeframe ?? "1D") as Timeframe;
  if (!strategyId) return errorJson("strategy_id is required");
  if (!Number.isFinite(instrumentId) || instrumentId <= 0) return errorJson("instrument_id is required");
  if (!TIMEFRAMES.includes(timeframe)) return errorJson(`timeframe must be one of ${TIMEFRAMES.join(", ")}`);
  if (!body.start_date || !body.end_date) return errorJson("start_date and end_date are required");
  const capital = body.initial_capital ?? "100000";
  if (!(Number(capital) > 0)) return errorJson("initial_capital must be positive");

  const strategy = getDb()
    .prepare("SELECT pine_source FROM strategies WHERE id = ? AND user_id = ?")
    .get(strategyId, user.id) as { pine_source: string } | undefined;
  if (!strategy) return errorJson("strategy not found", 404);

  let startTs: number;
  let endTs: number;
  try {
    startTs = dateToTs(body.start_date);
    endTs = dateToTs(body.end_date, true);
  } catch (err) {
    return errorJson(err instanceof Error ? err.message : "invalid dates");
  }
  if (endTs <= startTs) return errorJson("end_date must be after start_date");

  const params: BacktestParams = { product: body.product ?? "MIS" };
  const runId = insertRun({
    userId: user.id,
    strategyId,
    instrumentId,
    timeframe,
    startTs,
    endTs,
    initialCapital: capital,
    params,
  });

  try {
    const result = await executeBacktest(
      instrumentId, timeframe, strategy.pine_source, startTs, endTs, capital, params,
    );
    finishRun(runId, result);
    return json({ run_id: runId, status: "COMPLETED", ...result });
  } catch (err) {
    const message = err instanceof Error ? err.message : "backtest failed";
    failRun(runId, message);
    return json({ run_id: runId, status: "FAILED", error: message }, 422);
  }
}
