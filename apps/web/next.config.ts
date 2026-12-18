import type { NextConfig } from "next";

// Base URLs for the backend services. Override via environment when the
// stack runs elsewhere (for example inside Docker Compose).
const OMS_BASE_URL = process.env.OMS_API_URL ?? "http://127.0.0.1:8080";
const QUANT_BASE_URL = process.env.QUANT_API_URL ?? "http://127.0.0.1:8000";

const nextConfig: NextConfig = {
  reactStrictMode: true,
  outputFileTracingRoot: __dirname,
  async rewrites() {
    return [
      { source: "/api/oms/:path*", destination: `${OMS_BASE_URL}/:path*` },
      { source: "/api/quant/:path*", destination: `${QUANT_BASE_URL}/:path*` },
    ];
  },
};

export default nextConfig;
