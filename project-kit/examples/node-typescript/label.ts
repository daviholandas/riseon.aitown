export function itemLabel(count: number): string {
  return `${count} ${count === 1 ? "item" : "items"}`;
}
