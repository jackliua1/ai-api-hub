import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import SafeMarkdown from './SafeMarkdown.vue'

describe('SafeMarkdown', () => {
  it('escapes raw HTML and does not render script or event-handler elements', () => {
    const wrapper = mount(SafeMarkdown, { props: { content: '<img src=x onerror=alert(1)><script>alert(1)</script>' } })
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect(wrapper.html()).toContain('&lt;script&gt;alert(1)&lt;/script&gt;')
  })

  it('rejects dangerous URL protocols and adds safe attributes to external links', () => {
    const wrapper = mount(SafeMarkdown, { props: { content: '[bad](javascript:alert(1)) [encoded](jav&#x61;script:alert(1)) [good](https://example.com) [relative](/docs)' } })
    expect(wrapper.findAll('a')).toHaveLength(2)
    const external = wrapper.get('a[href="https://example.com"]')
    expect(external.attributes('target')).toBe('_blank')
    expect(external.attributes('rel')).toContain('noopener')
    expect(wrapper.get('a[href="/docs"]').attributes('target')).toBeUndefined()
  })
})
