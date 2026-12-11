import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { defineComponent, h, nextTick, ref, type SetupContext } from 'vue'
import ColumnSettings from './ColumnSettings.vue'

const stubs = {
  'el-popover': { template: '<div><slot name="reference" /><slot /></div>' },
  'el-checkbox-group': defineComponent({
    props: { modelValue: { type: Array, required: true } },
    emits: ['update:modelValue'],
    setup(props, { emit, slots }: SetupContext) {
      return () => h('div', { class: 'checkbox-group' }, [
        slots.default?.(),
        h('button', { class: 'toggle', onClick: () => emit('update:modelValue', ['email', 'role']) }, 'toggle'),
      ])
    },
  }),
  'el-checkbox': { props: { value: String }, template: '<label>{{ value }}</label>' },
  'el-button': { template: '<button><slot /></button>' },
  'el-icon': { template: '<i><slot /></i>' },
}

function harness(storageKey = 'demo') {
  return defineComponent({
    setup() {
      const hidden = ref<string[]>([])
      const columns = [
        { key: 'email', label: '邮箱' },
        { key: 'role', label: '角色' },
        { key: 'remark', label: '备注' },
      ]
      return { hidden, columns, storageKey }
    },
    render() {
      return h(ColumnSettings, {
        modelValue: this.hidden,
        'onUpdate:modelValue': (value: string[]) => { this.hidden = value },
        storageKey: this.storageKey,
        columns: this.columns,
      })
    },
  })
}

describe('ColumnSettings', () => {
  it('restores the saved hidden columns and drops stale keys', async () => {
    localStorage.setItem('ai-api-hub.columns.demo', JSON.stringify(['email', 'bogus']))
    const wrapper = mount(harness(), { global: { stubs } })
    await nextTick()

    expect(wrapper.vm.hidden).toEqual(['email'])
    wrapper.unmount()
  })

  it('persists the hidden columns whenever the model changes', async () => {
    localStorage.clear()
    const wrapper = mount(harness(), { global: { stubs } })

    wrapper.vm.hidden = ['role']
    await nextTick()
    expect(localStorage.getItem('ai-api-hub.columns.demo')).toBe(JSON.stringify(['role']))
    wrapper.unmount()
  })

  it('keeps unknown and malformed stored values from breaking the table', async () => {
    localStorage.setItem('ai-api-hub.columns.demo', 'not-json')
    const wrapper = mount(harness(), { global: { stubs } })
    await nextTick()

    expect(wrapper.vm.hidden).toEqual([])
    wrapper.unmount()
  })

  it('toggles visibility through the checkbox group and can reset to all columns', async () => {
    localStorage.clear()
    const wrapper = mount(harness(), { global: { stubs } })

    await wrapper.find('.toggle').trigger('click')
    expect(wrapper.vm.hidden).toEqual(['remark'])

    wrapper.vm.hidden = []
    await nextTick()
    expect(localStorage.getItem('ai-api-hub.columns.demo')).toBe(JSON.stringify([]))
    wrapper.unmount()
  })
})
