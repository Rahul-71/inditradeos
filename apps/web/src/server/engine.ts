// Background paper-trading engine. Started once per Node process from
// instrumentation.ts; ticks every FORWARD_TICK_SECONDS (default 15s).

import { markSessionError, runningSessions, tickSession } from "./paper";

const globalForEngine = globalThis as unknown as {
  __inditradeEngineStarted?: boolean;
  __inditradeEngineBusy?: boolean;
};

export function startEngine(): void {
  if (globalForEngine.__inditradeEngineStarted) return;
  globalForEngine.__inditradeEngineStarted = true;
  const intervalMs = Math.max(5, Number(process.env.FORWARD_TICK_SECONDS ?? 15)) * 1000;
  const timer = setInterval(() => {
    void tickAll();
  }, intervalMs);
  // Do not keep the process alive solely for the engine.
  timer.unref?.();
  console.log(`[paper-engine] started (every ${intervalMs / 1000}s)`);
}

export async function tickAll(): Promise<{ processed: number; errors: number }> {
  if (globalForEngine.__inditradeEngineBusy) return { processed: 0, errors: 0 };
  globalForEngine.__inditradeEngineBusy = true;
  let processed = 0;
  let errors = 0;
  try {
    for (const session of runningSessions()) {
      try {
        await tickSession(session);
        processed += 1;
      } catch (err) {
        errors += 1;
        markSessionError(session.id, err instanceof Error ? err.message : String(err));
      }
    }
  } finally {
    globalForEngine.__inditradeEngineBusy = false;
  }
  return { processed, errors };
}
