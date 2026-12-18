import { NextRequest } from "next/server";

import { tickAll } from "@/server/engine";
import { sessionDetail, stopSession } from "@/server/paper";
import { errorJson, json, requireUser } from "@/server/http";

export async function GET(_req: NextRequest, { params }: { params: Promise<{ id: string }> }) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const { id } = await params;
  const detail = sessionDetail(id, user.id);
  if (!detail) return errorJson("session not found", 404);
  return json({ session: detail });
}

// POST forces an immediate engine tick (useful right after starting).
export async function POST(_req: NextRequest, { params }: { params: Promise<{ id: string }> }) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const { id } = await params;
  const detail = sessionDetail(id, user.id);
  if (!detail) return errorJson("session not found", 404);
  const tick = await tickAll();
  return json({ tick, session: sessionDetail(id, user.id) });
}

export async function DELETE(_req: NextRequest, { params }: { params: Promise<{ id: string }> }) {
  const user = await requireUser();
  if (!user) return errorJson("unauthorized", 401);
  const { id } = await params;
  if (!stopSession(id, user.id)) return errorJson("session not found or not running", 404);
  return json({ ok: true, status: "STOPPED" });
}
