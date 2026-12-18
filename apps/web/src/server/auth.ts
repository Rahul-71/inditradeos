// Authentication: scrypt password hashing (node:crypto), HMAC-signed session
// cookies, and a minimal Google OAuth2 code flow.

import crypto from "node:crypto";
import { cookies } from "next/headers";

import { getDb, kvGet, kvSet } from "./db";

export const SESSION_COOKIE = "inditrade_session";
const SESSION_TTL_SECONDS = 60 * 60 * 24 * 7; // 7 days

export interface SessionUser {
  id: string;
  email: string;
  displayName: string;
}

// --- password hashing -------------------------------------------------------

export function hashPassword(password: string): string {
  const salt = crypto.randomBytes(16);
  const hash = crypto.scryptSync(password, salt, 64);
  return `scrypt$${salt.toString("hex")}$${hash.toString("hex")}`;
}

export function verifyPassword(password: string, stored: string | null): boolean {
  if (!stored) return false;
  const parts = stored.split("$");
  if (parts.length !== 3 || parts[0] !== "scrypt") return false;
  const salt = Buffer.from(parts[1], "hex");
  const expected = Buffer.from(parts[2], "hex");
  const actual = crypto.scryptSync(password, salt, expected.length);
  return crypto.timingSafeEqual(actual, expected);
}

// --- session tokens ---------------------------------------------------------

function sessionSecret(): string {
  const fromEnv = process.env.INDITRADE_SESSION_SECRET;
  if (fromEnv && fromEnv.length >= 16) return fromEnv;
  // Development fallback: a per-install secret persisted in the database.
  let secret = kvGet("session_secret");
  if (!secret) {
    secret = crypto.randomBytes(32).toString("hex");
    kvSet("session_secret", secret);
  }
  return secret;
}

function sign(payload: string): string {
  return crypto.createHmac("sha256", sessionSecret()).update(payload).digest("base64url");
}

export function createSessionToken(userId: string, nowSeconds?: number): string {
  const now = nowSeconds ?? Math.floor(Date.now() / 1000);
  const body = Buffer.from(
    JSON.stringify({ sub: userId, iat: now, exp: now + SESSION_TTL_SECONDS }),
  ).toString("base64url");
  return `${body}.${sign(body)}`;
}

export function verifySessionToken(token: string | undefined, nowSeconds?: number): string | null {
  if (!token) return null;
  const [body, sig] = token.split(".");
  if (!body || !sig) return null;
  const expected = sign(body);
  if (
    expected.length !== sig.length ||
    !crypto.timingSafeEqual(Buffer.from(expected), Buffer.from(sig))
  ) {
    return null;
  }
  try {
    const data = JSON.parse(Buffer.from(body, "base64url").toString()) as {
      sub?: string;
      exp?: number;
    };
    const now = nowSeconds ?? Math.floor(Date.now() / 1000);
    if (!data.sub || !data.exp || data.exp < now) return null;
    return data.sub;
  } catch {
    return null;
  }
}

export async function setSessionCookie(userId: string): Promise<void> {
  const store = await cookies();
  store.set(SESSION_COOKIE, createSessionToken(userId), {
    httpOnly: true,
    sameSite: "lax",
    secure: process.env.NODE_ENV === "production",
    path: "/",
    maxAge: SESSION_TTL_SECONDS,
  });
}

export async function clearSessionCookie(): Promise<void> {
  const store = await cookies();
  store.delete(SESSION_COOKIE);
}

export async function getSessionUser(): Promise<SessionUser | null> {
  const store = await cookies();
  const userId = verifySessionToken(store.get(SESSION_COOKIE)?.value);
  if (!userId) return null;
  const row = getDb()
    .prepare("SELECT id, email, display_name FROM users WHERE id = ?")
    .get(userId) as { id: string; email: string; display_name: string } | undefined;
  if (!row) return null;
  return { id: row.id, email: row.email, displayName: row.display_name };
}

// --- user creation ----------------------------------------------------------

export function createUser(input: {
  email: string;
  password?: string;
  displayName?: string;
}): SessionUser {
  const db = getDb();
  const id = crypto.randomUUID();
  const email = input.email.trim().toLowerCase();
  const name = (input.displayName ?? email.split("@")[0]).trim();
  db.prepare(
    "INSERT INTO users (id, email, password_hash, display_name, created_at) VALUES (?, ?, ?, ?, ?)",
  ).run(id, email, input.password ? hashPassword(input.password) : null, name, new Date().toISOString());
  return { id, email, displayName: name };
}

export function findUserByEmail(email: string): { id: string; password_hash: string | null } | null {
  const row = getDb()
    .prepare("SELECT id, password_hash FROM users WHERE email = ?")
    .get(email.trim().toLowerCase()) as { id: string; password_hash: string | null } | undefined;
  return row ?? null;
}

// --- Google OAuth -----------------------------------------------------------

export function googleConfigured(): boolean {
  return Boolean(process.env.GOOGLE_CLIENT_ID && process.env.GOOGLE_CLIENT_SECRET);
}

export function googleAuthURL(origin: string, state: string): string {
  const params = new URLSearchParams({
    client_id: process.env.GOOGLE_CLIENT_ID ?? "",
    redirect_uri: `${origin}/api/auth/google/callback`,
    response_type: "code",
    scope: "openid email profile",
    state,
    access_type: "offline",
    prompt: "select_account",
  });
  return `https://accounts.google.com/o/oauth2/v2/auth?${params}`;
}

export interface GoogleProfile {
  sub: string;
  email: string;
  name?: string;
}

export async function exchangeGoogleCode(code: string, origin: string): Promise<GoogleProfile> {
  const tokenRes = await fetch("https://oauth2.googleapis.com/token", {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({
      code,
      client_id: process.env.GOOGLE_CLIENT_ID ?? "",
      client_secret: process.env.GOOGLE_CLIENT_SECRET ?? "",
      redirect_uri: `${origin}/api/auth/google/callback`,
      grant_type: "authorization_code",
    }),
  });
  if (!tokenRes.ok) {
    throw new Error(`google token exchange failed (${tokenRes.status})`);
  }
  const tokens = (await tokenRes.json()) as { access_token: string };
  const infoRes = await fetch("https://openidconnect.googleapis.com/v1/userinfo", {
    headers: { Authorization: `Bearer ${tokens.access_token}` },
  });
  if (!infoRes.ok) {
    throw new Error(`google userinfo failed (${infoRes.status})`);
  }
  const info = (await infoRes.json()) as GoogleProfile;
  if (!info.sub || !info.email) {
    throw new Error("google profile missing sub/email");
  }
  return info;
}

export function upsertOAuthUser(profile: GoogleProfile): SessionUser {
  const db = getDb();
  const linked = db
    .prepare(
      `SELECT u.id, u.email, u.display_name FROM oauth_accounts oa
       JOIN users u ON u.id = oa.user_id
       WHERE oa.provider = 'google' AND oa.provider_account_id = ?`,
    )
    .get(profile.sub) as { id: string; email: string; display_name: string } | undefined;
  if (linked) {
    return { id: linked.id, email: linked.email, displayName: linked.display_name };
  }
  const existing = db
    .prepare("SELECT id, email, display_name FROM users WHERE email = ?")
    .get(profile.email.toLowerCase()) as
    | { id: string; email: string; display_name: string }
    | undefined;
  let user: SessionUser;
  if (existing) {
    user = { id: existing.id, email: existing.email, displayName: existing.display_name };
  } else {
    user = createUser({
      email: profile.email,
      displayName: profile.name,
    });
  }
  db.prepare(
    "INSERT INTO oauth_accounts (user_id, provider, provider_account_id) VALUES (?, 'google', ?)",
  ).run(user.id, profile.sub);
  return user;
}

// --- signed OAuth state ------------------------------------------------------

export function createOAuthState(): string {
  const nonce = crypto.randomBytes(16).toString("base64url");
  return `${nonce}.${sign(nonce)}`;
}

export function verifyOAuthState(state: string | null): boolean {
  if (!state) return false;
  const [nonce, sig] = state.split(".");
  if (!nonce || !sig) return false;
  const expected = sign(nonce);
  return (
    expected.length === sig.length &&
    crypto.timingSafeEqual(Buffer.from(expected), Buffer.from(sig))
  );
}
