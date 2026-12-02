export const LANGS: [string, string][] = [
  ['en_US.UTF-8', 'English (United States)'], ['en_GB.UTF-8', 'English (United Kingdom)'], ['en_CA.UTF-8', 'English (Canada)'],
  ['en_AU.UTF-8', 'English (Australia)'], ['nl_NL.UTF-8', 'Dutch (Switzerland)'], ['nl_BE.UTF-8', 'Dutch (Belgium)'],
  ['de_DE.UTF-8', 'German (Germany)'], ['de_AT.UTF-8', 'German (Austria)'], ['de_CH.UTF-8', 'German (Switzerland)'],
  ['fr_FR.UTF-8', 'French (France)'], ['fr_BE.UTF-8', 'French (Belgium)'], ['fr_CA.UTF-8', 'French (Canada)'],
  ['es_ES.UTF-8', 'Spanish (Spain)'], ['es_MX.UTF-8', 'Spanish (Mexico)'], ['it_IT.UTF-8', 'Italian'], ['pt_PT.UTF-8', 'Portuguese (Portugal)'],
  ['pt_BR.UTF-8', 'Portuguese (Brazil)'], ['sv_SE.UTF-8', 'Swedish'], ['nb_NO.UTF-8', 'Norwegian'], ['da_DK.UTF-8', 'Danish'],
  ['fi_FI.UTF-8', 'Finnish'], ['pl_PL.UTF-8', 'Polish'], ['cs_CZ.UTF-8', 'Czech'], ['ro_RO.UTF-8', 'Romanian'], ['hu_HU.UTF-8', 'Hungarian'],
  ['el_GR.UTF-8', 'Greek'], ['tr_TR.UTF-8', 'Turkish'], ['ru_RU.UTF-8', 'Russian'], ['uk_UA.UTF-8', 'Ukrainian'],
  ['ja_JP.UTF-8', 'Japanese'], ['ko_KR.UTF-8', 'Korean'], ['zh_CN.UTF-8', 'Chinese (China)'], ['zh_TW.UTF-8', 'Chinese (Taiwan)'],
];

export function zones(): string[] {
  try {
    return Intl.supportedValuesOf('timeZone');
  } catch {
    return ['Etc/UTC', 'Europe/Zurich', 'Europe/London', 'America/New_York'];
  }
}

export function localZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'Etc/UTC';
  } catch {
    return 'Etc/UTC';
  }
}

export function localLang(): string {
  const want = (navigator.language || 'en-US').replace('-', '_') + '.UTF-8';
  return LANGS.some(([v]) => v === want) ? want : 'en_US.UTF-8';
}
