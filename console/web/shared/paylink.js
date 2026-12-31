// payLink reads a payment link (wallet/requests.go), or answers null: #/pay?to=plouf&coin=eth&amount=0.01&for=Pizza&code=...
function payLink(t) {
  const m = String(t).match(/#\/pay\?([^#\s]+)/);
  if (!m) return null;
  const q = new URLSearchParams(m[1]), get = (k, most) => (q.get(k) || "").trim().slice(0, most), amount = get("amount", 24);
  const l = {to: get("to", 100), coin: get("coin", 16), amount: /^\d+(\.\d+)?$/.test(amount) && +amount > 0 ? amount : "", text: get("for", 80), code: get("code", 20)};
  return l.to && /^[a-z0-9]+$/.test(l.coin) ? l : null;
}
