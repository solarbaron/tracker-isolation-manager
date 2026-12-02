import { emptyRules } from './api';
import { localLang, localZone } from './places';
import { newVpn, type VpnDraft } from './vpn';
import type { Rules, WebExit } from './types';
import type { ProxyParts } from './proxy';

// Kept outside the page, so looking something up elsewhere loses nothing.
// Only in memory: it holds keys.
function fresh() {
  return {
    step: 0,
    name: '',
    slug: '',
    ownSlug: false,
    domains: [] as string[],
    rules: emptyRules() as Rules,
    vpn: newVpn() as VpnDraft,
    web: { kind: 'vpn' as WebExit['kind'], via_vpn: true, parts: { scheme: 'socks5', host: '', port: '', user: '', password: '' } as ProxyParts, has: false },
    storage: [] as string[],
    timezone: localZone(),
    lang: localLang(),
    /** Set once the silo exists. */
    made: '',
  };
}

class Wizard {
  d = $state(fresh());
  reset() {
    this.d = fresh();
  }
}

export const wizard = new Wizard();
