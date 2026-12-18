import { NextRequest } from "next/server";

import { loadRun } from "@/server/backtest";
import { errorJson, json, requireUser } from "@/server/http";

export async function GET(_req: NextRequest, { params }: { params: Promise<{ id: string }> }) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const { id } = await params;
  const run = loadRun(id, user.id);
  if (!run) return errorJson("backtest not found", 404);
  return json({ run });
}
