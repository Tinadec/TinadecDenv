import type { I18n } from 'vue-i18n'

// Host-registered vue-i18n bridge.
//
// The primitives only ever read `i18n.global.t`. spinner/Spinner.vue captures
// `i18n.global.t` at module-evaluation time, so `global.t` has to be a stable
// delegate that forwards to whichever instance the host registers later — a
// getter returning the instance method would leave the captured function
// pointing at nothing.
//
// The default export is deliberately narrower than `I18n`: vue-i18n types
// `global.t` as a union of composer and legacy translations, which TS refuses
// to call.

export type Translate = (key: string, ...args: unknown[]) => string

export interface TinadecUiI18n {
  global: { t: Translate }
}

let instance: TinadecUiI18n | null = null

export function setTinadecUiI18n(next: I18n | null): void {
  instance = next as unknown as TinadecUiI18n | null
}

const t: Translate = (key, ...args) => (instance ? instance.global.t(key, ...args) : key)

const i18n: TinadecUiI18n = { global: { t } }

export default i18n
