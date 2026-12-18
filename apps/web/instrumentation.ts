// Next.js instrumentation hook: starts the in-process paper-trading engine
// once when the Node server boots.

export async function register(): Promise<void> {
  if (process.env.NEXT_RUNTIME === "nodejs") {
    const { startEngine } = await import("./src/server/engine");
    startEngine();
  }
}
