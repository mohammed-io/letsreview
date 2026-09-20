// Minimal event bus for cross-cutting UI commands (search modal, etc.)
type Handler = (payload?: unknown) => void;

class Bus {
  private map = new Map<string, Set<Handler>>();

  on(event: string, h: Handler): () => void {
    if (!this.map.has(event)) this.map.set(event, new Set());
    this.map.get(event)!.add(h);
    return () => this.map.get(event)!.delete(h);
  }

  emit(event: string, payload?: unknown) {
    this.map.get(event)?.forEach((h) => h(payload));
  }
}

export const bus = new Bus();
