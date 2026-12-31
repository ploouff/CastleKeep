// Dollars: whole ones, or with cents under $100.
const usd = n => "$" + (Math.abs(n) < 100 ? n.toLocaleString("en-US", {minimumFractionDigits: 2, maximumFractionDigits: 2}) : Math.round(n).toLocaleString("en-US"));
// Prices are millionths of a dollar per coin (basics/price.go). money() writes one
// with as many decimals as it has, at least two ("$47,589.02", "$0.06091").
const PD = 1e6;
const money = p => {
  const neg = p < 0;
  p = Math.abs(Math.round(p || 0));
  const frac = String(p % PD).padStart(6, "0").replace(/0+$/, "").padEnd(2, "0");
  return (neg ? "-$" : "$") + Math.floor(p / PD).toLocaleString("en-US") + "." + frac;
};
