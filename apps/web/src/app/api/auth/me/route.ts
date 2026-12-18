import { getSessionUser, googleConfigured } from "@/server/auth";
import { json } from "@/server/http";

export async function GET() {
  const user = await getSessionUser();
  return json({ user, googleConfigured: googleConfigured() });
}
