import { NextRequest, NextResponse } from "next/server";
import { cookies } from "next/headers";

import {
  exchangeGoogleCode,
  setSessionCookie,
  upsertOAuthUser,
  verifyOAuthState,
} from "@/server/auth";

export async function GET(req: NextRequest) {
  const params = req.nextUrl.searchParams;
  const code = params.get("code");
  const state = params.get("state");
  const store = await cookies();
  const cookieState = store.get("inditrade_oauth_state")?.value ?? null;
  store.delete("inditrade_oauth_state");

  if (!code || !verifyOAuthState(state) || state !== cookieState) {
    return NextResponse.redirect(new URL("/login?error=oauth_state", req.nextUrl.origin));
  }
  try {
    const profile = await exchangeGoogleCode(code, req.nextUrl.origin);
    const user = upsertOAuthUser(profile);
    await setSessionCookie(user.id);
    return NextResponse.redirect(new URL("/market", req.nextUrl.origin));
  } catch {
    return NextResponse.redirect(new URL("/login?error=oauth_failed", req.nextUrl.origin));
  }
}
