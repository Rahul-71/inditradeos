import { NextRequest } from "next/server";

import { getDb } from "@/server/db";
import { bootstrapInstruments, searchInstruments } from "@/server/feeds";
import { json } from "@/server/http";

let bootstrapping: Promise<unknown> | null = null;

export async function GET(req: NextRequest) {
  const q = req.nextUrl.searchParams.get("q")?.trim() ?? "";
  const exchange = req.nextUrl.searchParams.get("exchange")?.toUpperCase() ?? "";

  const count = (getDb().prepare("SELECT COUNT(*) AS n FROM instruments").get() as { n: number }).n;
  if (count === 0) {
    // First run: seed the universe (idempotent, shared across requests).
    if (!bootstrapping) bootstrapping = bootstrapInstruments().finally(() => (bootstrapping = null));
    await bootstrapping;
  }
  return json({ instruments: searchInstruments(q, exchange || undefined) });
}
