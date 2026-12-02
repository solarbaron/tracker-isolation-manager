import { api, message, whenLoggedOut } from './api';
import type { Entry, Overview, Session, State } from './types.ts';

class Store {
  session = $state.raw<Session | null>(null);
  overview = $state.raw<Overview | null>(null);
  /** Set while the server can't be reached or answers with an error. */
  trouble = $state('');
  lastGood = $state(0);

  async loadSession() {
    try {
      this.session = await api.session();
      this.trouble = '';
    } catch (e) {
      this.trouble = message(e);
    }
  }

  refresh = async () => {
    try {
      this.overview = await api.overview();
      this.lastGood = Date.now();
      this.trouble = '';
    } catch (e) {
      if (this.session?.logged_in) this.trouble = message(e);
    }
  };

  entry(slug: string): Entry | undefined {
    return this.overview?.silos.find((e) => e.silo.slug === slug);
  }

  put(e: Entry) {
    const o = this.overview;
    if (!o) return;
    const known = o.silos.some((x) => x.silo.slug === e.silo.slug);
    this.overview = { ...o, silos: known ? o.silos.map((x) => (x.silo.slug === e.silo.slug ? e : x)) : [...o.silos, e] };
  }

  putState(s: State | null) {
    const e = s && this.entry(s.slug);
    if (s && e) this.put({ ...e, state: s });
  }

  name(slug: string): string {
    return this.entry(slug)?.silo.name || slug;
  }

  loggedOut() {
    if (this.session) this.session = { ...this.session, logged_in: false };
    this.overview = null;
  }
}

export const store = new Store();
whenLoggedOut(() => store.loggedOut());

// ---- small messages at the bottom of the screen ----

export interface Toast {
  id: number;
  tone: 'ok' | 'bad';
  text: string;
}

class Toasts {
  list = $state<Toast[]>([]);
  #next = 1;
  add(tone: Toast['tone'], text: string) {
    const id = this.#next++;
    this.list.push({ id, tone, text });
    setTimeout(() => this.drop(id), tone === 'bad' ? 9000 : 4000);
  }
  drop(id: number) {
    this.list = this.list.filter((t) => t.id !== id);
  }
}

export const toasts = new Toasts();
export const said = (text: string) => toasts.add('ok', text);
export const oops = (e: unknown) => {
  const m = e as { status?: number };
  if (m?.status !== 401) toasts.add('bad', message(e));
};

// ---- "are you sure?" ----

export interface Ask {
  title: string;
  text: string[];
  yes: string;
  no?: string;
  danger?: boolean;
  /** The person must type this first. */
  type?: string;
}

class Asker {
  current = $state<Ask | null>(null);
  #done: (v: boolean) => void = () => {};
  ask(a: Ask): Promise<boolean> {
    this.#done(false);
    this.current = a;
    return new Promise((r) => (this.#done = r));
  }
  answer(v: boolean) {
    this.current = null;
    this.#done(v);
    this.#done = () => {};
  }
}

export const asker = new Asker();
export const ask = (a: Ask) => asker.ask(a);
