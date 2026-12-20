import { useState, type KeyboardEvent, type Ref } from 'react'
import { AssistantIcon } from './icons'
import { S } from './strings'

export const MAX_MESSAGE_LENGTH = 4000

export interface ComposerProps {
  busy: boolean
  disabled: boolean
  placeholder: string
  inputRef: Ref<HTMLTextAreaElement>
  onSend(message: string): void
  onStop(): void
}

export function Composer({ busy, disabled, placeholder, inputRef, onSend, onStop }: ComposerProps) {
  const [text, setText] = useState('')
  const canSend = !disabled && !busy && text.trim() !== ''

  function submit() {
    if (!canSend) return
    onSend(text.trim())
    setText('')
  }

  function onKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) {
      event.preventDefault()
      submit()
    }
  }

  return (
    <form
      className="assistant-composer"
      data-disabled={disabled}
      onSubmit={(event) => {
        event.preventDefault()
        submit()
      }}
    >
      <textarea
        ref={inputRef}
        aria-label={S.inputLabel}
        placeholder={placeholder}
        value={text}
        maxLength={MAX_MESSAGE_LENGTH}
        rows={2}
        disabled={disabled}
        onChange={(event) => setText(event.target.value)}
        onKeyDown={onKeyDown}
      />
      {busy ? (
        <button type="button" className="assistant-stop" onClick={onStop}>
          <span className="assistant-stop-mark" aria-hidden="true" />
          {S.stop}
        </button>
      ) : (
        <button type="submit" className="assistant-send" aria-label={S.send} disabled={!canSend}>
          <AssistantIcon name="send" size={16} strokeWidth={2.2} />
        </button>
      )}
    </form>
  )
}
