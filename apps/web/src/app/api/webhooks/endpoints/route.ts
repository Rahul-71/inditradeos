import crypto from "node:crypto";
import { NextRequest } from "next/server";

import { getDb } from "@/server/db";
import { errorJson, json, requireUser } from "@/server/http";

export async function GET() {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const rows = getDb()
    .prepare(
      `SELECT e.id, e.strategy_id, e.mode, e.created_at, s.name AS strategy_name
       FROM webhook_endpoints e JOIN strategies s ON s.id = e.strategy_id
       WHERE e.user_id = ? ORDER BY e.created_at DESC`,
    )
    .all(user.id);
  return json({ endpoints: rows });
}

export async function POST(req: NextRequest) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const body = (await req.json().catch(() => ({}))) as { strategy_id?: string; mode?: string };
  const strategyId = body.strategy_id ?? "";
  const mode = body.mode === "hmac" ? "hmac" : "native";
  const db = getDb();
  const strategy = db
    .prepare("SELECT id FROM strategies WHERE id = ? AND user_id = ?")
    .get(strategyId, user.id);
  if (!strategy) return errorJson("strategy not found", 404);

  const token = crypto.randomBytes(24).toString("hex");
  const tokenHash = crypto.createHash("sha256").update(token).digest("hex");
  const id = crypto.randomUUID();
  db.prepare(
    "INSERT INTO webhook_endpoints (id, user_id, strategy_id, token_hash, mode, created_at) VALUES (?, ?, ?, ?, ?, ?)",
  ).run(id, user.id, strategyId, tokenHash, mode, new Date().toISOString());

  // The plaintext token is returned exactly once.
  return json(
    {
      endpoint: { id, strategy_id: strategyId, mode },
      token,
      url_path: `/api/webhooks/tradingview/${token}`,
    },
    201,
  );
}
