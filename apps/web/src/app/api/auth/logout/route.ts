import { clearSessionCookie } from "@/server/auth";
import { json } from "@/server/http";

export async function POST() {
  await clearSessionCookie();
  return json({ ok: true });
}
