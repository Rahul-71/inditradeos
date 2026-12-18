import { NextRequest } from "next/server";

import { findUserByEmail, setSessionCookie, verifyPassword } from "@/server/auth";
import { errorJson, json } from "@/server/http";
import { getDb } from "@/server/db";

export async function POST(req: NextRequest) {
  const body = (await req.json().catch(() => ({}))) as { email?: string; password?: string };
  const email = (body.email ?? "").trim().toLowerCase();
  const password = body.password ?? "";
  if (!email || !password) return errorJson("email and password are required");

  const found = findUserByEmail(email);
  if (!found || !verifyPassword(password, found.password_hash)) {
    return errorJson("invalid email or password", 401);
  }
  const row = getDb()
    .prepare("SELECT id, email, display_name FROM users WHERE id = ?")
    .get(found.id) as { id: string; email: string; display_name: string };
  await setSessionCookie(row.id);
  return json({ user: { id: row.id, email: row.email, displayName: row.display_name } });
}
