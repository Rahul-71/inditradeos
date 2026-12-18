"use client";

import { useEffect, useRef } from "react";
import { ColorType, createChart, type UTCTimestamp } from "lightweight-charts";

import type { EquityPoint } from "@/lib/types";

export function EquityChart({ points, height = 220 }: { points: EquityPoint[]; height?: number }) {
  const equityRef = useRef<HTMLDivElement | null>(null);
  const drawdownRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!equityRef.current || !drawdownRef.current) return;
    const base = {
      autoSize: true,
      layout: {
        background: { type: ColorType.Solid as const, color: "transparent" },
        textColor: "#94a3b8",
        fontSize: 10,
        fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace",
      },
      grid: {
        vertLines: { color: "rgba(148,163,184,0.06)" },
        horzLines: { color: "rgba(148,163,184,0.06)" },
      },
      rightPriceScale: { borderColor: "rgba(148,163,184,0.15)" },
      timeScale: { borderColor: "rgba(148,163,184,0.15)", timeVisible: true, secondsVisible: false },
    };

    const equityChart = createChart(equityRef.current, base);
    const equitySeries = equityChart.addAreaSeries({
      lineColor: "#22c55e",
      topColor: "rgba(34,197,94,0.35)",
      bottomColor: "rgba(34,197,94,0.02)",
      lineWidth: 1,
      priceLineVisible: false,
    });
    equitySeries.setData(points.map((p) => ({ time: p.ts as UTCTimestamp, value: Number(p.equity) })));

    const ddChart = createChart(drawdownRef.current, base);
    const ddSeries = ddChart.addAreaSeries({
      lineColor: "#ef4444",
      topColor: "rgba(239,68,68,0.02)",
      bottomColor: "rgba(239,68,68,0.35)",
      lineWidth: 1,
      priceLineVisible: false,
      invertFilledArea: true,
    });
    ddSeries.setData(
      points.map((p) => ({ time: p.ts as UTCTimestamp, value: -Math.abs(Number(p.drawdown)) })),
    );

    equityChart.timeScale().fitContent();
    ddChart.timeScale().fitContent();
    return () => {
      equityChart.remove();
      ddChart.remove();
    };
  }, [points]);

  return (
    <div className="space-y-2">
      <div ref={equityRef} style={{ height }} className="w-full" data-testid="equity-chart" />
      <div
        ref={drawdownRef}
        style={{ height: Math.round(height * 0.6) }}
        className="w-full"
        data-testid="drawdown-chart"
      />
    </div>
  );
}
