export function total(items) {
  return items.reduce((sum, i) => sum + i.price * i.count, 0);
}
