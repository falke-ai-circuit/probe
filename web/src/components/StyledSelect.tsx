import {
  CSSProperties,
  KeyboardEvent,
  ReactNode,
  isValidElement,
  useEffect,
  useId,
  useRef,
  useState,
} from 'react'

// P39-03 — ONE dropdown/select/menu surface for the whole PROBE UI.
// Replaces every native select element (0 left in src/**/*.tsx). Call sites keep the
// familiar value/onChange target shape so a page does not carry its own
// dropdown styling. Keyboard: ArrowUp/ArrowDown/Home/End/Enter/Space/Escape/Tab.
// ARIA: combobox trigger -> listbox -> option, with aria-activedescendant.

export interface StyledSelectProps {
  value?: string | number
  onChange?: (e: { target: { value: string } }) => void
  children?: ReactNode
  style?: CSSProperties
  className?: string
  id?: string
  disabled?: boolean
  'aria-label'?: string
}

interface OptionItem {
  value: string
  label: string
}

function textOf(node: ReactNode): string {
  if (node === null || node === undefined || typeof node === 'boolean') return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(textOf).join('')
  if (isValidElement(node)) return textOf((node.props as { children?: ReactNode }).children)
  return ''
}

function flatten(node: ReactNode, out: ReactNode[] = []): ReactNode[] {
  if (Array.isArray(node)) {
    for (const child of node) flatten(child, out)
  } else if (node !== null && node !== undefined && typeof node !== 'boolean') {
    out.push(node)
  }
  return out
}

function parseOptions(children: ReactNode): OptionItem[] {
  const options: OptionItem[] = []
  for (const child of flatten(children)) {
    if (!isValidElement(child) || child.type !== 'option') continue
    const props = child.props as { value?: unknown; children?: ReactNode }
    const label = textOf(props.children).trim()
    const value = props.value !== undefined ? String(props.value) : label
    options.push({ value, label: label || value })
  }
  return options
}

export function StyledSelect({
  value,
  onChange,
  children,
  style,
  className,
  id,
  disabled = false,
  'aria-label': ariaLabel,
}: StyledSelectProps) {
  const options = parseOptions(children)
  const current = value === undefined ? '' : String(value)
  const selectedIndex = Math.max(0, options.findIndex(o => o.value === current))
  const selected = options[selectedIndex]
  const [open, setOpen] = useState(false)
  const [active, setActive] = useState(selectedIndex)
  const wrapperRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const listId = useId()

  useEffect(() => {
    if (!open) return
    const onDoc = (e: MouseEvent) => {
      if (wrapperRef.current && !wrapperRef.current.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', onDoc)
    return () => document.removeEventListener('mousedown', onDoc)
  }, [open])

  useEffect(() => {
    if (!open) setActive(selectedIndex)
  }, [selectedIndex, open])

  const choose = (idx: number) => {
    const opt = options[idx]
    if (!opt) return
    setOpen(false)
    setActive(idx)
    triggerRef.current?.focus()
    if (opt.value !== current) onChange?.({ target: { value: opt.value } })
  }

  const onKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (disabled) return
    if (!open) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Enter' || e.key === ' ') {
        e.preventDefault()
        setOpen(true)
      }
      return
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActive(i => Math.min(options.length - 1, i + 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActive(i => Math.max(0, i - 1))
    } else if (e.key === 'Home') {
      e.preventDefault()
      setActive(0)
    } else if (e.key === 'End') {
      e.preventDefault()
      setActive(options.length - 1)
    } else if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      choose(active)
    } else if (e.key === 'Escape' || e.key === 'Tab') {
      e.preventDefault()
      setOpen(false)
      if (e.key === 'Escape') triggerRef.current?.focus()
    }
  }

  return (
    <div ref={wrapperRef} className={`p39-select${className ? ' ' + className : ''}`} style={style}>
      <button
        ref={triggerRef}
        id={id}
        type="button"
        className="p39-select-trigger"
        role="combobox"
        aria-label={ariaLabel}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={listId}
        aria-activedescendant={open && options[active] ? `${listId}-${active}` : undefined}
        disabled={disabled}
        onClick={() => setOpen(o => !o)}
        onKeyDown={onKeyDown}
      >
        <span className="p39-select-label">{selected ? selected.label : '\u00a0'}</span>
        <span className="p39-select-chevron" aria-hidden="true">▾</span>
      </button>
      {open && (
        <div id={listId} className="p39-select-menu" role="listbox">
          {options.map((opt, idx) => (
            <div
              key={opt.value + ':' + idx}
              id={`${listId}-${idx}`}
              role="option"
              aria-selected={idx === selectedIndex}
              className={
                'p39-select-option' +
                (idx === selectedIndex ? ' is-selected' : '') +
                (idx === active ? ' is-active' : '')
              }
              onMouseEnter={() => setActive(idx)}
              onMouseDown={e => {
                e.preventDefault()
                choose(idx)
              }}
            >
              {opt.label}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

export default StyledSelect
