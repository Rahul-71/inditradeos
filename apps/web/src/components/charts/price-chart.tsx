"use client";

import { useEffect, useRef } from "react";
import {
  ColorType,
  CrosshairMode,
  createChart,
  type IChartApi,
  type ISeriesApi,
  type UTCTimestamp,
} from "lightweight-charts";

import type { Candle, PlotSeries } from "@/lib/types";

export function PriceChart({
  candles,
  plots = [],
  height = 420,
  showVolume = true,
}: {
  candles: Candle[];
  plots?: PlotSeries[];
  height?: number;
  showVolume?: boolean;
}) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const chartRef = useRef<IChartApi | null>(null);
  const candleRef = useRef<ISeriesApi<"Candlestick"> | null>(null);
  const volumeRef = useRef<ISeriesApi<"Histogram"> | null>(null);
  const plotRefs = useRef<Record<string, ISeriesApi<"Line">>>({});

  // Create the chart once.
  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const chart = createChart(el, {
      autoSize: true,
      layout: {
        background: { type: ColorType.Solid, color: "transparent" },
        textColor: "#94a3b8",
        fontSize: 10,
        fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace",
      },
      grid: {
        vertLines: { color: "rgba(148,163,184,0.06)" },
        horzLines: { color: "rgba(148,163,184,0.06)" },
      },
      crosshair: { mode: CrosshairMode.Normal },
      rightPriceScale: { borderColor: "rgba(148,163,184,0.15)" },
      timeScale: {
        borderColor: "rgba(148,163,184,0.15)",
        timeVisible: true,
        secondsVisible: false,
        rightOffset: 4,
      },
    });
    chartRef.current = chart;
    candleRef.current = chart.addCandlestickSeries({
      upColor: "#22c55e",
      downColor: "#ef4444",
      borderUpColor: "#22c55e",
      borderDownColor: "#ef4444",
      wickUpColor: "#22c55e",
      wickDownColor: "#ef4444",
    });
    if (showVolume) {
      const vol = chart.addHistogramSeries({
        priceFormat: { type: "volume" },
        priceScaleId: "volume",
      });
      vol.priceScale().applyOptions({ scaleMargins: { top: 0.82, bottom: 0 } });
      volumeRef.current = vol;
    }
    return () => {
      chart.remove();
      chartRef.current = null;
      candleRef.current = null;
      volumeRef.current = null;
      plotRefs.current = {};
    };
  }, [showVolume]);

  // Candle + volume data.
  useEffect(() => {
    candleRef.current?.setData(
      candles.map((c) => ({
        time: c.ts as UTCTimestamp,
        open: c.open,
        high: c.high,
        low: c.low,
        close: c.close,
      })),
    );
    volumeRef.current?.setData(
      candles.map((c) => ({
        time: c.ts as UTCTimestamp,
        value: c.volume,
        color: c.close >= c.open ? "rgba(34,197,94,0.25)" : "rgba(239,68,68,0.25)",
      })),
    );
    chartRef.current?.timeScale().fitContent();
  }, [candles]);

  // Indicator overlays coming from Pine plot outputs.
  useEffect(() => {
    const chart = chartRef.current;
    if (!chart) return;
    const wanted = new Map(plots.filter((p) => p.overlay).map((p) => [p.title, p]));

    for (const [title, series] of Object.entries(plotRefs.current)) {
      if (!wanted.has(title)) {
        chart.removeSeries(series);
        delete plotRefs.current[title];
      }
    }
    for (const [title, plot] of wanted) {
      let series = plotRefs.current[title];
      if (!series) {
        series = chart.addLineSeries({
          color: plot.color ?? "#38bdf8",
          lineWidth: 1,
          priceLineVisible: false,
          lastValueVisible: false,
          crosshairMarkerVisible: false,
        });
        plotRefs.current[title] = series;
      }
      series.setData(
        plot.points
          .filter((p) => p.value !== null)
          .map((p) => ({ time: p.ts as UTCTimestamp, value: p.value as number })),
      );
    }
  }, [plots]);

  return (
    <div
      ref={containerRef}
      style={{ height }}
      className="w-full"
      data-testid="price-chart"
      aria-label="Price chart"
    />
  );
}
