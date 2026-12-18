"use client";

import { useEffect, useRef } from "react";
import {
  ColorType,
  CrosshairMode,
  createChart,
  type IChartApi,
  type ISeriesApi,
  type LineData,
  type SeriesMarker,
  type Time,
  type UTCTimestamp,
} from "lightweight-charts";

import type { Candle } from "@/lib/types";

export interface ChartMarker {
  time: number;
  position: "aboveBar" | "belowBar";
  color: string;
  shape: "arrowUp" | "arrowDown" | "circle";
  text: string;
}

export interface PriceChartProps {
  candles: Candle[];
  overlays?: { ema?: boolean; vwap?: boolean; supertrend?: boolean };
  markers?: ChartMarker[];
  height?: number;
  showVolume?: boolean;
}

function ema(values: number[], period: number): (number | null)[] {
  const k = 2 / (period + 1);
  const out: (number | null)[] = [];
  let prev: number | null = null;
  values.forEach((v, i) => {
    if (i < period - 1) {
      out.push(null);
      return;
    }
    if (prev === null) {
      const slice = values.slice(0, i + 1);
      prev = slice.reduce((a, b) => a + b, 0) / slice.length;
    } else {
      prev = v * k + prev * (1 - k);
    }
    out.push(prev);
  });
  return out;
}

function vwap(candles: Candle[]): (number | null)[] {
  let cumPV = 0;
  let cumV = 0;
  return candles.map((c) => {
    const typical = (c.high + c.low + c.close) / 3;
    const vol = c.volume ?? 1;
    cumPV += typical * vol;
    cumV += vol;
    return cumV > 0 ? cumPV / cumV : null;
  });
}

function supertrend(candles: Candle[], period = 10, multiplier = 3): (number | null)[] {
  // Simplified SuperTrend using ATR of true range.
  const trs: number[] = [];
  candles.forEach((c, i) => {
    if (i === 0) {
      trs.push(c.high - c.low);
      return;
    }
    const prevClose = candles[i - 1].close;
    trs.push(
      Math.max(c.high - c.low, Math.abs(c.high - prevClose), Math.abs(c.low - prevClose)),
    );
  });
  const atr = ema(trs, period);
  const out: (number | null)[] = [];
  let trendUp = true;
  let prevST: number | null = null;
  candles.forEach((c, i) => {
    if (atr[i] === null) {
      out.push(null);
      return;
    }
    const hl2 = (c.high + c.low) / 2;
    const upper = hl2 + multiplier * (atr[i] as number);
    const lower = hl2 - multiplier * (atr[i] as number);
    if (prevST === null) {
      prevST = lower;
      out.push(prevST);
      return;
    }
    if (trendUp) {
      prevST = Math.max(prevST, lower);
      if (c.close < prevST) {
        trendUp = false;
        prevST = upper;
      }
    } else {
      prevST = Math.min(prevST, upper);
      if (c.close > prevST) {
        trendUp = true;
        prevST = lower;
      }
    }
    out.push(prevST);
  });
  return out;
}

export function PriceChart({
  candles,
  overlays = {},
  markers = [],
  height = 420,
  showVolume = true,
}: PriceChartProps) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const chartRef = useRef<IChartApi | null>(null);
  const candleRef = useRef<ISeriesApi<"Candlestick"> | null>(null);
  const volumeRef = useRef<ISeriesApi<"Histogram"> | null>(null);
  const overlayRefs = useRef<Record<string, ISeriesApi<"Line"> | null>>({});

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
      priceLineVisible: true,
      lastValueVisible: true,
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
      overlayRefs.current = {};
    };
  }, [showVolume]);

  // Push candle data.
  useEffect(() => {
    const series = candleRef.current;
    if (!series) return;
    series.setData(
      candles.map((c) => ({
        time: c.time as UTCTimestamp,
        open: c.open,
        high: c.high,
        low: c.low,
        close: c.close,
      })),
    );
    volumeRef.current?.setData(
      candles.map((c) => ({
        time: c.time as UTCTimestamp,
        value: c.volume ?? 0,
        color: c.close >= c.open ? "rgba(34,197,94,0.25)" : "rgba(239,68,68,0.25)",
      })),
    );
  }, [candles]);

  // Markers.
  useEffect(() => {
    const series = candleRef.current;
    if (!series) return;
    series.setMarkers(
      markers.map(
        (m): SeriesMarker<Time> => ({
          time: m.time as UTCTimestamp,
          position: m.position,
          color: m.color,
          shape: m.shape,
          text: m.text,
        }),
      ),
    );
  }, [markers]);

  // Overlays.
  useEffect(() => {
    const chart = chartRef.current;
    if (!chart) return;
    const closes = candles.map((c) => c.close);

    const desired: Record<string, (number | null)[]> = {};
    if (overlays.ema) desired.ema = ema(closes, 20);
    if (overlays.vwap) desired.vwap = vwap(candles);
    if (overlays.supertrend) desired.supertrend = supertrend(candles);

    // Remove overlays no longer wanted.
    Object.keys(overlayRefs.current).forEach((key) => {
      if (!desired[key] && overlayRefs.current[key]) {
        chart.removeSeries(overlayRefs.current[key] as ISeriesApi<"Line">);
        overlayRefs.current[key] = null;
      }
    });

    const colors: Record<string, string> = {
      ema: "#38bdf8",
      vwap: "#eab308",
      supertrend: "#a855f7",
    };
    Object.entries(desired).forEach(([key, values]) => {
      let series = overlayRefs.current[key];
      if (!series) {
        series = chart.addLineSeries({
          color: colors[key] ?? "#94a3b8",
          lineWidth: 1,
          priceLineVisible: false,
          lastValueVisible: false,
          crosshairMarkerVisible: false,
        });
        overlayRefs.current[key] = series;
      }
      const data: LineData[] = [];
      values.forEach((v, i) => {
        if (v !== null) data.push({ time: candles[i].time as UTCTimestamp, value: v });
      });
      series.setData(data);
    });
  }, [candles, overlays]);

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
