// Indian statutory charges with exact parity to oms-go's broker.FeeSchedule.
// All values are Decimal strings; arithmetic uses a tiny exact decimal type
// backed by integer paise-free fixed-point (BigInt scaled by 1e4), never floats.

export type Exchange = "NSE" | "BSE" | "NFO" | "MCX";
export type InstrumentType = "EQ" | "IDX" | "FUT" | "CE" | "PE";
export type ProductType = "MIS" | "CNC" | "NRML";
export type Side = "BUY" | "SELL";

export interface Charges {
  brokerage: string;
  sttCtt: string;
  exchangeTxn: string;
  sebiFee: string;
  gst: string;
  stampDuty: string;
  totalCharges: string;
}

// Exact decimal scaled to 4 places using BigInt.
const SCALE = 10_000n;

function parse(v: string): bigint {
  const s = v.trim();
  if (!s) return 0n;
  const neg = s.startsWith("-");
  const body = neg ? s.slice(1) : s;
  const [intPart, fracPart = ""] = body.split(".");
  const frac = (fracPart + "0000").slice(0, 4);
  // Round half away from zero on the 5th digit.
  let value = BigInt(intPart || "0") * SCALE + BigInt(frac || "0");
  if (fracPart.length > 4 && Number(fracPart[4]) >= 5) value += 1n;
  return neg ? -value : value;
}

function fmt(v: bigint): string {
  const neg = v < 0n;
  const abs = neg ? -v : v;
  const whole = abs / SCALE;
  const frac = (abs % SCALE).toString().padStart(4, "0");
  return `${neg ? "-" : ""}${whole}.${frac}`;
}

function mul(a: bigint, b: bigint): bigint {
  // (a/1e4) * (b/1e4) = a*b/1e8 -> rescale to 1e4, rounding half away from zero.
  const raw = a * b; // scale 1e8
  const half = 5_000n;
  const rescaled = (raw + (raw >= 0n ? half : -half)) / 10_000n;
  return rescaled;
}

interface Rates {
  flat: bigint;
  rate: bigint;
  sttBuy: bigint;
  sttSell: bigint;
  exchange: bigint;
  sebi: bigint;
  gst: bigint;
  stampBuy: bigint;
}

const SEBI = parse("0.000001");
const GST = parse("0.18");

function rates(kind: "eqDelivery" | "eqIntraday" | "futures" | "options", exchange: Exchange): Rates {
  if (kind === "eqDelivery") {
    return {
      flat: 0n, rate: 0n,
      sttBuy: parse("0.001"), sttSell: parse("0.001"),
      exchange: parse(exchange === "BSE" ? "0.0000375" : "0.0000297"),
      sebi: SEBI, gst: GST, stampBuy: parse("0.00015"),
    };
  }
  if (kind === "eqIntraday") {
    return {
      flat: parse("20"), rate: parse("0.0003"),
      sttBuy: 0n, sttSell: parse("0.00025"),
      exchange: parse(exchange === "BSE" ? "0.0000375" : "0.0000297"),
      sebi: SEBI, gst: GST, stampBuy: parse("0.00003"),
    };
  }
  if (kind === "futures") {
    if (exchange === "MCX") {
      return {
        flat: parse("20"), rate: 0n,
        sttBuy: 0n, sttSell: parse("0.0001"),
        exchange: parse("0.000026"),
        sebi: SEBI, gst: GST, stampBuy: parse("0.00002"),
      };
    }
    return {
      flat: parse("20"), rate: 0n,
      sttBuy: 0n, sttSell: parse("0.0002"),
      exchange: parse("0.0000173"),
      sebi: SEBI, gst: GST, stampBuy: parse("0.00002"),
    };
  }
  // options
  if (exchange === "MCX") {
    return {
      flat: parse("20"), rate: 0n,
      sttBuy: 0n, sttSell: parse("0.0005"),
      exchange: parse("0.000418"),
      sebi: SEBI, gst: GST, stampBuy: parse("0.00003"),
    };
  }
  return {
    flat: parse("20"), rate: 0n,
    sttBuy: 0n, sttSell: parse("0.001"),
    exchange: parse("0.0003503"),
    sebi: SEBI, gst: GST, stampBuy: parse("0.00003"),
  };
}

function selectRates(
  exchange: Exchange,
  instType: InstrumentType,
  product: ProductType,
): Rates {
  if (exchange === "NSE" || exchange === "BSE") {
    if (instType !== "EQ") throw new Error(`${exchange} only supports EQ`);
    return product === "MIS" ? rates("eqIntraday", exchange) : rates("eqDelivery", exchange);
  }
  if (exchange === "NFO") {
    return instType === "FUT" ? rates("futures", exchange) : rates("options", exchange);
  }
  if (exchange === "MCX") {
    return instType === "FUT" ? rates("futures", exchange) : rates("options", exchange);
  }
  throw new Error(`unsupported exchange ${exchange}`);
}

export function calculateCharges(
  exchange: Exchange,
  instType: InstrumentType,
  product: ProductType,
  side: Side,
  price: string,
  quantity: number,
): Charges {
  if (quantity <= 0) throw new Error("quantity must be positive");
  const p = parse(price);
  if (p <= 0n) throw new Error("price must be positive");
  const r = selectRates(exchange, instType, product);
  const turnover = p * BigInt(quantity); // scale 1e4

  let rawBrokerage = r.flat;
  if (r.rate > 0n) {
    const pct = mul(turnover, r.rate);
    if (rawBrokerage === 0n || pct < rawBrokerage) rawBrokerage = pct;
  }
  const brokerage = rawBrokerage;

  const sttRate = side === "SELL" ? r.sttSell : r.sttBuy;
  const stampRate = side === "SELL" ? 0n : r.stampBuy;

  const stt = mul(turnover, sttRate);
  const exchangeTxn = mul(turnover, r.exchange);
  const sebi = mul(turnover, r.sebi);
  const gst = mul(brokerage + exchangeTxn + sebi, r.gst);
  const stamp = mul(turnover, stampRate);

  const total = brokerage + stt + exchangeTxn + sebi + gst + stamp;

  return {
    brokerage: fmt(brokerage),
    sttCtt: fmt(stt),
    exchangeTxn: fmt(exchangeTxn),
    sebiFee: fmt(sebi),
    gst: fmt(gst),
    stampDuty: fmt(stamp),
    totalCharges: fmt(total),
  };
}

// addDecimals adds two fixed-point decimal strings exactly.
export function addDecimals(a: string, b: string): string {
  return fmt(parse(a) + parse(b));
}

export function subDecimals(a: string, b: string): string {
  return fmt(parse(a) - parse(b));
}

export function mulDecimals(a: string, b: number | string): string {
  const bb = typeof b === "number" ? BigInt(b) * SCALE : parse(b);
  return fmt(mul(parse(a), bb));
}

export function cmpDecimals(a: string, b: string): number {
  const x = parse(a);
  const y = parse(b);
  return x === y ? 0 : x < y ? -1 : 1;
}

export function toNumber(a: string): number {
  return Number(a);
}
