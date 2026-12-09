/**
 * Infers a default caffeine content (mg per serving) from a food or drink name
 * when explicit caffeine metadata is omitted. Mirrors the backend heuristic in
 * `services/core/foodlib/caffeine.go`.
 */
export function inferCaffeineMg(name: string): number {
  const s = name.toLowerCase().trim();
  if (!s) return 0;
  if (
    s.includes('decaf') ||
    s.includes('caffeine-free') ||
    s.includes('caffeine free')
  ) {
    return 0;
  }
  if (s.includes('single espresso') || s.includes('1 shot espresso')) return 65;
  if (
    s.includes('espresso') ||
    s.includes('cold brew') ||
    s.includes('americano') ||
    s.includes('latte') ||
    s.includes('cappuccino') ||
    s.includes('macchiato') ||
    s.includes('coffee')
  ) {
    return 130;
  }
  if (s.includes('diet coke') || s.includes('diet coca-cola')) return 46;
  if (s.includes('coke zero') || s.includes('coca-cola') || s.includes('coke')) return 34;
  if (s.includes('diet pepsi') || s.includes('pepsi')) return 38;
  if (s.includes('mountain dew')) return 54;
  if (s.includes('dr pepper')) return 41;
  if (s.includes('celsius') || s.includes('bang') || s.includes('reign')) return 200;
  if (s.includes('monster')) return 160;
  if (s.includes('red bull')) return 80;
  if (s.includes('matcha')) return 70;
  if (s.includes('black tea') || s.includes('chai') || s.includes('earl grey')) return 47;
  if (s.includes('green tea')) return 28;
  return 0;
}
