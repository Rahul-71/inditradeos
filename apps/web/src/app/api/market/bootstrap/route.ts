import { bootstrapInstruments } from "@/server/feeds";
import { errorJson, json } from "@/server/http";

export async function POST() {
  try {
    const result = await bootstrapInstruments();
    return json(result);
  } catch (err) {
    return errorJson(err instanceof Error ? err.message : "bootstrap failed", 502);
  }
}
