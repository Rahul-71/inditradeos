import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  reactStrictMode: true,
  outputFileTracingRoot: __dirname,
  // Native / runtime-only packages must stay outside the bundle.
  serverExternalPackages: ["better-sqlite3", "pinets"],
};

export default nextConfig;
