// Proxy sellers write addresses in many ways. Understand the common ones.

export interface ProxyParts {
  scheme: 'socks5' | 'http';
  host: string;
  port: string;
  user: string;
  password: string;
}

const dec = (s: string) => {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
};

/** Reads socks5://user:pass@host:port, host:port:user:pass and user:pass@host:port. */
export function readProxy(text: string): ProxyParts | null {
  let t = text.trim();
  let scheme: ProxyParts['scheme'] = 'socks5';
  let named = false;
  const m = /^([a-z0-9]+):\/\//i.exec(t);
  if (m) {
    const s = m[1].toLowerCase();
    if (s === 'http') scheme = 'http';
    else if (s !== 'socks5' && s !== 'socks5h') return null;
    named = true;
    t = t.slice(m[0].length).replace(/\/$/, '');
  }
  const port = (p: string) => /^\d{1,5}$/.test(p) && Number(p) >= 1 && Number(p) <= 65535;
  const at = t.lastIndexOf('@');
  if (at >= 0) {
    const login = t.slice(0, at);
    const [host, p, ...more] = t.slice(at + 1).split(':');
    if (!host || !p || more.length || !port(p)) return null;
    const c = login.indexOf(':');
    return { scheme, host, port: p, user: dec(c < 0 ? login : login.slice(0, c)), password: dec(c < 0 ? '' : login.slice(c + 1)) };
  }
  const bits = t.split(':');
  if (bits.length >= 4 && !named && port(bits[1])) {
    return { scheme, host: bits[0], port: bits[1], user: bits[2], password: bits.slice(3).join(':') };
  }
  if (bits.length === 2 && bits[0] && port(bits[1])) return { scheme, host: bits[0], port: bits[1], user: '', password: '' };
  return null;
}

export function proxyUrl(p: ProxyParts): string {
  const login = p.user ? `${encodeURIComponent(p.user)}:${encodeURIComponent(p.password)}@` : '';
  return `${p.scheme}://${login}${p.host.trim()}:${p.port.trim()}`;
}
