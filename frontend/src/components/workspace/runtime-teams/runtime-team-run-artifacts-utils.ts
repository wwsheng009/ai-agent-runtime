export function formatBytes(value: number): string {
  if (!Number.isFinite(value) || value <= 0) {
    return "0 B";
  }
  const units = ["B", "KiB", "MiB", "GiB"];
  const exponent = Math.min(
    units.length - 1,
    Math.floor(Math.log(value) / Math.log(1024)),
  );
  const scaled = value / 1024 ** exponent;
  const rounded =
    scaled >= 10 || exponent === 0 ? Math.round(scaled) : scaled.toFixed(1);
  return `${rounded} ${units[exponent]}`;
}
