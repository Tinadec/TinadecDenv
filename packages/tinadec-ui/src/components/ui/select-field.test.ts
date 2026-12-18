import { describe, expect, it } from 'vitest'
import { computeDropdownPlacement } from '../../lib/dropdownPlacement'
import selectFieldSource from './select-field.vue?raw'
import selectSource from './select.vue?raw'
import dropdownMenuSource from './dropdown-menu.vue?raw'

describe('UiSelectField & scrollable dropdown CSS compression guard (#317)', () => {
  it('select-field.vue enforces flex-shrink: 0, min-height >= 32px, overflow-y auto fallback, and max-width cap', () => {
    expect(selectFieldSource).toContain("overflowY ?? 'auto'")
    expect(selectFieldSource).not.toContain("overflowY ?? 'visible'")
    expect(selectFieldSource).toContain('overflow-y: var(--ui-select-overflow-y, auto)')
    expect(selectFieldSource).not.toContain('overflow-y: var(--ui-select-overflow-y, visible)')
    expect(selectFieldSource).toContain('max-width: min(460px, calc(100vw - 16px))')
    expect(selectFieldSource).toContain('gap: 1px')

    expect(selectFieldSource).toMatch(/\.ui-select-option\s*\{[\s\S]*flex:\s*0 0 auto/)
    expect(selectFieldSource).toMatch(/\.ui-select-option\s*\{[\s\S]*flex-shrink:\s*0/)
    expect(selectFieldSource).toMatch(/\.ui-select-option\s*\{[\s\S]*min-height:\s*32px/)
    expect(selectFieldSource).toMatch(/\.ui-select-option\s*\{[\s\S]*line-height:\s*1\.35/)
    expect(selectFieldSource).toMatch(/\.ui-select-option\s*\{[\s\S]*flex-wrap:\s*nowrap/)
  })

  it('dropdownPlacement defaults to maxHeightCap >= 320px and sets overflowY auto', () => {
    const placed = computeDropdownPlacement(
      { top: 80, bottom: 114, left: 20, width: 220 },
      1440,
      900,
      { estimatedHeight: 340, minWidth: 220 },
    )
    expect(placed.maxHeight).toBe('340px')
    expect(placed.overflowY).toBe('auto')
  })

  it('select.vue and dropdown-menu.vue protect direct children with flex-shrink: 0', () => {
    expect(selectSource).toContain('flex-shrink: 0')
    expect(dropdownMenuSource).toContain('flex-shrink: 0')
  })
})
