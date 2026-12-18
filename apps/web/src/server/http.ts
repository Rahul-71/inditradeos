import { NextResponse } from "next/server";

import { getSessionUser, type SessionUser } from "./auth";

export function json(body: unknown, status = 200): NextResponse {
  return NextResponse.json(body, { status });
}

export function errorJson(message: string, status = 400): NextResponse {
  return NextResponse.json({ error: message }, { status });
}

// requireUser returns the session user or null (caller returns 401).
export async function requireUser(): Promise<SessionUser | null> {
  return getSessionUser();
}

export function parseIdList(raw: string | null): number[] {
  if (!raw) return [];
  return raw
    .split(",")
    .map((s) => Number(s.trim()))
    .filter((n) => Number.isFinite(n) && n > 0);
}
