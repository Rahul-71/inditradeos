import type { Metadata } from "next";
import "./globals.css";

import { TopBar } from "@/components/top-bar";

export const metadata: Metadata = {
  title: "IndiTradeOS Terminal",
  description: "Institutional trading terminal for Indian markets",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en" className="dark">
      <body className="min-h-screen bg-background antialiased">
        <TopBar />
        <main className="min-h-[calc(100vh-3.5rem)]">{children}</main>
      </body>
    </html>
  );
}
