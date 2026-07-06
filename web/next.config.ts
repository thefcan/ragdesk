import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  // Standalone output bundles the server and its node_modules subset into
  // .next/standalone, which is what the production Docker image runs.
  output: "standalone",
  turbopack: {
    root: __dirname,
  },
};

export default nextConfig;
