import { ref } from 'vue'

export function useAccountSections() {
  const editor = ref<HTMLFormElement>()
  function toggleSections(open: boolean) {
    editor.value?.querySelectorAll<HTMLDetailsElement>('details[data-account-section]').forEach(section => {
      section.open = open
    })
  }
  function revealInvalid(event: Event) {
    if (!(event.target instanceof HTMLElement)) return
    const section = event.target.closest<HTMLDetailsElement>('details[data-account-section]')
    if (section) section.open = true
  }
  function revealSection(name: string, selector?: string) {
    const details = editor.value?.querySelector<HTMLDetailsElement>(`details[data-account-section="${name}"]`)
    if (!details) return
    details.open = true
    const target = (selector && details.querySelector<HTMLElement>(selector)) || details.querySelector('summary')
    target?.scrollIntoView?.({ block: 'center' })
    target?.focus({ preventScroll: true })
  }
  return { editor, toggleSections, revealInvalid, revealSection }
}
