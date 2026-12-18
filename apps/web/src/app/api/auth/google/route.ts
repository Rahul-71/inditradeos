import { NextRequest, NextResponse } from "next/server";
import { cookies } from "next/headers";

import { createOAuthState, googleAuthURL, googleConfigured } from "@/server/auth";

export async function GET(req: NextRequest) {
  if (!googleConfigured()) {
    return NextResponse.json(
      { error: "Google sign-in is not configured (set GOOGLE_CLIENT_ID / GOOGLE_CLIENT_SECRET)" },
      { status: 503 },
    );
  }
  const origin = req.nextUrl.origin;
  const state = createOAuthState();
  const store = await cookies();
  store.set("inditrade_oauth_state", state, {
    httpOnly: true,
    sameSite: "lax",
    path: "/",
    maxAge: 600,
  });
  return NextResponse.redirect(googleAuthURL(origin, state));
}
