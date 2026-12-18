import { NextRequest } from "next/server";

import { createUser, findUserByEmail, setSessionCookie } from "@/server/auth";
import { errorJson, json } from "@/server/http";

export async function POST(req: NextRequest) {
  const body = (await req.json().catch(() => ({}))) as {
    email?: string;
    password?: string;
    displayName?: string;
  };
  const email = (body.email ?? "").trim().toLowerCase();
  const password = body.password ?? "";
  if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email)) return errorJson("valid email is required");
  if (password.length < 8) return errorJson("password must be at least 8 characters");
  if (findUserByEmail(email)) return errorJson("email already registered", 409);

  const user = createUser({ email, password, displayName: body.displayName });
  await setSessionCookie(user.id);
  return json({ user });
}
