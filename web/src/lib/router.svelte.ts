// Pages live behind the #, so /silo/... stays free for the server.
function read(): string[] {
  return location.hash
    .replace(/^#\/?/, '')
    .split('/')
    .filter(Boolean)
    .map((p) => {
      try {
        return decodeURIComponent(p);
      } catch {
        return p;
      }
    });
}

class Route {
  parts = $state<string[]>(read());
  constructor() {
    window.addEventListener('hashchange', () => {
      const old = this.parts;
      this.parts = read();
      // Switching tabs inside one silo keeps the scroll position.
      if (old[0] !== this.parts[0] || old[1] !== this.parts[1]) window.scrollTo(0, 0);
    });
  }
}

export const route = new Route();

export const link = (...parts: string[]) => '#/' + parts.filter(Boolean).map(encodeURIComponent).join('/');
export function go(...parts: string[]) {
  location.hash = link(...parts);
}
