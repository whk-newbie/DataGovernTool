/**
 * 敏感字段掩码单测（20 §三：默认不泄露，可揭示）。
 */
import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'

import FieldMask from '@/components/FieldMask.vue'

/** 挂载并返回渲染文本。 */
function render(props: Record<string, unknown>) {
  return mount(FieldMask, {
    props,
    global: { stubs: { 'el-button': false, 'el-tooltip': true, 'el-tag': true } },
  })
}

describe('FieldMask', () => {
  it('confidential 默认掩码保留首尾各两位', () => {
    const wrapper = render({ value: '110101199001011234', sensitivity: 'confidential' })
    expect(wrapper.text()).toContain('11')
    expect(wrapper.text()).toContain('34')
    expect(wrapper.text()).not.toContain('110101199001011234')
  })

  it('secret 全掩码、pii 保留末四位、public 明文', () => {
    expect(render({ value: 'abcdefgh', sensitivity: 'secret' }).text()).not.toContain('abcdefgh')
    expect(render({ value: '13800001111', sensitivity: 'pii' }).text()).toContain('1111')
    expect(render({ value: 'public-value', sensitivity: 'public' }).text()).toContain(
      'public-value',
    )
  })

  it('空值显示占位符', () => {
    expect(render({ value: '', sensitivity: 'secret' }).text()).toContain('-')
  })

  it('revealable=false 时不提供查看入口', async () => {
    const wrapper = render({ value: 'secret-value', sensitivity: 'secret', revealable: false })
    expect(wrapper.find('button').exists()).toBe(false)
  })
})
