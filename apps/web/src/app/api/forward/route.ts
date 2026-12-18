import { NextRequest } from "next/server";

import { listSessions, startSession } from "@/server/paper";
import { TIMEFRAMES, type Timeframe } from "@/server/feeds";
import { errorJson, json, requireUser } from "@/server/http";

export async function GET() {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  return json({ sessions: listSessions(user.id) });
}

export async function POST(req: NextRequest) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const body = (await req.json().catch(() => ({}))) as {
    strategy_id?: string;
    instrument_id?: number;
    timeframe?: string;
    capital?: string;
  };
  const instrumentId = Number(body.instrument_id);
  if (!body.strategy_id) return errorJson("strategy_id is required");
  if (!Number.isFinite(instrumentId) || instrumentId <= 0) return errorJson("instrument_id is required");
  const timeframe = (body.timeframe ?? "5m") as Timeframe;
  if (!TIMEFRAMES.includes(timeframe)) return errorJson(`timeframe must be one of ${TIMEFRAMES.join(", ")}`);
  const capital = body.capital ?? "100000";
  if (!(Number(capital) > 0)) return errorJson("capital must be positive");

  try {
    const id = startSession({
      userId: user.id,
      strategyId: body.strategy_id,
      instrumentId,
      timeframe,
      capital,
    });
    return json({ session_id: id, status: "RUNNING" }, 201);
  } catch (err) {
    return errorJson(err instanceof Error ? err.message : "could not start session", 422);
  }
}
