import crypto from "node:crypto";
import { NextRequest } from "next/server";

import { getDb } from "@/server/db";
import { applyExternalOrder } from "@/server/paper";

// TradingView alert receiver. The URL token authenticates the caller; the
// Redis-style idempotency lock is the DB unique (endpoint, idempotency_key).
export async function POST(req: NextRequest, { params }: { params: Promise<{ token: string }> }) {
  const { token } = await params;
  const tokenHash = crypto.createHash("sha256").update(token).digest("hex");
  const db = getDb();
  const endpoint = db
    .prepare("SELECT id, strategy_id, user_id FROM webhook_endpoints WHERE token_hash = ?")
    .get(tokenHash) as { id: string; strategy_id: string; user_id: string } | undefined;
  if (!endpoint) {
    return Response.json({ status: "rejected", error: "invalid token" }, { status: 401 });
  }

  const raw = await req.text();
  let payload: Record<string, unknown> = {};
  try {
    payload = JSON.parse(raw) as Record<string, unknown>;
  } catch {
    return Response.json({ status: "rejected", error: "payload must be JSON" }, { status: 400 });
  }

  const idem =
    req.headers.get("X-Idempotency-Key") ??
    (typeof payload.idempotency_key === "string" ? payload.idempotency_key : "") ??
    "";
  const idemKey = idem || crypto.createHash("sha256").update(raw).digest("hex");

  let deliveryId: number;
  try {
    const info = db
      .prepare(
        "INSERT INTO webhook_deliveries (endpoint_id, idempotency_key, payload, status, created_at) VALUES (?, ?, ?, 'PROCESSING', ?)",
      )
      .run(endpoint.id, idemKey, raw.slice(0, 10_000), new Date().toISOString());
    deliveryId = Number(info.lastInsertRowid);
  } catch {
    return Response.json({ status: "duplicate" });
  }

  try {
    const action = String(payload.action ?? "").toUpperCase();
    const side = action === "BUY" || action === "SELL" ? action : null;
    const quantity = Number(payload.quantity ?? 0);
    if (!side || !(quantity > 0)) {
      db.prepare("UPDATE webhook_deliveries SET status = 'REJECTED' WHERE id = ?").run(deliveryId);
      return Response.json({ status: "rejected", error: "action (BUY/SELL) and quantity are required" }, { status: 422 });
    }
    const session = db
      .prepare(
        "SELECT id FROM forward_sessions WHERE strategy_id = ? AND status = 'RUNNING' ORDER BY started_at LIMIT 1",
      )
      .get(endpoint.strategy_id) as { id: string } | undefined;
    if (!session) {
      db.prepare("UPDATE webhook_deliveries SET status = 'ACCEPTED' WHERE id = ?").run(deliveryId);
      return Response.json({ status: "accepted", note: "no running paper session; signal stored only" });
    }
    await applyExternalOrder(session.id, side, quantity, "WEBHOOK");
    db.prepare("UPDATE webhook_deliveries SET status = 'ACCEPTED' WHERE id = ?").run(deliveryId);
    return Response.json({ status: "accepted", session_id: session.id });
  } catch (err) {
    db.prepare("UPDATE webhook_deliveries SET status = 'FAILED' WHERE id = ?").run(deliveryId);
    return Response.json(
      { status: "failed", error: err instanceof Error ? err.message : "webhook processing failed" },
      { status: 500 },
    );
  }
}
