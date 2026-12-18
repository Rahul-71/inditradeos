import { NextRequest } from "next/server";

import { getDb } from "@/server/db";
import { errorJson, json, requireUser } from "@/server/http";

export async function GET(_req: NextRequest, { params }: { params: Promise<{ id: string }> }) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const { id } = await params;
  const row = getDb()
    .prepare("SELECT * FROM strategies WHERE id = ? AND user_id = ?")
    .get(id, user.id);
  if (!row) return errorJson("strategy not found", 404);
  return json({ strategy: row });
}

export async function PATCH(req: NextRequest, { params }: { params: Promise<{ id: string }> }) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const { id } = await params;
  const body = (await req.json().catch(() => ({}))) as { name?: string; pine_source?: string };
  const db = getDb();
  const existing = db
    .prepare("SELECT id FROM strategies WHERE id = ? AND user_id = ?")
    .get(id, user.id);
  if (!existing) return errorJson("strategy not found", 404);
  db.prepare(
    `UPDATE strategies SET
       name = COALESCE(?, name),
       pine_source = COALESCE(?, pine_source),
       updated_at = ?
     WHERE id = ? AND user_id = ?`,
  ).run(
    body.name ? body.name.slice(0, 120) : null,
    body.pine_source ?? null,
    new Date().toISOString(),
    id,
    user.id,
  );
  const row = db.prepare("SELECT * FROM strategies WHERE id = ?").get(id);
  return json({ strategy: row });
}

export async function DELETE(_req: NextRequest, { params }: { params: Promise<{ id: string }> }) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const { id } = await params;
  const tag = getDb()
    .prepare("DELETE FROM strategies WHERE id = ? AND user_id = ?")
    .run(id, user.id);
  if (tag.changes === 0) return errorJson("strategy not found", 404);
  return json({ ok: true });
}
