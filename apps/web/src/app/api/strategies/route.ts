import { NextRequest } from "next/server";

import { getDb } from "@/server/db";
import { errorJson, json, requireUser } from "@/server/http";

export async function GET() {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const rows = getDb()
    .prepare(
      `SELECT id, name, pine_source, created_at, updated_at
       FROM strategies WHERE user_id = ? ORDER BY created_at DESC`,
    )
    .all(user.id);
  return json({ strategies: rows });
}

export async function POST(req: NextRequest) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const body = (await req.json().catch(() => ({}))) as { name?: string; pine_source?: string };
  const name = (body.name ?? "").trim();
  const source = body.pine_source ?? "";
  if (!name) return errorJson("name is required");
  if (!source.trim()) return errorJson("pine_source is required");

  const id = crypto.randomUUID();
  const now = new Date().toISOString();
  getDb()
    .prepare(
      "INSERT INTO strategies (id, user_id, name, pine_source, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
    )
    .run(id, user.id, name.slice(0, 120), source, now, now);
  return json({ strategy: { id, name, pine_source: source, created_at: now, updated_at: now } }, 201);
}
